package engine

import (
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestWindowsDirectBinding(t *testing.T) {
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
	p := domain.Project{ID: "direct-project", OwnerID: 801}
	must(s.PutProject(p))
	r := domain.Runner{ID: "win", Name: "win", OwnerUserID: p.OwnerID, OS: "windows", Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{"terminal", "windows-direct-v1"}}}}
	must(s.PutRunner(r))
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID}))
	wf := domain.WorkflowDefinition{ID: "win-workflow", Name: "script", ProjectID: p.ID, SandboxProfileID: repo.TestNativeSandboxID, Nodes: []domain.WorkflowNode{{ID: "step", Type: "script", Script: "echo ok", ExecutionRunnerID: r.ID}}}
	must(s.PutWorkflow(wf))
	e := New(s, nil)
	e.ConfigureExecution("", "", 0, false)
	ec := domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID}
	_, pre := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec)
	_, start := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec)
	t.Logf("native preflight=%v start=%v", pre, start)
	if pre == nil || start == nil {
		t.Fatal("native isolation downgraded")
	}
	profile := domain.SandboxProfile{ID: "windows-direct-direct-project-win", DirectRunnerID: r.ID, Name: "Windows direct", ProjectID: p.ID, Driver: "windows-direct"}
	must(s.PutSandbox(profile))
	wf, _ = s.Workflow(wf.ID)
	wf.SandboxProfileID = profile.ID
	wf.DirectRunnerID = r.ID
	must(s.PutWorkflow(wf))
	check, err := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec)
	must(err)
	if check.Machine != r.ID || check.Target != "runner" {
		t.Fatal(check)
	}
	run, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec)
	must(err)
	spec, err := e.runnerSandboxSpec(run)
	must(err)
	if spec.Profile.Driver != profile.Driver || spec.Profile.ID != profile.ID || spec.Profile.DirectRunnerID != r.ID || !run.ExecutionContext.WorkflowRunnerPinned {
		t.Fatal(spec)
	}
	for _, tc := range []struct {
		name   string
		change func(*domain.Runner)
	}{
		{"offline", func(v *domain.Runner) { v.Status = domain.RunnerStatusOffline }},
		{"platform", func(v *domain.Runner) { v.OS = "linux" }},
		{"version", func(v *domain.Runner) { v.RunnerVersion = "0.13.7" }},
		{"unadvertised", func(v *domain.Runner) { v.Runtimes = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := r
			tc.change(&changed)
			must(s.PutRunner(changed))
			defer func() { must(s.PutRunner(r)) }()
			if _, err := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec); err == nil {
				t.Fatal("accepted preflight")
			}
			if _, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec); err == nil {
				t.Fatal("accepted start")
			}
			if _, err := e.runnerSandboxSpec(run); err == nil {
				t.Fatal("accepted dispatch")
			}
		})
	}
	if _, err := e.runnerSandboxSpec(run); err != nil {
		t.Fatal(err)
	}
	other := r
	other.ID = "other"
	must(s.PutRunner(other))
	must(s.SetRunnerSharedProjects(other.ID, p.OwnerID, []string{p.ID}))
	task := domain.RunnerTask{ID: "queued", RunnerID: run.ExecutionContext.ExecutionRunnerID, RunID: run.ID, Provider: "terminal", Sandbox: spec, Workspace: runnerWorkspaceRel(run, "step")}
	must(s.PutRunnerTask(task))
	if _, ok, err := s.ClaimRunnerTask(other.ID, []string{"terminal"}, time.Now(), time.Minute); err != nil || ok {
		t.Fatalf("wrong runner claim=%v err=%v", ok, err)
	}
	claimed, ok, err := s.ClaimRunnerTask(r.ID, []string{"terminal"}, time.Now(), time.Minute)
	must(err)
	if !ok || claimed.Sandbox == nil || claimed.Sandbox.Profile.DirectRunnerID != r.ID || claimed.RunnerID != r.ID || claimed.Workspace != "runs/"+run.ID+"/workspace" {
		t.Fatal("lost binding in task queue")
	}
	ec.IssueRunnerID = other.ID
	if _, err := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec); err == nil {
		t.Fatal("issue reassigned a dedicated machine")
	}
	ec.IssueRunnerID = ""
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, nil))
	if _, err := e.runnerSandboxSpec(run); err == nil {
		t.Fatal("revoked runner still dispatchable")
	}
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID}))
	wf.Nodes[0].ExecutionRunnerID = ""
	if _, err := e.PreflightSOPDefinition(t.Context(), wf, nil, ec); err == nil {
		t.Fatal("unbound direct workflow")
	}
	run.WorkflowSnapshot.SandboxSnapshot = nil
	if _, err := e.runnerSandboxSpec(run); err == nil {
		t.Fatal("missing snapshot")
	}
	for _, driver := range []string{"local", "windows-direct"} {
		bad := profile
		bad.Driver = driver
		bad.NetworkDisabled = true
		if err := s.PutSandbox(bad); err == nil {
			t.Fatal("accepted incompatible profile", driver)
		}
	}
}
