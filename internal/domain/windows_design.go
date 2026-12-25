package domain

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

var (
	errDesignGraph    = errors.New("Windows 角色流程缺少唯一的设计分支、评审汇合或必要测试")
	errDesignBrief    = errors.New("需求简报缺失或当前流程修订未发布")
	errDesignEvidence = errors.New("当前尝试没有可核对的角色、Gate、退出结果或产物证据")
	errDesignScope    = errors.New("设计与当前需求、验收条件、范围或依赖不符，请退回设计")
)

// These fields are authored on the requirements node of the published
// workflow. Model outputs can narrow the allowed changes, never grant them.
type windowsGoal struct {
	RequirementID string   `json:"requirementId"`
	Revision      int      `json:"revision"`
	Repository    string   `json:"repository"`
	BaselineSHA   string   `json:"baselineSha"`
	Service       string   `json:"service"`
	AcceptanceIDs []string `json:"acceptanceIds"`
	RuleVersion   string   `json:"ruleVersion"`
}

type windowsScope struct {
	AllowedFiles       []string `json:"allowedFiles"`
	Dependencies       []string `json:"dependencies"`
	RemoveDependencies []string `json:"removeDependencies"`
}

type WindowsDesignBrief struct {
	Focus         *WindowsFocus `json:"focus,omitempty"`
	RuleID        string        `json:"ruleId"`
	RuleSHA256    string        `json:"ruleSha256"`
	TaskBranch    string        `json:"taskBranch"`
	Configuration string        `json:"configuration,omitempty"`
	Goal          string        `json:"goal"`
	windowsGoal
	windowsScope
}

type WindowsDesignFlow struct {
	Requirements, Design, Development, Review, Test string
	Brief                                           WindowsDesignBrief
	implementEdge, reviewEdge                       string
}

// CheckWindowsDesignWorkflow is specific to the Windows role adapter. Other
// LOOPs retain the platform's normal multi-route and manual recovery semantics.
func CheckWindowsDesignWorkflow(wf WorkflowDefinition, agents map[string]AgentDefinition) (WindowsDesignFlow, error) {
	var flow WindowsDesignFlow
	if wf.ID == "" || wf.ProjectID == "" || wf.Shared || wf.Generic || wf.Status != "published" ||
		wf.Version < 1 || wf.Revision < 1 || wf.PublishedRevision != wf.Revision {
		return flow, errDesignBrief
	}
	roles := map[string]*string{"requirements": &flow.Requirements, "design": &flow.Design,
		"development": &flow.Development, "review": &flow.Review, "test": &flow.Test}
	if len(wf.Nodes) != len(roles) || ValidateWorkflowDAG(wf) != nil {
		return flow, errDesignGraph
	}
	var target, runner string
	for _, node := range wf.Nodes {
		agent, ok := agents[node.AgentID]
		key := WindowsRoleKey(agent)
		slot := roles[key]
		if !ok || !SafeWorkspaceRelPath(node.ID) || strings.Contains(node.ID, "/") || slot == nil || *slot != "" || node.Type != "agent" || node.AgentID != agent.ID || agent.ID == "" ||
			agent.Shared || agent.ProjectID != wf.ProjectID || agent.Version < 1 || agent.ExecutorID != "codex" ||
			node.ExecutionRunnerID == "" || agent.ExecutionRunnerID != node.ExecutionRunnerID ||
			(runner != "" && runner != node.ExecutionRunnerID) || node.ExecutionScope != "" && node.ExecutionScope != ExecutionScopeRun ||
			len(node.ArtifactOutputs) != 0 || node.DefaultTarget != "" && key != "design" ||
			node.NodePrompt != "" && key != "requirements" {
			return flow, errDesignGraph
		}
		*slot, runner = node.ID, node.ExecutionRunnerID
		switch key {
		case "requirements":
			brief, err := ParseWindowsDesignBrief(node.NodePrompt)
			if err != nil {
				return flow, err
			}
			flow.Brief = brief
		case "design":
			target = node.DefaultTarget
		case "review":
			if node.JoinRule != "none_failed_min_one_success" {
				return flow, errDesignGraph
			}
		}
	}
	// Only the approved project rule and the five reviewed templates participate.
	for _, n := range wf.Nodes {
		a := agents[n.AgentID]
		if !flow.Brief.approvedTemplate(a) || len(a.Rules) != 1 || a.Rules[0] != flow.Brief.RuleID || !strings.Contains(a.Prompt, flow.Brief.RuleVersion) {
			return flow, errWindowsRole
		}
	}
	// A single default to review keeps the graph editable in the designer.
	// The result check must validate reuse/configure before that edge is used.
	wanted := map[[2]string]bool{
		{flow.Requirements, flow.Design}: true, {flow.Design, flow.Development}: true,
		{flow.Design, flow.Review}: true, {flow.Development, flow.Review}: true, {flow.Review, flow.Test}: true,
	}
	if target != flow.Review || len(wf.Edges) != len(wanted) {
		return flow, errDesignGraph
	}
	for _, edge := range wf.Edges {
		pair := [2]string{edge.Source, edge.Target}
		if !wanted[pair] || (edge.When != "" && edge.When != "success") {
			return flow, errDesignGraph
		}
		delete(wanted, pair)
		c := edge.Condition
		if edge.Target == flow.Development {
			var decision string
			if c == nil || c.Type != "artifact" || c.Artifact != "design" || c.Pointer != "/decision" ||
				json.Unmarshal(c.Equals, &decision) != nil || decision != "implement" {
				return flow, errDesignGraph
			}
			flow.implementEdge = edge.ID
		} else if c != nil {
			return flow, errDesignGraph
		} else if edge.Source == flow.Design {
			flow.reviewEdge = edge.ID
		}
	}
	// Catalog saves normalize edge IDs. Legacy index decisions are insufficient
	// for a role-bound dispatch.
	if flow.implementEdge == "" || flow.reviewEdge == "" || flow.reviewEdge == flow.implementEdge {
		return flow, errDesignGraph
	}
	return flow, nil
}

