package engine

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestWindowsDirectSelection(t *testing.T) {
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
	p := domain.Project{ID: "p", OwnerID: 801}
	must(s.PutProject(p))
	r := domain.Runner{ID: "win", Name: "win", OwnerUserID: p.OwnerID, OS: "windows", Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{"terminal", "windows-direct-v1"}}}}
	must(s.PutRunner(r))
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID}))
	profile := domain.SandboxProfile{ID: "windows-direct-p-win", DirectRunnerID: r.ID, Name: "Windows direct", ProjectID: p.ID, Driver: "windows-direct"}
	docker := domain.SandboxProfile{ID: profile.ID, Name: "Docker", ProjectID: p.ID, Driver: "docker", Dockerfile: &domain.SandboxDockerfile{Content: "FROM scratch"}}
	must(s.PutSandbox(docker))
	wf := domain.WorkflowDefinition{ID: "wf", Name: "wf", ProjectID: p.ID, SandboxProfileID: profile.ID, Nodes: []domain.WorkflowNode{{ID: "step", Type: "script", Script: "echo ok", ExecutionRunnerID: r.ID}}}
	must(s.PutWorkflow(wf))
	e := New(s, nil)
	e.ConfigureExecution("", "", 0, false)
	ec := domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID}
	if err := s.PutSandbox(profile); err == nil {
		t.Error("in-place downgrade accepted")
	}
	must(s.DeleteSandbox(profile.ID))
	must(s.PutSandbox(profile))
	if _, err := e.PreflightSOPRun(t.Context(), wf.ID, nil, ec); err == nil {
		t.Error("historical workflow implicitly opted in")
	}
	if _, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, ec); err == nil {
		t.Error("historical workflow started after delete and recreate")
	}
	saved, _ := s.Workflow(wf.ID)
	if err := s.PutWorkflow(saved); err == nil {
		t.Fatal("implicit direct selection saved")
	}
	saved.DirectRunnerID = r.ID
	must(s.PutWorkflow(saved))
	_, err = e.PreflightSOPRun(t.Context(), wf.ID, nil, ec)
	must(err)
	for name, change := range map[string]func(*domain.SandboxProfile){
		"dockerfile":   func(v *domain.SandboxProfile) { v.Dockerfile = docker.Dockerfile },
		"dockerfileId": func(v *domain.SandboxProfile) { v.DockerfileID = "id" },
		"privileged":   func(v *domain.SandboxProfile) { v.Privileged = true },
		"cache":        func(v *domain.SandboxProfile) { v.DependencyCache = true },
	} {
		bad := profile
		change(&bad)
		if err := s.PutSandbox(bad); err == nil {
			t.Errorf("silently discarded %s", name)
		}
	}
}
