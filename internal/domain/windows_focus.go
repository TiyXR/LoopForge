package domain

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Focus is optional only for legacy workflows. Keep it in the published
// brief so it is already covered by the workflow revision and role binding.
type WindowsFocus struct {
	Version       int               `json:"version"`
	NonGoals      []string          `json:"nonGoals"`
	StopWhen      []string          `json:"stopWhen"`
	Supersedes    []string          `json:"supersedes"`
	References    []string          `json:"references"`
	PreviousRunID string            `json:"previousRunId,omitempty"`
	Read          *WindowsFocusRead `json:"read,omitempty"`
}

type WindowsFocusRead struct {
	Role      string `json:"role"`
	Path      string `json:"path"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	SHA256    string `json:"sha256"`
}

var focusRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*(/[A-Za-z0-9][A-Za-z0-9_.-]*)*$`)

func (f *WindowsFocus) valid() bool {
	if f == nil {
		return true
	}
	if f.Version != 1 || len(f.NonGoals) == 0 || len(f.StopWhen) == 0 ||
		!uniqueList(f.NonGoals) || !uniqueList(f.StopWhen) || !uniqueList(f.Supersedes) || !uniqueList(f.References) ||
		f.PreviousRunID != "" && (!focusRef.MatchString(f.PreviousRunID) || strings.Contains(f.PreviousRunID, "/")) {
		return false
	}
	for _, refs := range [][]string{f.Supersedes, f.References} {
		for _, ref := range refs {
			if !focusRef.MatchString(ref) {
				return false
			}
		}
	}
	if r := f.Read; r != nil {
		_, ok := windowsRoleArtifacts[r.Role]
		_, err := hex.DecodeString(r.SHA256)
		return ok && r.StartLine >= 1 && r.EndLine >= r.StartLine && len(r.SHA256) == 64 && err == nil && strings.ToLower(r.SHA256) == r.SHA256 &&
			SafeWorkspaceRelPath(r.Path) && ValidateRelativeFilePath(r.Path) == nil && strings.TrimSpace(r.Path) == r.Path && !strings.ContainsAny(r.Path, "*?") && strings.IndexFunc(r.Path, unicode.IsControl) < 0
	}
	return true
}

// Keep these release pins independent of an editable catalog. A matching
// header or a matching pair of edited prompts and digests isn't approval.
const focusRules = "b241670721d1fba6b93ef5eabba56883e27e344f"
const focusRuleDigest = "d04595164c1d1b1264f3ade40d687b959b6477dfc1b6fb3bf4c43c919b4c307d"

var focusTemplates = map[string]struct{ legacy, current, schema string }{
	"requirements": {"2793bb4ab7f719285d68bca3ea375f6faa44d690132527eb22ab43f829d03a34", "6dfa718f6febdbdbd07d7abd674463e85fbca59e138b68f456f7e3eff5486ab7", "8dfe7005fa9a58af723a3fe2c0365fa46db4c18f24f1e9b7700a9cfa9ede4cd8"},
	"design":       {"d1a33c0a517bc3b5fbfd9fbc1d7682a2b07d68ac3c4736c2a3ad948e08d10bfa", "462147d09ef799518cf18dcce171410e95cdca0cd307cb6d92e11abdb7e706cf", "37e4fe07611421f879564cc602ccf023e058b1dc990772c6d97965793441c245"},
	"development":  {"8762a73f7dc0fb0bca923abe2d4239887dc1e9d9641634ae5c490da1eeec7b03", "ceeec7fbc1b7e9d9e852efdebba4d160e6740b05ff30580b78a3a24240343764", "37ac562867f709c576f8472e94ef4c9659be25e5d7aafc9db3da1a7168746831"},
	"review":       {"06918b038527e24d4871bf7627bd4bb8e3f9071193a5c6a9444adc58028dcba6", "c2a4326b26aa9453e98025ab58eaa8c76e095baa3afcb44ce67ddce92e0137fe", "4893ee3fc60f7413c9b122612ee73ba08cfcd001da944b7a223b31a348f6debb"},
	"test":         {"f145c211601a5d79a32aefd92192d73768113db4aeeab218198d3b1226e42269", "540a4321240fbb8d163b647c16cb7df77f981c6a861e839ac45554f18e5067ce", "87e4214d37fc7131e14c9bc3faea54308a873ac2b7e795e259264419843a6011"},
}

