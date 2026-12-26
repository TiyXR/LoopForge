package repo

import (
	"errors"
	"testing"
	"time"

	"agentflow/internal/domain"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

func putRecoveryLease(t *testing.T, s *Store, id string, until time.Time) {
	t.Helper()
	if err := s.PutRunnerTask(domain.RunnerTask{
		ID: id, Provider: "codex", Status: domain.RunnerTaskLeased,
		LeaseOwner: "runner", LeaseUntil: &until, Attempt: 1, MaxAttempts: 2,
	}); err != nil {
		t.Fatal(err)
	}
}

// Inject after SQL execution so an UPDATE must actually be rolled back.
func failRunnerTaskSQL(t *testing.T, s *Store, op string, failure error, first, last int) *int {
	t.Helper()
	callbacks := s.DB.Callback().Update()
	if op == "query" {
		callbacks = s.DB.Callback().Query()
	}
	var calls int
	if err := callbacks.After("gorm:"+op).Register("test:runner_failure", func(tx *gorm.DB) {
		if tx.Statement.Table != "runner_tasks" || tx.Error != nil {
			return
		}
		calls++
		if first <= calls && calls <= last {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	return &calls
}

func TestStartRunnerTaskRetriesOnlyDeadlocks(t *testing.T) {
	for _, tc := range []struct {
		name, op           string
		number             uint16
		failures, attempts int
		started            bool
	}{
		{"read deadlock", "query", 1213, 1, 2, true},
		{"write deadlock", "update", 1213, 1, 2, true},
		{"read timeout", "query", 1205, 1, 1, false},
		{"write timeout", "update", 1205, 1, 1, false},
		{"persistent deadlock", "update", 1213, 6, 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestRunner(t)
			now := time.Now().UTC()
			putRecoveryLease(t, s, "task", now.Add(time.Minute))
			failure := &mysql.MySQLError{Number: tc.number}
			calls := failRunnerTaskSQL(t, s, tc.op, failure, 1, tc.failures)
			err := s.StartRunnerTask("task", "runner", now)
			if *calls != tc.attempts || (tc.started && err != nil) || (!tc.started && !errors.Is(err, failure)) {
				t.Fatalf("start: %d attempts, err=%v", *calls, err)
			}
			task, ok := s.RunnerTask("task")
			if !ok || task.LeaseOwner != "runner" || task.Attempt != 1 {
				t.Fatal("start changed the lease or attempt")
			}
			if tc.started {
				if task.Status != domain.RunnerTaskRunning || task.StartedAt == nil || !task.StartedAt.Equal(now) {
					t.Fatalf("start did not commit: status=%s started=%v", task.Status, task.StartedAt)
				}
			} else if task.Status != domain.RunnerTaskLeased || task.StartedAt != nil {
				t.Fatal("failed start left a running task")
			}
		})
	}
}

func TestStartRunnerTaskRetryCannotStartReclaimedAttempt(t *testing.T) {
	s := newTestRunner(t)
	now := time.Now().UTC()
	putRecoveryLease(t, s, "task", now.Add(time.Minute))
	writes := failRunnerTaskSQL(t, s, "update", &mysql.MySQLError{Number: 1213}, 1, 1)
	// Model the second locked read after expiry and a claim by the same runner.
	var reclaimed bool
	if err := s.DB.Callback().Query().After("gorm:query").Register("test:reclaimed", func(tx *gorm.DB) {
		if row, ok := tx.Statement.Dest.(*runnerTaskRow); ok && row.ID == "task" && *writes == 1 {
			row.Attempt++
			reclaimed = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.StartRunnerTask("task", "runner", now); !errors.Is(err, ErrRunnerTaskLeaseLost) || !reclaimed || *writes != 1 {
		t.Fatalf("reclaimed=%t writes=%d err=%v", reclaimed, *writes, err)
	}
}

func TestExpireRunnerTasksReportsOnlyCommittedTasks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		number uint16
		writes int
	}{
		{"deadlock", 1213, 4},
		{"timeout", 1205, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestRunner(t)
			now := time.Now().UTC()
			for _, id := range []string{"a", "b"} {
				putRecoveryLease(t, s, id, now.Add(-time.Minute))
			}
			// The first task is already in the result when the second write fails.
			failure := &mysql.MySQLError{Number: tc.number}
			writes := failRunnerTaskSQL(t, s, "update", failure, 2, 2)
			got, err := s.ExpireRunnerTasks(now)
			if *writes != tc.writes {
				t.Fatalf("writes=%d, want %d, err=%v", *writes, tc.writes, err)
			}
			if tc.number == 1205 {
				if !errors.Is(err, failure) || len(got) != 0 {
					t.Fatalf("rolled back: recovered=%d err=%v", len(got), err)
				}
				for _, id := range []string{"a", "b"} {
					if task, ok := s.RunnerTask(id); !ok || task.Status != domain.RunnerTaskLeased || task.LeaseOwner != "runner" {
						t.Fatalf("rollback lost lease %q", id)
					}
				}
				return
			}
			if err != nil || len(got) != 2 || got[0].ID == got[1].ID {
				t.Fatalf("want exactly two distinct recoveries, got %d, err=%v", len(got), err)
			}
			for _, task := range got {
				saved, ok := s.RunnerTask(task.ID)
				if !ok || saved.Status != domain.RunnerTaskQueued || task.Status != saved.Status || saved.LeaseOwner != "" || saved.LeaseUntil != nil {
					t.Fatalf("task %q was not requeued", task.ID)
				}
			}
		})
	}
}
