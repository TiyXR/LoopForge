package runner

import (
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsDirectTask(t *testing.T) {
	d := &Daemon{cfg: Config{Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: t.TempDir()}, state: daemonState{RunnerID: "win"}}
	p := domain.SandboxProfile{Driver: domain.SandboxDriverWindowsDirect, ProjectID: "p", ID: "windows-direct-p-win", DirectRunnerID: "win"}
	task := domain.RunnerTask{ID: "script", RunID: "r", RunnerID: "win", Provider: "terminal", Workspace: "runs/r/workspace", NodeID: "n", Command: "echo ok", Invocation: &domain.RunnerInvocation{DirectScriptLanguage: "powershell", RunID: "r", NodeID: "n"}, Sandbox: &domain.RunnerSandboxSpec{Profile: p}}
	if runtime.GOOS != "windows" {
		if d.cfg.ValidateMode() == nil || d.validateDirectTask(task) == nil {
			t.Fatal("direct enabled outside Windows")
		}
		return
	}
	for range 2 {
		d.refreshRuntimes(t.Context())
		rts := d.currentRuntimes()
		if len(rts) != 1 || rts[0].Provider != "terminal" || !slices.Contains(rts[0].Capabilities, domain.WindowsDirectCapability) {
			t.Fatal(rts)
		}
	}
	sb, release, err := d.acquireExecutionTaskSandbox(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	release()
	defer d.closeAllRunSandboxes(t.Context())
	if sb == nil || task.Sandbox.Profile.Driver != domain.SandboxDriverWindowsDirect {
		t.Fatal("lost frozen profile")
	}
	req := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationPrepare, RunID: "r", WorkspaceRunID: "r", WorkspaceLayout: domain.RunnerWorkspaceLayoutShared, Sandbox: task.Sandbox, Workflow: &domain.WorkflowDefinition{ProjectID: p.ProjectID, SandboxProfileID: p.ID}}
	root := filepath.Join(d.cfg.DefaultWorkspaceRoot, "runs", "r", "workspace")
	prep, err := d.workspaceSandboxTask(root, req)
	if err != nil {
		t.Fatal(err)
	}
	_, release, err = d.acquireTaskSandbox(t.Context(), prep)
	if err != nil {
		t.Fatal(err)
	}
	release()
	req.WorkspaceRunID = "other"
	if _, err = d.workspaceSandboxTask(root, req); err == nil {
		t.Fatal("borrowed workspace")
	}
	for _, op := range []string{domain.RunnerWorkspaceOperationConversationCLI, domain.RunnerWorkspaceOperationLoginModels} {
		if resp := d.readRunnerWorkspace(t.Context(), domain.RunnerWorkspaceRequest{Operation: op}); resp.Status != 403 {
			t.Fatal(resp.Status)
		}
	}
	if resp, start := d.maintenanceResponse(t.Context(), t.Context(), &domain.RunnerMaintenanceRequest{Provider: "codex"}); resp.Status != 403 || start != nil {
		t.Fatal(resp.Status)
	}
	for _, bad := range []func(*domain.RunnerTask){
		func(v *domain.RunnerTask) { v.Provider = "codex" },
		func(v *domain.RunnerTask) { v.Invocation = nil },
		func(v *domain.RunnerTask) { v.Sandbox = nil },
		func(v *domain.RunnerTask) { v.RunnerID = "other" },
		func(v *domain.RunnerTask) { v.Workspace = "runs/other/workspace" },
		func(v *domain.RunnerTask) { v.Action = domain.RunnerTaskActionIntegrate },
		func(v *domain.RunnerTask) {
			v.Sandbox = &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: "native"}}
		},
	} {
		v := task
		bad(&v)
		if _, _, err := d.acquireExecutionTaskSandbox(t.Context(), v); err == nil {
			t.Fatal("invalid task accepted")
		}
	}
	d.cfg.Direct = false
	if _, _, err := d.acquireExecutionTaskSandbox(t.Context(), task); err == nil {
		t.Fatal("reused direct sandbox without permission")
	}
}