// ParseWindowsDesignBrief validates the original published NodePrompt. Keep
// the exact input bytes when handing the brief to another role.
func ParseWindowsDesignBrief(raw string) (WindowsDesignBrief, error) {
	var b WindowsDesignBrief
	if !decodeWindowsDocument(raw, &b) || !b.valid() || b.Focus != nil && strings.Contains(raw, "{{") {
		return WindowsDesignBrief{}, errDesignBrief
	}
	return b, nil
}

func (b WindowsDesignBrief) valid() bool {
	_, shaErr := hex.DecodeString(b.BaselineSHA)
	_, ruleErr := hex.DecodeString(b.RuleVersion)
	_, digestErr := hex.DecodeString(b.RuleSHA256)
	if !b.Focus.valid() || len(b.RuleSHA256) != 64 || digestErr != nil || !nonblank(b.RuleID, b.RequirementID, b.Repository, b.Service, b.Goal) || b.Revision < 1 ||
		b.Configuration != "" && strings.TrimSpace(b.Configuration) == "" || !strings.HasPrefix(b.TaskBranch, "codex/") || !ValidNewWorkBranchName(b.TaskBranch) || b.Repository != strings.TrimSpace(b.Repository) ||
		len(b.BaselineSHA) != 40 || shaErr != nil || len(b.RuleVersion) != 40 || ruleErr != nil ||
		len(b.AcceptanceIDs) == 0 || !uniqueList(b.AcceptanceIDs) || !uniqueList(b.AllowedFiles) ||
		!uniqueList(b.Dependencies) || !uniqueList(b.RemoveDependencies) {
		return false
	}
	for _, file := range b.AllowedFiles {
		if !SafeWorkspaceRelPath(file) || ValidateRelativeFilePath(file) != nil || strings.ContainsAny(file, "*?") {
			return false
		}
	}
	for _, dep := range b.Dependencies {
		if slices.Contains(b.RemoveDependencies, dep) {
			return false
		}
	}
	return true
}

func nonblank(values ...string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return false
		}
	}
	return true
}

func uniqueList(values []string) bool {
	seen := make(map[string]bool, len(values))
	for _, s := range values {
		if s == "" || strings.TrimSpace(s) != s || seen[s] {
			return false
		}
		seen[s] = true
	}
	return values != nil
}
