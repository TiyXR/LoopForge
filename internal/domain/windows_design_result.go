package domain

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
)

// The decision carries the exact inputs to be mounted on the next invocation.
type WindowsDesignDecision struct {
	Decision                                 string
	RequirementArtifactID, RequirementSHA256 string
	DesignArtifactID, DesignSHA256           string
	windowsScope
}

type windowsStatement struct {
	windowsGoal
	Role        string `json:"role"`
	Summary     string `json:"summary"`
	RoleVersion int    `json:"roleVersion"`
}

type windowsRequirements struct {
	windowsStatement
	Goal          string   `json:"goal"`
	NonGoals      []string `json:"nonGoals"`
	Materials     []string `json:"materials"`
	Exclusions    []string `json:"exclusions"`
	Superseded    []string `json:"superseded"`
	RelatedTasks  []string `json:"relatedTasks"`
	OpenQuestions []string `json:"openQuestions"`
	Criteria      []struct {
		ID       string `json:"id"`
		Expected string `json:"expected"`
	} `json:"criteria"`
}

type windowsDesign struct {
	windowsStatement
	windowsScope
	Goal            string   `json:"goal"`
	Coverage        string   `json:"coverage"`
	Decision        string   `json:"decision"`
	Rationale       string   `json:"rationale"`
	Scope           string   `json:"scope"`
	RiskAndRollback string   `json:"riskAndRollback"`
	Alternatives    []string `json:"alternatives"`
	SearchQueries   []string `json:"searchQueries"`
	Removals        []string `json:"removals"`
	Preserve        []string `json:"preserve"`
	Verification    []string `json:"verification"`
	ExceptionIDs    []string `json:"exceptionIds"`
	Sources         []struct {
		URL           string `json:"url"`
		Version       string `json:"version"`
		License       string `json:"license"`
		Maintenance   string `json:"maintenance"`
		Compatibility string `json:"compatibility"`
		Cost          string `json:"cost"`
		Findings      string `json:"findings"`
	} `json:"sources"`
}

func within(values, allowed []string) bool {
	return uniqueList(values) && !slices.ContainsFunc(values, func(s string) bool { return !slices.Contains(allowed, s) })
}

func (s windowsStatement) matches(b WindowsDesignBrief, task RunnerTask) bool {
	return task.Invocation != nil && task.Invocation.WindowsRole != nil &&
		s.Role == task.Invocation.WindowsRole.Key && s.RoleVersion == task.Invocation.Agent.Version &&
		s.Summary == task.Result && s.RequirementID == b.RequirementID && s.Revision == b.Revision &&
		s.Repository == b.Repository && s.BaselineSHA == b.BaselineSHA && s.Service == b.Service &&
		s.RuleVersion == b.RuleVersion && len(s.AcceptanceIDs) == len(b.AcceptanceIDs) &&
		within(s.AcceptanceIDs, b.AcceptanceIDs)
}

func (f WindowsDesignFacts) requirements(flow WindowsDesignFlow) (Artifact, error) {
	a, err := f.artifact(flow.Requirements, "requirement")
	if err != nil {
		return Artifact{}, err
	}
	return a, f.checkRequirementResult(flow, a, "succeeded")
}

func (f WindowsDesignFacts) checkRequirementResult(flow WindowsDesignFlow, a Artifact, status string) error {
	if _, err := f.verifyResult(flow, f.Requirements, a, status); err != nil {
		return err
	}
	var req windowsRequirements
	if !decodeWindowsDocument(a.Content, &req) || !req.matches(flow.Brief, f.Requirements.Task) || req.Goal != flow.Brief.Goal ||
		!uniqueList(req.NonGoals) || !uniqueList(req.Materials) || !uniqueList(req.Exclusions) ||
		!uniqueList(req.Superseded) || !uniqueList(req.RelatedTasks) || req.OpenQuestions == nil ||
		len(req.OpenQuestions) != 0 || len(req.Criteria) != len(req.AcceptanceIDs) {
		return errDesignScope
	}
	var ids []string
	for _, criterion := range req.Criteria {
		if !nonblank(criterion.Expected) {
			return errDesignScope
		}
		ids = append(ids, criterion.ID)
	}
	if focus := flow.Brief.Focus; focus != nil && (!sameWindowsSet(req.NonGoals, focus.NonGoals) || !sameWindowsSet(req.Superseded, focus.Supersedes)) {
		return errDesignScope
	}
	if !within(ids, req.AcceptanceIDs) {
		return errDesignScope
	}
	return nil
}

// CheckDesignResult runs before the workflow router can use its default edge.
// The design node is still running and its new artifact is not yet archived.
func (f WindowsDesignFacts) CheckDesignResult(artifact Artifact) (WindowsDesignDecision, error) {
	flow, err := f.currentFlow()
	if err != nil {
		return WindowsDesignDecision{}, err
	}
	return f.checkResult(flow, artifact, "running")
}

