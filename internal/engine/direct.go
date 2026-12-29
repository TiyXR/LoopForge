package engine

import (
	"fmt"
	"reflect"
	"slices"

	"agentflow/internal/domain"
)

// ValidateDirectClaim rechecks current project access and capabilities after
// leasing, before the API attaches credentials or hands a task to a runner.
func (e *Engine) ValidateDirectClaim(task domain.RunnerTask, runnerID string) error {
	run, err := e.repo.RunWithNodes(task.RunID)
	frozen := run.WorkflowSnapshot.SandboxSnapshot
	if err != nil || run.ID == "" || runnerID == "" || task.LeaseOwner != runnerID || task.RunnerID != runnerID || task.Sandbox == nil || frozen == nil ||
		frozen.Profile.Driver != domain.SandboxDriverWindowsDirect || frozen.Profile.DirectRunnerID != runnerID ||
		!reflect.DeepEqual(frozen.Profile, task.Sandbox.Profile) || task.Sandbox.Dockerfile != nil {
		return fmt.Errorf("direct task does not match the frozen run and runner")
	}
	if err := e.requireDirectBinding(run.WorkflowSnapshot, run.ExecutionContext, frozen.Profile); err != nil {
		return err
	}
	if run.Repository.LocalGit != nil && task.IsWorkflowNodeTask() {
		if task.Provider == "codex" {
			source, err := e.validateLocalGitSource(run.RepositoryContexts(), run.ExecutionContext, frozen.Profile)
			if err != nil {
				return err
			}
			inv := task.Invocation
			if source == nil || inv == nil || inv.Repository != nil || len(inv.Repositories) != 1 {
				return fmt.Errorf("local Git task does not match its frozen repository")
			}
			checkout := inv.Repositories[0]
			if checkout.LocalGit == nil || *checkout.LocalGit != *source || checkout.RepositoryID != source.RepositoryID ||
				checkout.Ref != source.BaseRef || checkout.WorkBranch != run.Repository.WorkBranch || checkout.Dir != run.Repository.WorkspaceDir ||
				checkout.CloneURL != "" {
				return fmt.Errorf("local Git task does not match its frozen checkout")
			}
		} else if task.Invocation != nil && (task.Invocation.Repository != nil || len(task.Invocation.Repositories) != 0) {
			return fmt.Errorf("local Git checkout requires desktop Codex")
		}
	}
	if task.Provider == domain.WindowsDesktopProvider {
		r, _ := e.repo.Runner(runnerID)
		if r.WindowsDesktopStatus() != domain.RuntimeStatusOnline {
			return fmt.Errorf("等待桌面")
		}
	}
	expected, err := directScriptAction(run, task)
	if err != nil {
		return err
	}
	if task.Action != expected && (task.Action == domain.RunnerTaskActionWindowsSystemScript || expected != "") {
		return fmt.Errorf("Windows system action does not match frozen script")
	}
	return nil
}

