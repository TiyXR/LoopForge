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
	Role, Summary string
	RoleVersion   int
}

type windowsRequirements struct {
	windowsStatement
	NonGoals, Materials, Exclusions, Superseded, RelatedTasks, OpenQuestions []string
	Criteria                                                                 []struct{ ID, Expected string }
}

type windowsDesign struct {
	windowsStatement
	windowsScope
	Coverage, Decision, Rationale, Scope, RiskAndRollback                       string
	Alternatives, SearchQueries, Removals, Preserve, Verification, ExceptionIDs []string
	Sources                                                                     []struct{ URL, Version, License, Maintenance, Compatibility, Cost, Findings string }
}

func within(values, allowed []string) bool {
	return uniqueList(values) && !slices.ContainsFunc(values, func(s string) bool { return !slices.Contains(allowed, s) })
}

func (s windowsStatement) matches(b WindowsDesignBrief, task RunnerTask) bool {
	return s.Role == task.Invocation.WindowsRole.Key && s.RoleVersion == task.Invocation.Agent.Version &&
		s.Summary == task.Result && s.RequirementID == b.RequirementID && s.Revision == b.Revision &&
		s.Repository == b.Repository && s.BaselineSHA == b.BaselineSHA && s.Service == b.Service &&
		s.Goal == b.Goal && s.RuleVersion == b.RuleVersion && len(s.AcceptanceIDs) == len(b.AcceptanceIDs) &&
		within(s.AcceptanceIDs, b.AcceptanceIDs)
}

func (f WindowsDesignFacts) requirements(flow WindowsDesignFlow) (Artifact, error) {
	a, err := f.artifact(flow.Requirements, "requirement")
	if err != nil {
		return Artifact{}, err
	}
	if _, err := f.verifyResult(flow, f.Requirements, a, "succeeded"); err != nil {
		return Artifact{}, err
	}
	var req windowsRequirements
	if !decodeWindowsDocument(a.Content, &req) || !req.matches(flow.Brief, f.Requirements.Task) ||
		!uniqueList(req.NonGoals) || !uniqueList(req.Materials) || !uniqueList(req.Exclusions) ||
		!uniqueList(req.Superseded) || !uniqueList(req.RelatedTasks) || req.OpenQuestions == nil ||
		len(req.OpenQuestions) != 0 || len(req.Criteria) != len(req.AcceptanceIDs) {
		return Artifact{}, errDesignScope
	}
	var ids []string
	for _, criterion := range req.Criteria {
		if !nonblank(criterion.Expected) {
			return Artifact{}, errDesignScope
		}
		ids = append(ids, criterion.ID)
	}
	if !within(ids, req.AcceptanceIDs) {
		return Artifact{}, errDesignScope
	}
	return a, nil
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
	if task.NodeID != flow.Design || task.ID == f.Requirements.Task.ID || a.ID == req.ID || !matchesWindowsInputs(task.Invocation.Inputs, req) ||
		!decodeWindowsDocument(a.Content, &d) || !d.matches(b, task) ||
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
		if len(d.Dependencies)+len(d.RemoveDependencies) != 0 || d.Decision == "reuse" && len(d.AllowedFiles) != 0 {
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
	if err := f.CheckRole(task); err != nil {
		return WindowsDesignDecision{}, err
	}
	d, err := f.CheckDesign()
	if err != nil {
		return WindowsDesignDecision{}, err
	}
	if d.Decision != "implement" || task.Invocation.WindowsRole.Key != "development" ||
		!matchesWindowsInputs(task.Invocation.Inputs,
			Artifact{ID: d.RequirementArtifactID, SHA256: d.RequirementSHA256, Path: "requirement.json"},
			Artifact{ID: d.DesignArtifactID, SHA256: d.DesignSHA256, Path: "design.json"}) {
		return WindowsDesignDecision{}, errDesignScope
	}
	return d, nil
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