func (f WindowsDesignFacts) checkResult(flow WindowsDesignFlow, a Artifact, status string) (WindowsDesignDecision, error) {
	var none WindowsDesignDecision
	req, err := f.requirements(flow)
	if err != nil {
		return none, err
	}
	searches, err := f.verifyResult(flow, f.Design, a, status)
	if err != nil {
		return none, err
	}
	task, b := f.Design.Task, flow.Brief
	var d windowsDesign
	if task.NodeID != flow.Design || task.ID == f.Requirements.Task.ID || a.ID == req.ID || !b.matchesWindowsInputs("design", task.Invocation.Inputs, req) ||
		!decodeWindowsDocument(a.Content, &d) || !d.matches(b, task) || d.Goal != b.Goal ||
		!nonblank(d.Coverage, d.Rationale, d.Scope, d.RiskAndRollback) || !uniqueList(d.Alternatives) || len(d.Alternatives) == 0 ||
		!uniqueList(d.Removals) || !uniqueList(d.Preserve) || len(d.Preserve) == 0 ||
		!uniqueList(d.Verification) || len(d.Verification) == 0 || !within(d.AllowedFiles, b.AllowedFiles) ||
		!within(d.Dependencies, b.Dependencies) || !within(d.RemoveDependencies, b.RemoveDependencies) {
		return none, errDesignScope
	}
	switch d.Decision {
	case "implement":
		if len(d.AllowedFiles) == 0 {
			return none, errDesignScope
		}
	case "configure", "reuse":
		if len(d.Dependencies)+len(d.RemoveDependencies)+len(d.AllowedFiles) != 0 || (d.Decision == "configure") != (b.Configuration != "") {
			return none, errDesignScope
		}
	default:
		return none, errDesignScope
	}
	if d.ExceptionIDs == nil || len(d.ExceptionIDs) != 0 {
		return none, errors.New("设计例外缺少逐项审核与管理员开发批准")
	}
	var urls []string
	for _, s := range d.Sources {
		if !nonblank(s.URL, s.Version, s.License, s.Maintenance, s.Compatibility, s.Cost, s.Findings) {
			return none, errDesignScope
		}
		urls = append(urls, s.URL)
	}
	if !VerifiedWindowsResearch(searches, d.SearchQueries, urls) {
		return none, errors.New("当前设计尝试缺少对应的检索和来源访问记录")
	}
	return WindowsDesignDecision{Decision: d.Decision, RequirementArtifactID: req.ID, RequirementSHA256: req.SHA256,
		DesignArtifactID: a.ID, DesignSHA256: a.SHA256, windowsScope: d.windowsScope}, nil
}

// CheckDesign revalidates the committed attempt and the exact selections the
// platform makes for an artifact condition with a default edge.
func (f WindowsDesignFacts) CheckDesign() (WindowsDesignDecision, error) {
	flow, err := f.currentFlow()
	if err != nil {
		return WindowsDesignDecision{}, err
	}
	a, err := f.artifact(flow.Design, "design")
	if err != nil {
		return WindowsDesignDecision{}, err
	}
	result, err := f.checkResult(flow, a, "succeeded")
	if err != nil {
		return WindowsDesignDecision{}, err
	}
	selected := map[string]bool{"id:" + flow.implementEdge: result.Decision == "implement"}
	if result.Decision != "implement" {
		selected["id:"+flow.reviewEdge] = true
	}
	route := f.Run.Nodes[flow.Design].RouteDecision
	if route == nil || route.EdgeKeyVersion != 1 || len(route.Values) != 0 || !maps.Equal(route.SelectedEdges, selected) {
		return WindowsDesignDecision{}, errDesignGraph
	}
	return result, nil
}

func (f WindowsDesignFacts) CheckDevelopment(task RunnerTask) (WindowsDesignDecision, error) {
	input, err := f.checkedInput(task)
	if err != nil {
		return WindowsDesignDecision{}, err
	}
	if input.decision.Decision != "implement" || task.Invocation.WindowsRole.Key != "development" {
		return WindowsDesignDecision{}, errDesignScope
	}
	return input.decision, nil
}

// encoding/json accepts repeated object names and case-insensitive aliases.
// In particular, "Decision" cannot be treated as /decision by the router.
func decodeWindowsDocument(raw string, dst any) bool {
	return decodeWindowsJSON(raw, dst, false)
}

// Only schemas and downstream reports have nullable fields. The report
// reader still requires its caller to validate each field's nullability.
func decodeWindowsReport(raw string, dst any) bool {
	return decodeWindowsJSON(raw, dst, true)
}

func decodeWindowsJSON(raw string, dst any, allowNull bool) bool {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return false
	}
	return uniqueWindowsFields(json.NewDecoder(strings.NewReader(raw)), allowNull)
}

func uniqueWindowsFields(dec *json.Decoder, allowNull bool) bool {
	tok, err := dec.Token()
	if err != nil || tok == nil && !allowNull {
		return false
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return true
	}
	names := map[string]bool{}
	for dec.More() {
		if tok == json.Delim('{') {
			token, err := dec.Token()
			key, ok := token.(string)
			folded := strings.ToLower(key)
			if err != nil || !ok || names[folded] || strings.EqualFold(key, "decision") && key != "decision" {
				return false
			}
			names[folded] = true
		}
		if !uniqueWindowsFields(dec, allowNull) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}
