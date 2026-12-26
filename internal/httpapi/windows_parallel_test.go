package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWindowsParallelClaimsRespectLiveLimit(t *testing.T) {
	f, wf, headers := windowsCodexVersionFixture(t, domain.RunnerVersionWindowsParallel, true)
	_, first := claimWindowsTestRun(t, f, wf, headers, false)
	id := first.RunnerID
	finish := func(taskID string) {
		t.Helper()
		if err := f.s.CompleteRunnerTask(taskID, id, domain.RunnerTaskFailed, nil, "", "fixture stopped", nil, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	defer finish(first.ID)
	// Keep one real workflow lease and queue five independent copies of
	// its verified, frozen single-node invocation under distinct run IDs.
	for i := 1; i <= 5; i++ {
		task, inv := first, *first.Invocation
		task.ID, task.RunID = fmt.Sprintf("task-%d", i), fmt.Sprintf("run-%d", i)
		task.Workspace, task.Invocation = "runs/"+task.RunID+"/workspace", &inv
		inv.RunID, inv.InvocationID = task.RunID, "inv-"+task.ID
		task.Status, task.LeaseOwner, task.LeaseUntil, task.Attempt = domain.RunnerTaskQueued, "", nil, 0
		task.CreatedAt = first.CreatedAt.Add(time.Duration(i) * time.Second)
		if err := f.s.PutRunnerTask(task); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(want string) {
		t.Helper()
		for _, preflight := range []bool{true, false} {
			// A stale capacity report cannot override the committed limit.
			rec := requestWithHeaders(t, f.h, "POST", "/api/runners/tasks/claim", map[string]any{
				"availableRuntimes": []string{"codex"}, "capacity": 5, "preflight": preflight, "noWait": true,
			}, headers)
			var got struct {
				TaskAvailable bool
				Task          domain.RunnerTask
			}
			if want == "" && rec.Code == http.StatusNoContent {
				continue
			}
			if want == "" || rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil ||
				preflight && !got.TaskAvailable || !preflight && (got.Task.ID != want || got.Task.Attempt != 1) {
				t.Fatalf("preflight=%v claim status=%d task=%q want %q", preflight, rec.Code, got.Task.ID, want)
			}
		}
	}
	for i := 1; i <= 4; i++ {
		claim(fmt.Sprintf("task-%d", i))
	}
	if err := f.s.StartRunnerTask("task-1", id, time.Now()); err != nil {
		t.Fatal(err)
	}
	claim("")
	setLimit := func(limit int) {
		t.Helper()
		got := cvBRequest(t, f, "PUT", "/api/runners/"+id+"/run-limit", map[string]int{"runLimit": limit}, true)
		current, _ := f.s.Runner(id)
		if got.Code != 200 || current.RunLimit != limit || !current.WindowsCodexReady() {
			t.Fatalf("limit %d rejected or account withdrawn, status %d", limit, got.Code)
		}
		beat := domain.RunnerHeartbeat{Version: current.RunnerVersion, Runtimes: current.Runtimes, MaxConcurrency: &limit}
		response := requestWithHeaders(t, f.h, "POST", "/api/runners/heartbeat", beat, headers)
		var applied struct{ RunLimit *int }
		current, _ = f.s.Runner(id)
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &applied) != nil || applied.RunLimit == nil ||
			*applied.RunLimit != limit || current.MaxConcurrency != limit || !current.WindowsCodexReady() {
			t.Fatalf("limit %d was not synchronized", limit)
		}
	}
	setLimit(2)
	for i := 1; i <= 4; i++ {
		claim("")
		finish(fmt.Sprintf("task-%d", i))
	}
	claim("task-5")
	setLimit(0)
	finish("task-5")
}

func TestWindowsParallelBindingUpgrade(t *testing.T) {
	const old, next = domain.RunnerVersionWindowsRoles, domain.RunnerVersionWindowsParallel
	for _, path := range []string{"saved-session", "rebind"} {
		t.Run(path, func(t *testing.T) {
			f, wf, headers := windowsCodexVersionFixture(t, old, true)
			id := wf.Nodes[0].ExecutionRunnerID
			offline := []domain.RunnerRuntime{domain.WindowsCodexCatalog{}.Runtime("codex.exe")}
			register := func(version string, status, limit int) {
				t.Helper()
				var bind struct{ Code string }
				rec := cvBRequest(t, f, "POST", "/api/runners/bind-codes", map[string]any{}, true)
				if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &bind) != nil || bind.Code == "" {
					t.Fatal("could not issue test binding")
				}
				got := requestWithHeaders(t, f.h, "POST", "/api/runners/register", map[string]any{
					"runnerId": id, "name": "personal", "os": "windows", "arch": "amd64", "version": version, "runtimes": offline,
				}, map[string]string{"X-Bootstrap-Token": bind.Code})
				var result struct {
					RunnerID, SessionToken string
					RunLimit               *int
				}
				if got.Code != status {
					t.Fatalf("register returned %d, want %d", got.Code, status)
				}
				if status == 200 {
					if json.Unmarshal(got.Body.Bytes(), &result) != nil || result.RunnerID != id || result.RunLimit == nil ||
						*result.RunLimit != limit || result.SessionToken == "" {
						t.Fatalf("binding or run limit %d not preserved", limit)
					}
					headers["Authorization"] = "Bearer " + result.SessionToken
				}
			}
			heartbeat := func(version string, status, limit int) {
				t.Helper()
				got := requestWithHeaders(t, f.h, "POST", "/api/runners/heartbeat", domain.RunnerHeartbeat{
					Version: version, Runtimes: offline,
				}, headers)
				var result struct{ RunLimit *int }
				if got.Code != status || status == 200 && (json.Unmarshal(got.Body.Bytes(), &result) != nil ||
					result.RunLimit == nil || *result.RunLimit != limit) {
					t.Fatalf("heartbeat %s status %d, expected status %d limit %d", version, got.Code, status, limit)
				}
			}
			if path == "saved-session" {
				heartbeat(next, 200, 5)
			} else {
				register(next, 200, 5)
			}
			if current, _ := f.s.Runner(id); current.WindowsCodexReady() || !current.CanProbeWindowsCodex() || current.RunLimit != 5 {
				t.Fatal("upgrade reused account verification or lost the new default")
			}
			for _, limit := range []int{1, 7, 0} {
				if err := f.s.SetRunnerRunLimit(id, limit); err != nil {
					t.Fatal(err)
				}
				register(next, 200, limit)
				register(old, 409, limit)
				heartbeat(old, 409, limit)
				heartbeat(next, 200, limit)
				if current, _ := f.s.Runner(id); current.RunLimit != limit || current.RunnerVersion != next {
					t.Fatal("rebind, downgrade or heartbeat changed the owner preference")
				}
			}
		})
	}
}

func TestWindowsParallelStartRechecksUnstartedLease(t *testing.T) {
	for _, reason := range []string{"expired", "catalog revoked"} {
		t.Run(reason, func(t *testing.T) {
			f, wf, headers := windowsCodexVersionFixture(t, domain.RunnerVersionWindowsParallel, true)
			_, task := claimWindowsTestRun(t, f, wf, headers, false)
			now := time.Now().UTC()
			if reason == "expired" {
				if task.LeaseUntil == nil {
					t.Fatal("missing lease")
				}
				now = task.LeaseUntil.Add(time.Second)
				if _, err := f.s.RenewRunnerTaskLease(task.ID, task.RunnerID, time.Minute, now); err == nil {
					t.Fatal("revived an expired lease")
				}
			} else {
				runner, ok := f.s.Runner(task.RunnerID)
				if !ok {
					t.Fatal("missing runner")
				}
				rt := domain.WindowsCodexCatalog{}.RuntimeForRunner("codex.exe", runner.RunnerVersion)
				beat := domain.RunnerHeartbeat{Version: runner.RunnerVersion, Runtimes: []domain.RunnerRuntime{rt}}
				if err := f.s.RunnerHeartbeat(runner.ID, beat, now, now.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.s.StartRunnerTask(task.ID, task.RunnerID, now); err == nil {
				t.Fatal("stale lease started")
			}
			got, ok := f.s.RunnerTask(task.ID)
			if !ok || got.Status != domain.RunnerTaskFailed || got.StartedAt != nil || got.LeaseOwner != "" {
				t.Fatal("stale task retained capacity or launched")
			}
		})
	}
}
