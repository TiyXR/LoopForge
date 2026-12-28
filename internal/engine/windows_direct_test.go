package engine

import (
	"context"
	"errors"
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

func TestWindowsSystemDispatch(t *testing.T) {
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
	e := New(s, nil)
	e.ConfigureExecution("", "", 0, false)
	p := domain.Project{ID: "p", OwnerID: 801}
	must(s.PutProject(p))
	r := domain.Runner{ID: "win", Name: "win", OwnerUserID: p.OwnerID, OS: "windows", Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{domain.WindowsDirectCapability}}}}
	must(s.PutRunner(r))
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID}))
	profile := domain.SandboxProfile{ID: "windows-direct-p-win", DirectRunnerID: r.ID, Name: "Windows direct", ProjectID: p.ID, Driver: domain.SandboxDriverWindowsDirect}
	must(s.PutSandbox(profile))
	node := domain.WorkflowNode{ID: "step", Type: "script", Script: "echo ok", ScriptArgs: []string{"中文 1"}, ExecutionRunnerID: r.ID, WindowsExecution: domain.WindowsExecutionSystem}
	wf := domain.WorkflowDefinition{ID: "wf", Name: "script", ProjectID: p.ID, SandboxProfileID: profile.ID, DirectRunnerID: r.ID, Nodes: []domain.WorkflowNode{node}}
	if validateNodeMode(wf.ID, node, false) == nil {
		t.Fatal("system on non-direct")
	}
	for _, bad := range []domain.WorkflowNode{{Type: "script", Script: "ok", WindowsExecution: "SYSTEM"}, {Type: "agent", WindowsExecution: "system"}} {
		if validateNodeMode(wf.ID, bad, true) == nil {
			t.Fatal("invalid execution", bad)
		}
	}
	must(s.PutWorkflow(wf))
	ec := domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID}
	if _, err := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec); err == nil {
		t.Fatal("preflight without system capability")
	}
	if _, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec); err == nil {
		t.Fatal("started without system capability")
	}
	r.Runtimes[0].Capabilities = append(r.Runtimes[0].Capabilities, domain.WindowsSystemCapability)
	must(s.PutRunner(r))
	_, err = e.PreflightSOPRun(t.Context(), wf.ID, nil, ec)
	must(err)
	start := func() domain.Run {
		t.Helper()
		run, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec)
		must(err)
		return run
	}
	run := start()
	wf, _ = s.Workflow(wf.ID)
	wf.Nodes[0].WindowsExecution = domain.WindowsExecutionBackground
	must(s.PutWorkflow(wf))
	r.Runtimes[0].Capabilities = r.Runtimes[0].Capabilities[:1]
	must(s.PutRunner(r))
	if _, err := e.runnerSandboxSpec(run); err == nil {
		t.Fatal("dispatch after capability removed")
	}
	ordinary := start()
	e.ConfigureExecution("system-test", "test-host", time.Minute, true)
	run = leaseRunnerDispatch(t, e, run)
	ordinary = leaseRunnerDispatch(t, e, ordinary)
	r.Runtimes[0].Capabilities = append(r.Runtimes[0].Capabilities, domain.WindowsSystemCapability)
	must(s.PutRunner(r))
	for _, tc := range []struct {
		run    domain.Run
		action string
	}{{run, domain.RunnerTaskActionWindowsSystemScript}, {ordinary, ""}} {
		e.SetRunnerDispatchNotify(func(string) {
			task, ok, err := s.ClaimRunnerTask(r.ID, []string{"terminal"}, time.Now(), time.Minute)
			must(err)
			if !ok || task.Action != tc.action || task.MaxAttempts != 1 {
				t.Fatalf("claim=%v action=%q max=%d", ok, task.Action, task.MaxAttempts)
			}
			must(e.ValidateDirectClaim(task, r.ID))
			if tc.action != "" {
				changed := task
				changed.Args = nil
				if e.ValidateDirectClaim(changed, r.ID) == nil {
					t.Fatal("changed system arguments")
				}
			}
			must(s.CompleteRunnerTask(task.ID, r.ID, domain.RunnerTaskSuccess, nil, "ok", "", nil, nil, time.Now()))
		})
		sb := &runEnvironment{sandbox: &cvESandbox{id: "sb", workspace: t.TempDir()}}
		_, err = e.dispatchRunnerScript(t.Context(), r.ID, tc.run, tc.run.Generation, node.ID, runnerWorkspaceRel(tc.run, node.ID), "powershell", node.Script, "", nil, sb, "", "", "", domain.AgentAssetBundle{}, nil, node.ScriptArgs...)
		must(err)
	}
}

