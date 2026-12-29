package engine

import (
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestRunnerLocalGitFrozenDispatch(t *testing.T) {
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
	project := domain.Project{ID: "local-source", Name: "local-source", OwnerID: 801}
	must(s.PutProject(project))
	machine := domain.Runner{
		ID: "windows-local", Name: "Windows", OwnerUserID: project.OwnerID, OS: "windows",
		Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit,
		Runtimes: []domain.RunnerRuntime{
			{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{domain.WindowsDirectCapability}},
			{Provider: "codex", Status: domain.RuntimeStatusOnline, Capabilities: []string{domain.RunnerCapabilityWindowsLocalGitV1}},
		},
	}
	must(s.PutRunner(machine))
	must(s.SetRunnerSharedProjects(machine.ID, project.OwnerID, []string{project.ID}))
	remoteRepo := domain.Repository{
		ID: "code", ProjectID: project.ID, Name: "code", DefaultBranch: "main",
		Provider: domain.RepositoryProviderHTTPS, CloneURL: "https://example.test/code.git", IntegrateBranch: "integration",
	}
	must(s.PutRepository(remoteRepo))
	if _, err := s.SetRepositoryRunnerLocalGit(project.ID, "code", machine.ID, project.OwnerID); err != repo.ErrLocalGitIntegration {
		t.Fatalf("expected integration conflict, got %v", err)
	}
	if saved, _ := s.Repository("code"); saved.IntegrateBranch != "integration" || saved.LocalGit != nil {
		t.Fatal("refused selection changed the integration settings")
	}
	remoteRepo.IntegrateBranch = ""
	must(s.PutRepository(remoteRepo))
	if _, err := s.SetRepositoryRunnerLocalGit(project.ID, "code", machine.ID, project.OwnerID+1); err == nil {
		t.Fatal("registered another user's machine as a source")
	}
	registered, err := s.SetRepositoryRunnerLocalGit(project.ID, "code", machine.ID, project.OwnerID)
	must(err)
	repeated, err := s.SetRepositoryRunnerLocalGit(project.ID, "code", machine.ID, project.OwnerID)
	must(err)
	if repeated.LocalGit == nil || *repeated.LocalGit != *registered.LocalGit || !repeated.UpdatedAt.Equal(registered.UpdatedAt) {
		t.Fatal("repeated source selection changed the repository")
	}
	must(s.PutRepository(domain.Repository{
		ID: registered.ID, ProjectID: project.ID, Name: "renamed",
	}))
	renamed, ok := s.Repository(registered.ID)
	if !ok || renamed.Name != "renamed" || renamed.DefaultBranch != "main" ||
		renamed.Provider != domain.RepositoryProviderRunnerLocalGit ||
		renamed.LocalGit == nil || *renamed.LocalGit != *registered.LocalGit {
		t.Fatal("rename did not preserve the local Git source")
	}
	remote := registered
	remote.Provider, remote.CloneURL, remote.LocalGit = domain.RepositoryProviderHTTPS, "https://example.test/code.git", nil
	if err := s.PutRepository(remote); err == nil {
		t.Fatal("ordinary repository write replaced the local source")
	}
	source := domain.RunnerLocalGitSnapshot{
		RunnerLocalGitSource: *registered.LocalGit, ProjectID: project.ID, RepositoryID: registered.ID,
		BaseRef: "refs/heads/main", BaseCommit: strings.Repeat("a", 40),
	}
	repositories := []domain.RepositoryContext{{
		RepositoryID: source.RepositoryID, Provider: domain.RepositoryProviderRunnerLocalGit, BaseBranch: "main", LocalGit: &source,
	}}
	profile := domain.SandboxProfile{ID: domain.WindowsDirectPrefix + project.ID + "-" + machine.ID, Name: "direct", ProjectID: project.ID, Driver: domain.SandboxDriverWindowsDirect, DirectRunnerID: machine.ID}
	must(s.PutSandbox(profile))
	wf := domain.WorkflowDefinition{
		ID: "local-flow", Name: "Local", ProjectID: project.ID, SandboxProfileID: profile.ID, DirectRunnerID: machine.ID,
		Nodes: []domain.WorkflowNode{{ID: "step", Name: "Step", Type: "script", Script: "echo fixture", ExecutionRunnerID: machine.ID}},
	}
	must(s.PutWorkflow(wf))
	e := New(s, nil)
	e.ConfigureExecution("", "", 0, false)
	ec := domain.TelemetryContext{ProjectID: project.ID, IssueID: "issue", ResponsibleUserID: project.OwnerID, IssueRunnerID: machine.ID}
	check, err := e.PreflightSOPRun(t.Context(), wf.ID, repositories, ec)
	must(err)
	if check.LocalGit == nil || *check.LocalGit != source {
		t.Fatalf("preflight lost source: %+v", check.LocalGit)
	}
	run, err := e.StartWithRepositories(t.Context(), wf.ID, "", repositories, ec)
	must(err)
	stored, ok := s.RunState(run.ID)
	if !ok || stored.Repository.LocalGit == nil || *stored.Repository.LocalGit != source || stored.Repository.WorkBranch == "" {
		t.Fatal("run did not freeze source and new work branch")
	}
	stored.ExecutionContext.Language = "en"
	if hint := existingMRBlurb(nil, stored); !strings.Contains(hint, "Commit the changes") || strings.Contains(hint, "Push") || strings.Contains(hint, "PR/MR") {
		t.Fatalf("local delivery hint requires a remote: %q", hint)
	}
	if hint := promptRepositoryLine(stored); !strings.Contains(hint, source.BaseCommit) || !strings.Contains(hint, stored.Repository.WorkBranch) {
		t.Fatalf("local repository prompt lost the frozen baseline or work branch: %q", hint)
	}
	invocation := &domain.RunnerInvocation{}
	bindRunnerRepositories(invocation, stored, "", "")
	if len(invocation.Repositories) != 1 || invocation.Repositories[0].LocalGit == nil ||
		*invocation.Repositories[0].LocalGit != source || invocation.Repositories[0].Ref != source.BaseRef ||
		invocation.Repositories[0].CloneURL != "" || invocation.GitHTTPUserID != 0 {
		t.Fatalf("incorrect runner projection: %+v", invocation.Repositories)
	}
	task := domain.RunnerTask{
		ID: "claimed", NodeID: "step", RunID: run.ID, Provider: "codex", RunnerID: machine.ID, LeaseOwner: machine.ID,
		Sandbox: &domain.RunnerSandboxSpec{Profile: stored.WorkflowSnapshot.SandboxSnapshot.Profile}, Invocation: invocation,
	}
	must(e.ValidateDirectClaim(task, machine.ID))
	for _, name := range []string{"missing snapshot", "wrong ref", "old runner"} {
		t.Run(name, func(t *testing.T) {
			input := slices.Clone(repositories)
			switch name {
			case "missing snapshot":
				input[0].LocalGit = nil
			case "wrong ref":
				changed := source
				changed.BaseRef = "refs/heads/other"
				input[0].LocalGit = &changed
			case "old runner":
				old := machine
				old.Runtimes = slices.Clone(machine.Runtimes)
				old.Runtimes[1].Capabilities = nil
				must(s.PutRunner(old))
				t.Cleanup(func() { must(s.PutRunner(machine)) })
			}
			if _, err := e.PreflightSOPRun(t.Context(), wf.ID, input, ec); err == nil {
				t.Fatal("invalid source was accepted by preflight")
			}
			if _, err := e.StartWithRepositories(t.Context(), wf.ID, "", input, ec); err == nil {
				t.Fatal("invalid source started a run")
			}
		})
	}
	other := machine
	other.ID = "replacement-machine"
	must(s.PutRunner(other))
	must(s.SetRunnerSharedProjects(other.ID, project.OwnerID, []string{project.ID}))
	_, err = s.SetRepositoryRunnerLocalGit(project.ID, registered.ID, other.ID, project.OwnerID)
	must(err)
	if err := e.ValidateDirectClaim(task, machine.ID); err == nil {
		t.Fatal("claim reused an obsolete source selection")
	}
}
