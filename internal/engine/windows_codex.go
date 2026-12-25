package engine

import (
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// A retry would reuse the original owner's target without a fresh selection.
func CheckRunReactivation(r domain.Run) error {
	if r.ExecutionContext.WindowsCodex != nil {
		return apperr.New(apperr.Conflict, "Windows 个人执行机器不支持重试或续跑，请由机主重新发起运行")
	}
	return nil
}

// Both manual preflight and start resolve the node binding before any
// automatic sandbox selection, credential lookup or executor fallback.
func (e *Engine) selectWindowsCodex(wf domain.WorkflowDefinition, ec *domain.TelemetryContext, repositories []domain.RepositoryContext, preview bool) error {
	requested := ec.WindowsCodex
	ec.WindowsCodex = nil
	if ec.ExecutionRunnerID == "" && requested == nil {
		return nil
	}
	r, ok := e.repo.Runner(ec.ExecutionRunnerID)
	if !ok || !r.IsWindows() {
		if requested != nil {
			return apperr.New(apperr.Conflict, "已确认的 Windows 机器绑定发生变化，请重新预检")
		}
		return nil
	}
	if !ec.WorkflowRunnerPinned || ec.ExecutionPinned || ec.ManualRunUserID != r.OwnerUserID ||
		ec.ResponsibleUserID != r.OwnerUserID || ec.ExecutionPool != "" || ec.ParentRunID != "" ||
		ec.WorkspaceRunID != "" || ec.ScheduleJobID != "" || ec.SharedScheduleID != "" || ec.IssueID != "" ||
		ec.IssueRunnerID != "" || ec.BotOriginID != "" || ec.IsEvolutionReplay() ||
		wf.ProjectID == "" || wf.ProjectID != ec.ProjectID || wf.Generic || wf.Shared {
		return apperr.New(apperr.Conflict, "Windows 个人执行机器仅允许机主在本项目手动启动已指定机器的 LOOP")
	}
	if len(wf.Nodes) != 1 || wf.Nodes[0].Type != "agent" || strings.TrimSpace(wf.Nodes[0].ExecutionRunnerID) != r.ID ||
		len(wf.Edges) != 0 || wf.AutoSelectSandbox || wf.BrowserVerification || wf.Preview != nil ||
		len(repositories)+len(wf.ProjectCredentialIDs)+len(wf.Requirements) != 0 || ec.KnowledgeRefs != nil && len(*ec.KnowledgeRefs) != 0 {
		return apperr.New(apperr.Conflict, "Windows 仅支持显式选机、无仓库和附加能力的单节点 Codex LOOP")
	}
	n := wf.Nodes[0]
	if n.Script != "" || n.Command != "" || n.RunOnWorkspaceRebuild || len(n.CredentialEnv)+len(n.KnowledgeRefs)+len(n.ArtifactOutputs) != 0 ||
		n.TaskPrompt != "" || n.NodePrompt != "" || n.RejectTo != "" || n.OnFailure != "fail" ||
		n.ExecutionScope == domain.ExecutionScopeRepositories || n.ExecutorID != "" && n.ExecutorID != "codex" || n.MaxAttempts != 1 || n.MaxReworks != 0 {
		return apperr.New(apperr.Conflict, "Windows Codex 单节点不支持脚本、外部输入、重试或其他执行器")
	}
	if !r.WindowsCodexReady() {
		return apperr.New(apperr.Conflict, domain.WindowsCodexUnavailable)
	}
	role, found := workflowAgent(e.repo, wf, n.AgentID)
	if !found {
		return apperr.New(apperr.Conflict, "所选 Codex 角色不可用")
	}
	selection := &domain.WindowsCodexSelection{
		WorkflowID: wf.ID, WorkflowRevision: wf.Revision, SandboxProfileID: wf.SandboxProfileID,
		RunnerVersion: r.RunnerVersion, AuthMode: r.Runtimes[0].AuthMode, AgentPromptHash: domain.ContentHash(role.Prompt),
		MaterialPath: domain.WindowsCodexMaterialPath,
		Identity:     r.Runtimes[0].WindowsIdentity,
		RunnerID:     r.ID, ProjectID: wf.ProjectID, OwnerUserID: r.OwnerUserID, CLIVersion: r.Runtimes[0].Version,
		NodeID: n.ID, AgentID: n.AgentID, AgentVersion: role.Version, Model: role.Model, Effort: role.Effort,
		GateResultPath: gateResultPath(n.ID, 1),
	}
	if requested != nil {
		selection.MaterialSHA256 = requested.MaterialSHA256
	}
	if err := selection.CheckRole(role); err != nil {
		return apperr.New(apperr.Conflict, err.Error())
	}
	if err := r.CheckWindowsCodexSelection(selection); err != nil {
		return apperr.New(apperr.Conflict, err.Error())
	}
	// Only the digest is operator input. Re-resolve every other field under
	// this actor, then compare to the complete reviewed snapshot.
	if !preview && (requested == nil || !selection.ValidMaterial() || *requested != *selection) {
		return apperr.New(apperr.Conflict, "Windows 机器、账号、角色、模型或材料未确认或已变化，请重新预检")
	}
	ec.WindowsCodex = selection
	return nil
}

func runnerSupportsProfile(r domain.Runner, ec domain.TelemetryContext, p domain.SandboxProfile) bool {
	if r.IsWindows() || ec.WindowsCodex != nil {
		return ec.WindowsCodex != nil && p.ID == ec.WindowsCodex.SandboxProfileID && p.ProjectID == ec.ProjectID && !p.Shared &&
			p.WindowsCodexProfile() && r.CheckWindowsCodexSelection(ec.WindowsCodex) == nil
	}
	return p.Driver == domain.SandboxDriverDocker || r.SupportsNativeSandbox(p.Driver)
}
