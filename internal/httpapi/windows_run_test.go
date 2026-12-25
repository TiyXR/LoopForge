package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
)

func TestWindowsCodexReview(t *testing.T) {
	f, wf, _ := windowsCodexFixture(t, true)
	machine := wf.Nodes[0].ExecutionRunnerID
	path := "/api/executor-models?projectId=" + wf.ProjectID + "&runnerId=" + machine
	get := cvBRequest(t, f, "GET", path, nil, true)
	var catalogs map[string]executorModelCatalog
	if get.Code != 200 || json.Unmarshal(get.Body.Bytes(), &catalogs) != nil || len(catalogs) != 1 {
		t.Fatal("expected a single verified provider")
	}
	c := catalogs["codex"]
	if !c.Configured || c.Source != "windows_login" || c.CustomModel || c.Personal || c.Default != "" || len(c.Models) != 1 ||
		c.Models[0].ID != "live" || len(c.Models[0].Efforts) != 1 || c.Models[0].Efforts[0].Value != "high" {
		t.Fatal("model or effort fallback")
	}
	member := f
	member.user, _ = f.s.User(602)
	if cvBRequest(t, member, "GET", path, nil, true).Code != http.StatusForbidden {
		t.Fatal("non-owner obtained local model catalog")
	}
	role, _ := f.s.Agent(wf.Nodes[0].AgentID)
	for _, model := range []string{"default", "not-discovered", "live"} {
		bad := role
		bad.ID, bad.Model = "other", model
		if model == "live" {
			bad.Effort = ""
		}
		if cvBRequest(t, f, "PUT", "/api/agents", bad, true).Code != http.StatusBadRequest {
			t.Fatalf("unavailable model or effort was saved: %s", model)
		}
	}
	shared := role
	shared.Shared = true
	if rec := cvBRequest(t, f, "PUT", "/api/agents", shared, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("sharing existing Windows role: %d", rec.Code)
	}
	if stored, _ := f.s.Agent(role.ID); stored.Shared {
		t.Fatal("Windows role became shared")
	}
	role.Version++
	if rec := cvBRequest(t, f, "PUT", "/api/agents", role, true); rec.Code != 200 {
		t.Fatalf("save role: %d %s", rec.Code, rec.Body.String())
	}
	if rec := cvBRequest(t, f, "PUT", "/api/workflows", wf, true); rec.Code != 200 {
		t.Fatalf("save workflow: %d %s", rec.Code, rec.Body.String())
	}
	req := map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID, "repositoryId": ""}
	var review engine.SOPRunPreflight
	for _, digest := range []string{"", "not-a-digest", strings.Repeat("b", 64)} {
		req["materialSHA256"] = digest
		review = engine.SOPRunPreflight{}
		resp := cvBRequest(t, f, "POST", "/api/runs/preflight", req, true)
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &review) != nil || review.WindowsCodex == nil || (review.Blocker == "") != (len(digest) == 64) {
			t.Fatalf("unexpected preflight: %s", resp.Body.String())
		}
	}
	delete(req, "materialSHA256")
	reject := func(name string) {
		t.Helper()
		if rec := cvBRequest(t, f, "POST", "/api/runs", req, true); rec.Code != http.StatusConflict {
			t.Fatalf("%s: status %d", name, rec.Code)
		}
	}
	reject("no explicit confirmation")
	for name, mutate := range map[string]func(*domain.WindowsCodexSelection){
		"account":   func(s *domain.WindowsCodexSelection) { s.Identity.AccountAlias = strings.Repeat("c", 24) },
		"workspace": func(s *domain.WindowsCodexSelection) { s.Identity.WorkspaceAlias = strings.Repeat("c", 24) },
		"runner":    func(s *domain.WindowsCodexSelection) { s.RunnerID = "other" },
		"version":   func(s *domain.WindowsCodexSelection) { s.RunnerVersion = "0.13.9" },
		"key":       func(s *domain.WindowsCodexSelection) { s.AuthMode = "personal" },
		"model":     func(s *domain.WindowsCodexSelection) { s.Model = "default" },
		"effort":    func(s *domain.WindowsCodexSelection) { s.Effort = "low" },
		"workflow":  func(s *domain.WindowsCodexSelection) { s.WorkflowRevision++ },
		"agent":     func(s *domain.WindowsCodexSelection) { s.AgentVersion++ },
		"path":      func(s *domain.WindowsCodexSelection) { s.MaterialPath += ".bak" },
		"digest":    func(s *domain.WindowsCodexSelection) { s.MaterialSHA256 = "" },
		"sandbox":   func(s *domain.WindowsCodexSelection) { s.SandboxProfileID = "other" },
	} {
		choice := *review.WindowsCodex
		mutate(&choice)
		req["windowsCodex"] = &choice
		reject(name)
	}
	req["windowsCodex"] = review.WindowsCodex
	req["input"] = "extra"
	reject("free-form input")
	delete(req, "input")
	role.Prompt += " changed"
	if err := f.s.PutAgent(role); err != nil {
		t.Fatal(err)
	}
	reject("same version but different prompt")
	if len(f.s.RunnerTasks()) != 0 {
		t.Fatal("rejected choice reached the queue")
	}
}