func (b WindowsDesignBrief) approvedTemplate(a AgentDefinition) bool {
	pin, ok := focusTemplates[WindowsRoleKey(a)]
	if !ok {
		return false
	}
	prompt := windowsDigest(a.Prompt)
	if b.Focus == nil {
		if b.RuleVersion != focusRules && b.RuleSHA256 != focusRuleDigest {
			return prompt != pin.current && prompt != pin.legacy
		}
		return b.RuleVersion == focusRules && b.RuleSHA256 == focusRuleDigest && a.Version == 1 && prompt == pin.legacy && windowsDigest(a.WindowsOutputSchema) == pin.schema
	}
	return b.RuleVersion == focusRules && b.RuleSHA256 == focusRuleDigest && a.Version == 2 && prompt == pin.current && windowsDigest(a.WindowsOutputSchema) == pin.schema
}

// Instructions returns the exact developer instructions for the CLI and
// for independent verification of the worker's delivery receipt.
func (r WindowsCodexRole) Instructions(t RunnerTask) string {
	inv := t.Invocation
	rules := slices.Clone(inv.Assets.Rules)
	slices.SortStableFunc(rules, func(a, b RuleDefinition) int { return cmp.Compare(b.Priority, a.Priority) })
	lines := []string{fmt.Sprintf("role=%s\nroleVersion=%d\nruleVersion=%s", r.Key, inv.Agent.Version, r.RuleVersion)}
	for _, rule := range rules {
		lines = append(lines, rule.Content)
	}
	return strings.Join(append(lines, inv.Agent.Prompt), "\n\n")
}

// WindowsInput selects only current, role-specific fields before the HTTP
// transfer. The source digest remains part of the projected document so
// that even a change in an omitted field invalidates the handoff.
func (b WindowsDesignBrief) WindowsInput(key string, a Artifact) (Artifact, error) {
	if b.Focus == nil {
		return a, nil
	}
	if windowsDigest(a.Content) != a.SHA256 || a.ID == "" {
		return Artifact{}, errDesignEvidence
	}
	view := map[string]any{"sourceSHA256": a.SHA256, "requirementId": b.RequirementID, "revision": b.Revision}
	switch a.Name {
	case "requirement":
		var req windowsRequirements
		if key == "requirements" || !decodeWindowsDocument(a.Content, &req) || req.Goal != b.Goal || req.Revision != b.Revision || req.RequirementID != b.RequirementID {
			return Artifact{}, errDesignEvidence
		}
		view["acceptanceIds"] = b.AcceptanceIDs
	case "design":
		var d windowsDesign
		if !decodeWindowsDocument(a.Content, &d) || d.Goal != b.Goal || d.Revision != b.Revision || d.RequirementID != b.RequirementID {
			return Artifact{}, errDesignEvidence
		}
		view["decision"] = d.Decision
		if key == "development" {
			// The host's existing CheckWindowsChange reads a strict windowsDesign.
			// Keep its wire type without unrelated research or review predictions.
			view["summary"] = a.SHA256
			delete(view, "sourceSHA256")
			view["rationale"] = d.Rationale
		} else if key != "review" && key != "test" {
			return Artifact{}, errDesignEvidence
		}
		view["allowedFiles"], view["dependencies"], view["removeDependencies"] = d.AllowedFiles, d.Dependencies, d.RemoveDependencies
	case "change":
		var c windowsChange
		if key != "review" || !decodeWindowsReport(a.Content, &c) || c.Revision != b.Revision || c.RequirementID != b.RequirementID {
			return Artifact{}, errDesignEvidence
		}
		view["files"] = c.Files
	default:
		return Artifact{}, errDesignEvidence
	}
	raw, err := json.Marshal(view)
	if err != nil || len(raw) > MaxInlineRunnerArtifactBytes {
		return Artifact{}, errDesignEvidence
	}
	a.Content = string(raw)
	a.Size = int64(len(raw))
	a.SHA256 = windowsDigest(a.Content)
	return a, nil
}
