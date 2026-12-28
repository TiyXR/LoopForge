package engine

import (
	"fmt"

	"agentflow/internal/domain"
)

// Check the selected profile against the resolved native workflow binding,
// including nested steps. A project default or available pool is insufficient.
func (e *Engine) requireDirectBinding(wf domain.WorkflowDefinition, ec domain.TelemetryContext, p domain.SandboxProfile) error {
	if p.Driver != domain.SandboxDriverWindowsDirect {
		return nil
	}
	if err := p.ValidateWindowsDirect(); err != nil {
		return err
	}
	if wf.AutoSelectSandbox || wf.Generic || wf.Shared || wf.ProjectID != p.ProjectID ||
		wf.SandboxProfileID != p.ID || ec.ProjectID != p.ProjectID || !ec.WorkflowRunnerPinned ||
		ec.ExecutionMode != domain.ExecutionModeRunner || ec.ExecutionPool != "" || ec.ExecutionRunnerID != p.DirectRunnerID || ec.IsEvolutionReplay() {
		return fmt.Errorf("Windows direct execution requires a private workflow explicitly bound to %q", p.DirectRunnerID)
	}
	if ec.WorkspaceRunID != "" || ec.ParentRunID != "" {
		return fmt.Errorf("Windows direct execution requires a new workspace")
	}
	for _, node := range wf.Nodes {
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
	return nil
}
