package domain

import (
	"encoding/json"
	"slices"
	"strings"
)

func (f WindowsDesignFacts) commonRule(b WindowsDesignBrief) (RuleDefinition, error) {
	var common RuleDefinition
	for _, r := range f.Rules {
		if r.Global && (r.Shared || r.ProjectID == f.Workflow.ProjectID) && slices.Contains(r.WorkflowIDs, f.Workflow.ID) {
			return RuleDefinition{}, errWindowsRole
		}
		if r.ID != b.RuleID {
			continue
		}
		header, _, _ := strings.Cut(r.Content, "\n")
		if common.ID != "" || r.Shared || r.Global || r.ProjectID != f.Workflow.ProjectID ||
			windowsDigest(r.Content) != b.RuleSHA256 || !slices.Contains(strings.Fields(header), b.RuleVersion) {
			return RuleDefinition{}, errWindowsRole
		}
		common = r
	}
	if common.ID == "" || (b.Focus != nil || b.RuleVersion == focusRules) && common.Priority != 100 {
		return RuleDefinition{}, errWindowsRole
	}
	return common, nil
}

// FreezeRoleSelection derives every project field from current definitions.
// Only the machine and its locally discovered login come from the caller.
func (f WindowsDesignFacts) FreezeRoleSelection(machine WindowsCodexSelection) (WindowsCodexSelection, error) {
	flow, err := CheckWindowsDesignWorkflow(f.Workflow, f.Agents)
	if err != nil {
		return WindowsCodexSelection{}, err
	}
	return f.roleSelection(flow, machine)
}

func (f WindowsDesignFacts) roleSelection(flow WindowsDesignFlow, machine WindowsCodexSelection) (WindowsCodexSelection, error) {
	var none WindowsCodexSelection
	wf, b, repo := f.Workflow, flow.Brief, f.Repository
	if machine.RunnerVersion != RunnerVersionWindowsRoles || machine.RunnerID == "" || machine.OwnerUserID <= 0 ||
		machine.CLIVersion != WindowsCodexVersion || machine.AuthMode != RuntimeAuthLocal || !machine.Identity.Valid() ||
		machine.MaterialPath != "" || machine.MaterialSHA256 != "" || wf.SandboxProfileID == "" ||
		wf.AutoSelectSandbox || wf.BrowserVerification || wf.Preview != nil || len(wf.ExecutorDefaults)+len(wf.ProjectCredentialIDs)+len(wf.Requirements) != 0 {
		return none, errWindowsRole
	}
	defaultBranch := strings.TrimPrefix(repo.DefaultBranch, "refs/heads/")
	if repo.ID != b.Repository || repo.ProjectID != wf.ProjectID || !ValidNewWorkBranchName(defaultBranch) ||
		strings.EqualFold(defaultBranch, b.TaskBranch) {
		return none, errDesignScope
	}
	common, err := f.commonRule(b)
	if err != nil {
		return none, err
	}
	s := WindowsCodexSelection{
		WorkflowID: wf.ID, WorkflowRevision: wf.Revision, ProjectID: wf.ProjectID, SandboxProfileID: wf.SandboxProfileID,
		RunnerID: machine.RunnerID, RunnerVersion: machine.RunnerVersion, OwnerUserID: machine.OwnerUserID,
		Identity: machine.Identity, AuthMode: machine.AuthMode, CLIVersion: machine.CLIVersion,
		RepositoryID: repo.ID, TaskBranch: b.TaskBranch, Service: b.Service, BaselineSHA: b.BaselineSHA,
		Model: "gpt-6.3-astra", Effort: "high", NodeID: flow.Requirements,
		GateResultPath: ".agentflow/gate-results/" + flow.Requirements + "/attempt-1.json",
	}
	if b.Focus != nil {
		s.RequirementID, s.RequirementRevision, s.PreviousRunID = b.RequirementID, b.Revision, b.Focus.PreviousRunID
	}
	// Use the published nodes, never a Run's incremented retry limits. Stable
	// role order also makes the summary independent of the designer layout.
	ordered := [...]string{flow.Requirements, flow.Design, flow.Development, flow.Review, flow.Test}
	// Bind the registered target without serializing its address or local path into the run.
	target := PublicRepository(repo)
	inputs := []any{wf.ID, wf.ProjectID, wf.Version, wf.Revision, wf.SandboxProfileID, wf.Nodes, wf.Edges,
		defaultBranch, target.Provider, target.GongfengProjectID, target.CloneURL, target.WebURL, target.LocalPath, common.ID, common.Priority, common.Content}
	for i, id := range ordered {
		idx := slices.IndexFunc(wf.Nodes, func(n WorkflowNode) bool { return n.ID == id })
		n := wf.Nodes[idx]
		a := f.Agents[n.AgentID]
		if n.ExecutionRunnerID != s.RunnerID || n.ExecutorID != "" && n.ExecutorID != "codex" ||
			n.Command != "" || n.Script != "" || n.RunOnWorkspaceRebuild || n.SOPWorkflowID != "" || n.TaskPrompt != "" ||
			n.Approvers != nil || n.RejectTo != "" || n.OnFailure != "fail" || n.MaxAttempts != 1 || n.MaxReworks != 0 ||
			len(n.CredentialEnv)+len(n.KnowledgeRefs)+len(n.CarryOver)+len(n.ClaimedFiles) != 0 ||
			a.WindowsMaterialPath != "" || a.Model != s.Model || a.Effort != s.Effort || strings.Contains(a.Prompt, "{{") ||
			a.Loop.Enabled || a.PlatformMCP || a.KnowledgeBase || !a.ValidWindowsOutputSchema() ||
			len(a.Hooks)+len(a.Skills)+len(a.MCPServers)+len(a.Verification)+len(a.Interventions) != 0 {
			return none, errWindowsRole
		}
		s.Roles[i] = WindowsRoleSummary{Key: WindowsRoleKey(a), NodeID: id, AgentID: a.ID, AgentVersion: a.Version}
		if id == flow.Requirements {
			s.AgentID, s.AgentVersion, s.AgentPromptHash = a.ID, a.Version, ContentHash(a.Prompt)
		}
		inputs = append(inputs, s.Roles[i], a.ExecutionRunnerID, a.ExecutorID, a.Model, a.Effort, a.Prompt, a.Rules, a.ArtifactOutputs, a.WindowsOutputSchema)
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return none, errWindowsRole
	}
	s.RoleSetSHA256 = windowsDigest(string(raw))
	return s, nil
}