// Only the frozen node can opt into a system or desktop script. Check the same payload
// before enqueue and after lease, without consulting the editable workflow.
func directScriptAction(run domain.Run, task domain.RunnerTask) (string, error) {
	node := nodesByID(run.WorkflowSnapshot)[task.NodeID]
	desktop := node.WindowsExecution == domain.WindowsExecutionDesktop
	if desktop != (task.Provider == domain.WindowsDesktopProvider) {
		return "", fmt.Errorf("Windows desktop provider does not match frozen node")
	}
	if !desktop && node.WindowsExecution != domain.WindowsExecutionSystem {
		return "", nil
	}
	language := node.ScriptLanguage
	if language == "" || language == "shell" {
		language = "powershell"
	}
	inv := task.Invocation
	if node.Type != "script" || (!desktop && task.Provider != "terminal") || task.MaxAttempts != 1 || task.Command == "" || task.Command != node.Script ||
		!slices.Equal(task.Args, node.ScriptArgs) || task.Workspace != runnerWorkspaceRel(run, node.ID) ||
		inv == nil || inv.RunID != run.ID || inv.NodeID != node.ID || inv.DirectScriptLanguage != language {
		return "", fmt.Errorf("Windows task does not match frozen script %q", node.ID)
	}
	if desktop {
		if task.Action != "" || task.Prompt != "" || inv.HumanContext != "" || len(task.ProjectCredentialIDs) != 0 || len(task.ProjectCredentialEnv) != 0 ||
			inv.Repository != nil || len(inv.Repositories)+len(inv.Inputs)+len(inv.ArchivedFiles)+len(inv.StaleInputs)+len(inv.Artifacts) != 0 ||
			len(inv.MCPCallServers)+len(inv.Assets.MCPServers)+len(inv.Assets.MCPFiles) != 0 || inv.ArtifactDirectory != "" || inv.GateResultPath != "" ||
			!inv.ReportOutputs || !inv.ArtifactTransfer || inv.RecoverOutputs || len(inv.RetainedOutputSHA256) != 0 ||
			!slices.Equal(inv.OutputFiles, artifactOutputFiles(run, node)) || !slices.Equal(inv.FreshOutputFiles, inv.OutputFiles) {
			return "", fmt.Errorf("invalid desktop script inputs or window outputs for %q", node.ID)
		}
		return "", nil
	}
	return domain.RunnerTaskActionWindowsSystemScript, nil
}

// Check the selected profile against the resolved native workflow binding,
// including nested steps. A project default or available pool is insufficient.
func (e *Engine) requireDirectBinding(wf domain.WorkflowDefinition, ec domain.TelemetryContext, p domain.SandboxProfile) error {
	if err := wf.ValidateDirectSelection(p); err != nil {
		return err
	}
	if p.Driver != domain.SandboxDriverWindowsDirect {
		return nil
	}
	if ec.ProjectID != p.ProjectID || !ec.WorkflowRunnerPinned ||
		ec.ExecutionMode != domain.ExecutionModeRunner || ec.ExecutionPool != "" || ec.ExecutionRunnerID != p.DirectRunnerID || ec.IsEvolutionReplay() {
		return fmt.Errorf("Windows direct execution requires a private workflow explicitly bound to %q", p.DirectRunnerID)
	}
	if ec.WorkspaceRunID != "" || ec.ParentRunID != "" {
		return fmt.Errorf("Windows direct execution requires a new workspace")
	}
	system, desktop := false, false
	for _, node := range wf.Nodes {
		system = system || node.WindowsExecution == domain.WindowsExecutionSystem
		desktop = desktop || node.WindowsExecution == domain.WindowsExecutionDesktop
		if node.Type != "script" && node.Type != "command" {
			continue
		}
		if normalizeExecutionScope(node.ExecutionScope) != domain.ExecutionScopeRun || len(routeLabels(wf, node.ID)) != 0 || node.RunOnWorkspaceRebuild {
			return fmt.Errorf("Windows direct script %s requires run scope without routing or rebuild scripts", node.ID)
		}
	}
	if err := e.requireWorkflowRunner(ec.ProjectID, ec.ResponsibleUserID, p.DirectRunnerID); err != nil {
		return err
	}
	r, _ := e.repo.Runner(p.DirectRunnerID)
	if !r.SupportsWindowsDirect() {
		return fmt.Errorf("runner %q does not advertise %s", r.ID, domain.WindowsDirectCapability)
	}
	if desktop && r.WindowsDesktopStatus() == domain.RuntimeStatusDisabled {
		return fmt.Errorf("runner %q does not support %s", r.ID, domain.WindowsDesktopProvider)
	}
	if system && !r.SupportsWindowsSystem() {
		return fmt.Errorf("runner %q does not advertise %s", r.ID, domain.WindowsSystemCapability)
	}
	return nil
}