func TestWindowsDesktopDispatch(t *testing.T) {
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
	e := New(s, nil)
	e.ConfigureExecution("", "", 0, false)
	p := domain.Project{ID: "p", OwnerID: 801}
	must(s.PutProject(p))
	r := domain.Runner{ID: "win", Name: "win", OwnerUserID: p.OwnerID, OS: "windows", Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: "online", Capabilities: []string{domain.WindowsDirectCapability}}}}
	must(s.PutRunner(r))
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID}))
	profile := domain.SandboxProfile{ID: "windows-direct-p-win", Name: "Windows", Driver: domain.SandboxDriverWindowsDirect, DirectRunnerID: r.ID, ProjectID: p.ID}
	must(s.PutSandbox(profile))
	node := domain.WorkflowNode{ID: "step", Type: "script", Script: "echo ok", ExecutionRunnerID: r.ID, WindowsExecution: domain.WindowsExecutionDesktop, ArtifactOutputs: []domain.ArtifactContract{{Name: "window", Path: "window.png", Required: true}}}
	wf := domain.WorkflowDefinition{ID: "wf", Name: "wf", ProjectID: p.ID, SandboxProfileID: profile.ID, DirectRunnerID: r.ID, Nodes: []domain.WorkflowNode{node}}
	must(s.PutWorkflow(wf))
	ec := domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID}
	if _, err := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec); err == nil {
		t.Fatal("unsupported desktop")
	}
	r.Runtimes = append(r.Runtimes, domain.RunnerRuntime{Provider: domain.WindowsDesktopProvider, Status: domain.RuntimeStatusOffline})
	must(s.PutRunner(r))
	_, err = e.PreflightSOPRun(t.Context(), wf.ID, nil, ec)
	must(err)
	run, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec)
	must(err)
	wf, _ = s.Workflow(wf.ID)
	wf.Nodes[0].WindowsExecution = ""
	must(s.PutWorkflow(wf))
	e.ConfigureExecution("desktop-test", "host", time.Minute, true)
	run = leaseRunnerDispatch(t, e, run)
	sb := &runEnvironment{sandbox: &cvESandbox{id: "sb", workspace: t.TempDir()}}
	sb.beginReportedOutputs(node.ID, nil).transfer = true
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var notified, waiting bool
	e.SetRunnerDispatchNotify(func(p string) { notified = p == domain.WindowsDesktopProvider })
	_, err = e.dispatchRunnerScript(ctx, r.ID, run, run.Generation, node.ID, runnerWorkspaceRel(run, node.ID), "powershell", node.Script, "", node.ArtifactOutputs, sb, "", "", "", domain.AgentAssetBundle{}, func(ev domain.TelemetryEvent) {
		if ev.Name == "runner.waiting_desktop" && ev.Message == "等待桌面" {
			waiting = true
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || !notified || !waiting {
		t.Fatalf("notified=%v waiting=%v err=%v", notified, waiting, err)
	}
	tasks := s.RunnerTasks()
	if len(tasks) != 1 || tasks[0].Status != domain.RunnerTaskCanceled || tasks[0].Attempt != 0 {
		t.Fatal("waiting task not canceled")
	}
	task, _ := s.RunnerTask(tasks[0].ID)
	if task.Provider != domain.WindowsDesktopProvider || task.Action != "" || task.Invocation == nil || !task.Invocation.ArtifactTransfer || len(task.Invocation.FreshOutputFiles) != 1 || task.Invocation.FreshOutputFiles[0] != "window.png" {
		t.Fatal("lost desktop projection")
	}
}
