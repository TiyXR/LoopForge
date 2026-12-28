package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWindowsDirectClaim(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	e := engine.New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("", "", 0, false)
	h := New(s, e, tracker.NewService(), "", "")
	p := domain.Project{ID: "p", OwnerID: 801}
	must(s.PutProject(p))
	token, hash, err := newRunnerSessionToken()
	must(err)
	expires := time.Now().Add(time.Hour)
	r := domain.Runner{ID: "win", Name: "win", OwnerUserID: p.OwnerID, OS: "windows", SessionTokenHash: hash, SessionExpiresAt: &expires, Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{"terminal", "windows-direct-v1"}}}}
	must(s.PutRunner(r))
	share := func() { must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID})) }
	share()
	profile := domain.SandboxProfile{ID: "windows-direct-p-win", DirectRunnerID: r.ID, Name: "Windows direct", ProjectID: p.ID, Driver: "windows-direct"}
	must(s.PutSandbox(profile))
	wf := domain.WorkflowDefinition{ID: "wf", Name: "wf", ProjectID: p.ID, SandboxProfileID: profile.ID, DirectRunnerID: r.ID, Nodes: []domain.WorkflowNode{{ID: "step", Type: "script", Script: "echo ok", ExecutionRunnerID: r.ID}}}
	must(s.PutWorkflow(wf))
	run, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID})
	must(err)
	task := domain.RunnerTask{RunID: run.ID, NodeID: "step", RunnerID: r.ID, Provider: "terminal", Command: "echo ok", Workspace: "runs/" + run.ID + "/workspace", Sandbox: run.WorkflowSnapshot.SandboxSnapshot, Invocation: &domain.RunnerInvocation{RunID: run.ID, NodeID: "step", DirectScriptLanguage: "powershell"}}
	claim := func(id string, want int) {
		t.Helper()
		rec := requestWithHeaders(t, h, http.MethodPost, "/api/runners/tasks/claim", map[string]any{"availableRuntimes": []string{"terminal"}, "noWait": true}, map[string]string{"Authorization": "Bearer " + token})
		if rec.Code != want {
			t.Errorf("%s claim HTTP %d, want %d", id, rec.Code, want)
			return
		}
		if want == http.StatusOK {
			var body struct{ Task domain.RunnerTask }
			must(json.Unmarshal(rec.Body.Bytes(), &body))
			if body.Task.ID != id || body.Task.Action != task.Action {
				t.Errorf("claim %s got %s", id, body.Task.ID)
			}
		} else if saved, _ := s.RunnerTask(id); saved.Status != domain.RunnerTaskFailed {
			t.Errorf("%s status %s", id, saved.Status)
		}
	}
	task.ID = "revoked"
	must(s.PutRunnerTask(task))
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, nil))
	claim(task.ID, 204)
	share()
	task.ID = "disabled"
	must(s.PutRunnerTask(task))
	disabled := r
	disabled.Runtimes = nil
	must(s.PutRunner(disabled))
	claim(task.ID, 204)
	must(s.PutRunner(r))
	task.ID = "mismatch"
	wrong := task
	wrong.RunID = "absent"
	must(s.PutRunnerTask(wrong))
	claim(task.ID, 204)
	task.ID = "changed"
	changed := task
	changed.Sandbox = domain.RunnerSandbox(profile)
	changed.Sandbox.Profile.Environment = map[string]string{"EXTRA": "1"}
	must(s.PutRunnerTask(changed))
	claim(task.ID, 204)
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.ID = "no-selection"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.ID = "no-profile"
	task.Sandbox = nil
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Sandbox = run.WorkflowSnapshot.SandboxSnapshot
	task.Action = ""
	task.ID = "ok"
	must(s.PutRunnerTask(task))
	claim(task.ID, 200)

	system := r
	system.Runtimes = []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{domain.WindowsDirectCapability, domain.WindowsSystemCapability}}}
	must(s.PutRunner(system))
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.ID = "capability-without-selection"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Action = ""
	wf, _ = s.Workflow(wf.ID)
	wf.Nodes[0].WindowsExecution = domain.WindowsExecutionSystem
	must(s.PutWorkflow(wf))
	run, err = e.StartWithRepositories(t.Context(), wf.ID, "", nil, domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID})
	must(err)
	task.RunID, task.Invocation.RunID = run.ID, run.ID
	task.Workspace, task.Sandbox = "runs/"+run.ID+"/workspace", run.WorkflowSnapshot.SandboxSnapshot
	task.ID = "missing-action"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.ID = "system-disabled"
	must(s.PutRunnerTask(task))
	must(s.PutRunner(r))
	claim(task.ID, 204)
	must(s.PutRunner(system))
	task.ID = "system-retry"
	task.MaxAttempts = 2
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.MaxAttempts = 1
	task.ID = "modified"
	task.Command = "echo changed"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.ID = "system-ok"
	task.Command = "echo ok"
	must(s.PutRunnerTask(task))
	claim(task.ID, 200)
}
