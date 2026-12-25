package engine

import (
	"errors"

	"agentflow/internal/domain"
)

// Use the same catalog and attempts for assembling a task and checking it
// again at enqueue, claim and first start. Nothing from session restore,
// automatic credential resolution or a generic Git workspace crosses here.
func (e *Engine) prepareWindowsRoleTask(run domain.Run, task *domain.RunnerTask) error {
	inv := task.Invocation
	s := *inv.WindowsCodex
	node := run.Nodes[task.NodeID]
	if node == nil || node.Attempt < 1 || len(inv.Agent.ArtifactOutputs) != 1 || inv.Agent.WindowsOutputSchema == "" ||
		len(run.RepositoryContexts()) != 0 || !inv.DisableBrowser || inv.CredentialSource != domain.RuntimeAuthLocal {
		return errors.New("Windows 角色节点的绑定或尝试无效")
	}
	facts, err := e.repo.WindowsDesignFacts(run.ID)
	if err != nil {
		return err
	}
	input, err := facts.RoleInput(task.NodeID)
	if err != nil {
		return err
	}
	b, err := domain.ParseWindowsDesignBrief(input.Prompt)
	if err != nil {
		return err
	}
	s.NodeID, s.AgentID, s.AgentVersion, s.AgentPromptHash = task.NodeID, inv.Agent.ID, inv.Agent.Version, domain.ContentHash(inv.Agent.Prompt)
	s.GateResultPath = gateResultPath(task.NodeID, node.Attempt)
	task.Workspace = domain.WindowsRoleWorkspace(run.ID, task.NodeID, node.Attempt)
	task.Prompt = input.Prompt
	inv.WindowsCodex = &s
	inv.NodeAttempt = node.Attempt
	inv.WindowsCandidateSHA, inv.WindowsFeedback = input.CandidateSHA, input.Feedback
	inv.GateResultPath = s.GateResultPath
	inv.OutputFiles = []string{inv.Agent.ArtifactOutputs[0].Path, s.GateResultPath}
	inv.ReportOutputs, inv.ArtifactTransfer = true, true
	for _, source := range input.Artifacts {
		a, err := b.WindowsInput(domain.WindowsRoleKey(inv.Agent), source)
		if err != nil {
			return err
		}
		inv.Inputs = append(inv.Inputs, runnerInputFile(a, artifactInputRelPath(run, a), true))
	}
	role, err := domain.FreezeWindowsCodexRole(*task, domain.WindowsRoleKey(inv.Agent), b.RuleVersion, inv.Agent.WindowsOutputSchema)
	if err != nil {
		return err
	}
	inv.WindowsRole = &role
	return nil
}

func (e *Engine) checkWindowsRoleResult(runID, nodeID string, attempt int, artifacts []domain.Artifact) error {
	f, err := e.repo.WindowsDesignFacts(runID)
	if err != nil {
		return err
	}
	return f.CheckRoleResult(nodeID, attempt, artifacts)
}