// Only the machine's reply is synthetic. Exercise both an API + worker
// handoff and the combined scheduler via the ordinary HTTP lease endpoints.
func TestWindowsCodexOneShotCompletion(t *testing.T) {
	for _, name := range []string{"pass", "no-gate", "wrong-gate", "no-terminal", "lost-session", "nonzero"} {
		t.Run(name, func(t *testing.T) {
			f, wf, headers := windowsCodexFixture(t, true)
			run, task := claimWindowsTestRun(t, f, wf, headers, name == "pass")
			node := task.NodeID
			current, _ := f.s.RunState(run.ID)
			duplicate := task
			duplicate.ID, duplicate.Status = "duplicate", domain.RunnerTaskQueued
			if err := f.s.QueueRunnerTaskAtLease(duplicate, current.OwnerInstanceID, current.Generation); err == nil || !strings.Contains(err.Error(), "已派发") {
				t.Fatalf("duplicate dispatch not stopped by lease: %v", err)
			}
			endpoint := "/api/runners/tasks/" + task.ID
			if rec := requestWithHeaders(t, f.h, "POST", endpoint+"/start", nil, headers); rec.Code != 200 {
				t.Fatalf("start task: %d", rec.Code)
			}
			const line = "fixture|3"
			outputs := domain.RunnerTaskOutputs{Files: map[string]string{task.Invocation.GateResultPath: `{"decision":"pass","reason":"fixture|3"}`}}
			reply := map[string]any{"status": domain.RunnerTaskSuccess, "result": line, "exitCode": 0, "outputs": &outputs}
			want := "failed"
			switch name {
			case "pass":
				want = "succeeded"
			case "no-gate":
				delete(reply, "outputs")
			case "wrong-gate":
				reply["result"] = "other"
			case "nonzero":
				reply["exitCode"] = 2
			case "no-terminal":
				reply["status"], reply["error"] = domain.RunnerTaskFailed, "executor exited without a terminal result"
			case "lost-session":
				reply["status"], reply["error"] = domain.RunnerTaskFailed, "session not found"
			}
			if name == "lost-session" {
				if err := f.s.BeginWindowsCatalogProbe(task.RunnerID, f.user.ID, "recheck"); err != nil {
					t.Fatal(err)
				}
			}
			if rec := requestWithHeaders(t, f.h, "POST", endpoint+"/complete", reply, headers); rec.Code != 200 {
				t.Fatalf("complete task: %d %s", rec.Code, rec.Body.String())
			}
			final := waitRunStatus(t, f.s, run.ID, want)
			n := final.Nodes[node]
			if n.Attempt != 1 || n.Status != want || want == "succeeded" && (n.Output != line || n.GateResult == nil || n.GateResult.Reason != line) {
				t.Fatalf("unexpected node result: %+v", n)
			}
			// Wait for terminal cleanup before comparing immutable snapshots.
			for deadline := time.Now().Add(3 * time.Second); ; {
				final, _ = f.s.RunState(run.ID)
				if !final.WorkspaceCleanedAt.IsZero() && final.AdmissionState == "released" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("slot retained after %s: %s / %v", name, final.AdmissionState, final.WorkspaceCleanedAt)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, ok := f.s.WorkspaceCheckpoint(run.ID); ok {
				t.Fatal("one-shot workspace exported")
			}
			for _, action := range []string{"reject", "refresh-sop", "retry", "pass", "approve", "pause", "resume", "decline-retry"} {
				req := map[string]string{"nodeId": node, "targetId": node}
				r := cvBRequest(t, f, "POST", "/api/runs/"+run.ID+"/"+action, req, true)
				if r.Code != http.StatusConflict {
					t.Errorf("%s: status %d %s", action, r.Code, r.Body.String())
				}
				after, _ := f.s.RunState(run.ID)
				if after.Status != want || after.Revision != final.Revision || after.Generation != final.Generation || after.Nodes[node].Attempt != 1 || after.Nodes[node].Status != want || *after.ExecutionContext.WindowsCodex != *final.ExecutionContext.WindowsCodex {
					t.Fatalf("frozen run changed after %s", action)
				}
			}
			for _, other := range f.s.RunnerTasks() {
				if other.NodeID == node && other.ID != task.ID {
					t.Fatal("unexpected second invocation")
				}
			}
			if name == "lost-session" {
				if err := f.s.FinishWindowsCatalogProbe(task.RunnerID, f.user.ID, "recheck", windowsTestCatalog()); err != nil {
					t.Fatal(err)
				}
				cleanup, ok, err := f.s.ClaimRunnerTask(task.RunnerID, []string{"codex"}, time.Now().UTC(), time.Minute)
				if err != nil || !ok || cleanup.Action != domain.RunnerTaskActionCleanupRun || cleanup.Invocation != nil {
					t.Fatalf("cleanup missing after re-probe: %v", err)
				}
				if err := f.s.CompleteRunnerTask(cleanup.ID, cleanup.RunnerID, domain.RunnerTaskSuccess, nil, "", "", nil, nil, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				fresh, next := claimWindowsTestRun(t, f, wf, headers, false)
				if fresh.ID == run.ID || next.ID == task.ID {
					t.Fatal("reused prior run")
				}
				if err := f.s.CompleteRunnerTask(next.ID, next.RunnerID, domain.RunnerTaskFailed, nil, "", "synthetic stop", nil, nil, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				waitRunStatus(t, f.s, fresh.ID, "failed")
			}
		})
	}
}

func TestWindowsCodexNoRecovery(t *testing.T) {
	f, wf, _ := windowsCodexFixture(t, true)
	run := domain.Run{ID: "interrupted", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running", ExecutionContext: domain.TelemetryContext{ProjectID: wf.ProjectID, ExecutionRunnerID: wf.Nodes[0].ExecutionRunnerID, WindowsCodex: &domain.WindowsCodexSelection{NodeID: "review", RunnerID: wf.Nodes[0].ExecutionRunnerID}}, Nodes: map[string]*domain.NodeRun{"review": {NodeID: "review", Status: "running", Attempt: 1, StartedAt: time.Now().UTC()}}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	f.e.ConfigureExecution("worker", "host", 30*time.Second, true)
	f.e.ResumeInterruptedRuns()
	f.e.ResumeInterruptedRuns()
	current, _ := f.s.RunState(run.ID)
	if current.Status != "failed" || current.Nodes["review"].Attempt != 1 {
		t.Fatalf("interrupted run status %s", current.Status)
	}
	for _, task := range f.s.RunnerTasks() {
		if task.Invocation != nil || task.Action != domain.RunnerTaskActionCleanupRun {
			t.Fatal("interrupted invocation requeued")
		}
	}
	found := false
	for _, r := range f.s.TerminalWorkspaceCleanupRuns() {
		if r.ID == run.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("failed run omitted from cleanup reconciliation")
	}
}

func TestWindowsCodexCannotOverride(t *testing.T) {
	f, wf, _ := windowsCodexFixture(t, true)
	f.e.ConfigureExecution("", "", 0, false)
	linux := domain.Runner{ID: "linux", Name: "Linux", OwnerUserID: f.user.ID, OS: "linux", Status: domain.RunnerStatusOnline, NativeSandboxAvailable: true, RunnerVersion: domain.RunnerVersionWorkspaceRootSettings}
	if err := f.s.PutRunner(linux); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetRunnerSharedProjects(linux.ID, f.user.ID, []string{wf.ProjectID}); err != nil {
		t.Fatal(err)
	}
	// A legacy shared Windows role must not become an unbound Linux role
	// in a second project. Linux role sharing keeps its existing semantics.
	foreign := wf
	foreign.ProjectID = "other"
	foreign.Nodes = append([]domain.WorkflowNode(nil), wf.Nodes...)
	foreign.Nodes[0].ExecutionRunnerID = ""
	role, _ := f.s.Agent(wf.Nodes[0].AgentID)
	role.Shared = true
	if err := f.s.PutAgent(role); err != nil {
		t.Fatal(err)
	}
	if err := f.e.ValidateWorkflowRunnerBinding(foreign); err == nil {
		t.Fatal("legacy role escaped the Windows project")
	}
	role.ExecutionRunnerID = linux.ID
	if err := f.s.PutAgent(role); err != nil {
		t.Fatal(err)
	}
	if err := f.e.ValidateWorkflowRunnerBinding(foreign); err != nil {
		t.Fatalf("Linux role sharing changed: %v", err)
	}
	role.Shared, role.ExecutionRunnerID = false, wf.Nodes[0].ExecutionRunnerID
	if err := f.s.PutAgent(role); err != nil {
		t.Fatal(err)
	}
	ec := domain.TelemetryContext{ProjectID: wf.ProjectID, ResponsibleUserID: f.user.ID, IssueRunnerID: linux.ID}
	for _, test := range []string{"issue", "node"} {
		if test == "node" {
			wf.Nodes[0].ExecutionRunnerID = linux.ID
			if err := f.e.ValidateWorkflowRunnerBinding(wf); err == nil {
				t.Fatal("role overridden at save")
			}
			if err := f.s.PutWorkflow(wf); err != nil {
				t.Fatal(err)
			}
			ec.IssueRunnerID = ""
		}
		if _, err := f.e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec); err == nil || !strings.Contains(err.Error(), "不可由其他执行机器覆盖") {
			t.Fatalf("Windows binding override: %s: %v", test, err)
		}
	}
}
