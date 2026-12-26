package repo

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func windowsCleanupTask(runner, run string) domain.RunnerTask {
	return domain.RunnerTask{ID: "rt-cleanup-" + run, RunID: run, RunnerID: runner, Provider: "codex",
		Action: domain.RunnerTaskActionCleanupRun, Workspace: "runs/" + run,
		Sandbox: &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: "native", Driver: domain.SandboxDriverNative}}}
}

func TestWindowsParallelRoleConflicts(t *testing.T) {
	for _, tc := range []struct {
		active, node string
		blocked      bool
	}{
		{"design", "requirement", false},
		{"development", "requirement", true},
		{"review", "change", true},
		{"development", "change", true},
	} {
		t.Run(tc.active+"/"+tc.node, func(t *testing.T) {
			q := newWindowsQueueForVersion(t, domain.RunnerVersionWindowsParallel)
			if tc.node == "change" {
				q.complete("requirement", queueRequirements)
				q.complete("design", queueDesign)
			}
			next := q.next(tc.node)
			q.check(q.enqueue(next))
			// Seed only the competing lease. The pending task goes through
			// normal role dispatch, design validation and claim.
			busy := domain.RunnerTask{ID: "active", RunID: "other", RunnerID: "pc", Provider: "codex",
				Status: domain.RunnerTaskRunning, LeaseOwner: "pc", Invocation: &domain.RunnerInvocation{
					WindowsRole: &domain.WindowsCodexRole{Key: tc.active},
				}}
			q.check(q.DB.Table("runner_tasks").Create(runnerTaskRowValues(busy)).Error)
			available, err := q.RunnerTaskAvailable("pc", []string{"codex"})
			q.check(err)
			if available == tc.blocked {
				t.Fatalf("preflight available=%t, want %t", available, !tc.blocked)
			}
			if tc.blocked {
				q.check(q.PutRunnerTask(windowsCleanupTask("pc", "other")))
				if _, claimed, err := q.ClaimRunnerTask("pc", []string{"codex"}, time.Now(), time.Minute); err != nil || claimed {
					t.Fatalf("conflicting role or same-run cleanup was offered: %v", err)
				}
				free := windowsCleanupTask("pc", "independent")
				q.check(q.PutRunnerTask(free))
				q.claim(free.ID)
				q.check(q.CompleteRunnerTask("active", "pc", domain.RunnerTaskSuccess, nil, "", "", nil, nil, time.Now()))
			}
			q.claim(next.ID)
		})
	}
}

func TestMySQLWindowsRunnerConcurrency(t *testing.T) {
	stores, prefix := admissionMySQLStores(t)
	s := stores[0]
	t.Cleanup(func() {
		if err := s.DB.Where("runner_id = ?", prefix).Delete(&runnerTaskRow{}).Error; err != nil {
			t.Error(err)
		}
		if err := s.DB.Where("id = ?", prefix).Delete(&runnerRow{}).Error; err != nil {
			t.Error(err)
		}
	})
	catalog := domain.WindowsCodexCatalog{Version: domain.WindowsCodexVersion,
		Identity: domain.WindowsCodexIdentity{AccountAlias: strings.Repeat("a", 24), WorkspaceAlias: strings.Repeat("b", 24)},
		Models:   []domain.CLIModel{{ID: "fixture", DiscoveredReasoningEfforts: &[]string{"high"}}}}
	if err := s.PutRunner(domain.Runner{ID: prefix, OS: "windows", Arch: "amd64", OwnerUserID: 1,
		Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionWindowsParallel,
		Runtimes: []domain.RunnerRuntime{catalog.RuntimeForRunner("codex.exe", domain.RunnerVersionWindowsParallel)}}); err != nil {
		t.Fatal(err)
	}
	const count = 12
	for i := range count {
		if err := s.PutRunnerTask(windowsCleanupTask(prefix, fmt.Sprintf("%s-%02d", prefix, i))); err != nil {
			t.Fatal(err)
		}
	}
	start, results := make(chan struct{}), make(chan string, count)
	for i := range count {
		go func() {
			<-start
			task, _, err := stores[i%2].ClaimRunnerTask(prefix, []string{"codex"}, time.Now(), time.Minute)
			if err != nil {
				t.Error(err)
			}
			results <- task.ID
		}()
	}
	close(start)
	seen := map[string]bool{}
	for range count {
		if id := <-results; id != "" {
			if seen[id] {
				t.Errorf("duplicate claim %q", id)
			}
			seen[id] = true
		}
	}
	if len(seen) != 5 {
		t.Fatalf("two stores granted %d leases, want five", len(seen))
	}
}
