package repo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestMySQLExpireRunnerTasksLocksOnlyCandidates(t *testing.T) {
	// Expiry scans the entire queue. Never let a whitespace-only test DSN
	// fall through to Open's default connection.
	if strings.TrimSpace(os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")) == "" {
		t.Skip("requires a disposable MySQL test database")
	}
	stores, prefix := admissionMySQLStores(t)
	s := stores[0]
	var engine string
	if err := s.DB.Raw("SELECT ENGINE FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'runner_tasks'").Scan(&engine).Error; err != nil {
		t.Fatal(err)
	}
	if engine != "InnoDB" {
		t.Fatalf("row-lock test requires InnoDB, got %q", engine)
	}
	var count int64
	if err := s.DB.Model(&runnerTaskRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("refusing global expiry in a nonempty runner_tasks table")
	}
	active, expired, renewing := prefix+"-active", prefix+"-expired", prefix+"-renewing"
	backlog := prefix + "-backlog"
	t.Cleanup(func() {
		if err := s.DB.Where("id IN ?", []string{active, expired, renewing, backlog}).Delete(&runnerTaskRow{}).Error; err != nil {
			t.Error(err)
		}
		if err := s.DB.Where("id = ?", prefix).Delete(&runnerRow{}).Error; err != nil {
			t.Error(err)
		}
	})
	now := time.Now().UTC().Truncate(time.Second)
	putRecoveryLease(t, s, active, now.Add(time.Minute))
	putRecoveryLease(t, s, expired, now.Add(-time.Minute))
	putRecoveryLease(t, s, renewing, now.Add(-time.Minute))
	if err := s.PutRunner(domain.Runner{ID: prefix, Status: domain.RunnerStatusOnline}); err != nil {
		t.Fatal(err)
	}
	queued := domain.RunnerTask{ID: backlog, RunnerID: prefix, Provider: "codex", Status: domain.RunnerTaskQueued, UpdatedAt: now.Add(-time.Hour)}
	if err := s.DB.Table("runner_tasks").Create(runnerTaskRowValues(queued)).Error; err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := newStore(s.DB.WithContext(ctx)), newStore(stores[1].DB.WithContext(ctx))
	// Scope discovery even if another test inserts a row after the empty check.
	if err := b.DB.Callback().Query().Before("gorm:query").Register("test:expiry_scope", func(tx *gorm.DB) {
		if _, locked := tx.Statement.Clauses["FOR"]; !locked && tx.Statement.Table == "runner_tasks" {
			tx.Statement.AddClause(clause.Where{Exprs: []clause.Expression{
				clause.Like{Column: "id", Value: prefix + "-%"},
			}})
		}
	}); err != nil {
		t.Fatal(err)
	}
	var renewed, lockedExpired bool
	if err := b.DB.Callback().Query().After("gorm:query").Register("test:expiry", func(tx *gorm.DB) {
		if tx.Statement.Table != "runner_tasks" {
			return
		}
		if _, locked := tx.Statement.Clauses["FOR"]; locked {
			// A tiny table can mask broad FOR UPDATE scans under some query plans.
			if slices.Contains(tx.Statement.Vars, any(expired)) {
				lockedExpired = true
			} else if !slices.Contains(tx.Statement.Vars, any(renewing)) {
				tx.AddError(errors.New("expiry locked a range without a candidate ID"))
			}
		} else if !renewed && tx.RowsAffected == 2 {
			// Commit a heartbeat on another connection after discovery.
			renewed = true
			_, err := a.RenewRunnerTaskLease(renewing, "runner", time.Minute, now)
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	// B must commit before A releases the unrelated lease.
	if err := a.DB.Transaction(func(tx *gorm.DB) error {
		if err := a.locking(tx).Where("id = ?", active).Take(&runnerTaskRow{}).Error; err != nil {
			return err
		}
		got, err := b.ExpireRunnerTasks(now)
		if err != nil {
			return err
		}
		if !renewed || !lockedExpired || len(got) != 1 || got[0].ID != expired || got[0].Status != domain.RunnerTaskQueued {
			return fmt.Errorf("expected only the expired task: renewed=%v locked=%v recovered=%d", renewed, lockedExpired, len(got))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if task, ok := s.RunnerTask(expired); !ok || task.Status != domain.RunnerTaskQueued || task.LeaseOwner != "" || task.LeaseUntil != nil {
		t.Fatal("expired task did not commit as queued")
	}
	for _, id := range []string{active, renewing} {
		task, ok := s.RunnerTask(id)
		if !ok || task.Status != domain.RunnerTaskLeased || task.LeaseOwner != "runner" || task.LeaseUntil == nil || !task.LeaseUntil.Equal(now.Add(time.Minute)) {
			t.Fatalf("expiry changed a live lease: %s", id)
		}
	}
}
