package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
)

// WindowsCodexRole pins the resolved inputs for one invocation. The caller
// supplies the reviewed project rules and schema, never a CLI config or path.
// This is separate from the comparable machine selection and the v1 capability.
type WindowsCodexRole struct {
	Key         string `json:"key"`
	RuleVersion string `json:"ruleVersion"`
	Schema      string `json:"schema"`
	SHA256      string `json:"sha256"`
}

var errWindowsRole = errors.New("Windows Codex 角色、规则、输入或产物契约未冻结或已变化")

var windowsRoleArtifacts = map[string]struct {
	name   string
	output reflect.Type
}{
	"requirements": {"requirement", reflect.TypeFor[windowsRequirements]()},
	"design":       {"design", reflect.TypeFor[windowsDesign]()},
	"development":  {"change", reflect.TypeFor[windowsChange]()},
	"review":       {"review", reflect.TypeFor[windowsReview]()},
	"test":         {"test-report", reflect.TypeFor[windowsTestReport]()},
}

// WindowsRoleKey resolves the contract independently of deployment-specific
// role IDs, display names and workflow node IDs.
func WindowsRoleKey(agent AgentDefinition) string {
	if len(agent.ArtifactOutputs) == 1 {
		for key, a := range windowsRoleArtifacts {
			if agent.ArtifactOutputs[0] == (ArtifactContract{Name: a.name, Path: a.name + ".json", Required: true, MediaType: "application/json"}) {
				return key
			}
		}
	}
	return ""
}

// FreezeWindowsCodexRole consumes the engine's resolved bundle, including
// workflow-wide rules. It does not authorize dispatch or a workspace.
func FreezeWindowsCodexRole(t RunnerTask, key, ruleVersion, schema string) (WindowsCodexRole, error) {
	var none WindowsCodexRole
	inv := t.Invocation
	if key == "" || inv == nil || inv.WindowsCodex == nil || inv.InvocationID == "" ||
		t.ID == "" || t.RunID == "" || t.NodeID == "" || t.RunID != inv.RunID || t.NodeID != inv.NodeID ||
		strings.TrimSpace(t.Prompt) == "" || inv.ResumeSessionID != "" || t.Action != "" || t.Command != "" || len(t.Args) != 0 ||
		!SafeWorkspaceRelPath(inv.GateResultPath) || !strings.HasPrefix(inv.GateResultPath, ".agentflow/gate-results/") ||
		!json.Valid([]byte(schema)) {
		return none, errWindowsRole
	}
	s, a, ex := inv.WindowsCodex, inv.Agent, inv.Executor
	if s.RoleSetSHA256 != "" && a.WindowsOutputSchema != schema {
		return none, errWindowsRole
	}
	if s.MaterialPath != "" || s.MaterialSHA256 != "" || s.NodeID != t.NodeID || s.GateResultPath != inv.GateResultPath ||
		s.CLIVersion != WindowsCodexVersion || s.AuthMode != RuntimeAuthLocal || t.RunnerID != s.RunnerID ||
		s.ProjectID == "" || s.ProjectID != a.ProjectID || a.Shared || s.RunnerID == "" || a.ExecutionRunnerID != s.RunnerID ||
		a.ID == "" || a.ID != s.AgentID || a.Version < 1 || a.Version != s.AgentVersion || ContentHash(a.Prompt) != s.AgentPromptHash ||
		ex.ID != "codex" || ex.Kind != "codex" || ex.Protocol != "jsonl" || ex.Binary != "" || len(ex.Args) != 0 ||
		a.ExecutorID != ex.ID || !s.validModel() || a.Model != s.Model || a.Effort != s.Effort || ex.Model != s.Model || ex.Effort != s.Effort ||
		a.Loop.Enabled || a.PlatformMCP || a.KnowledgeBase || len(a.Hooks)+len(a.Skills)+len(a.MCPServers)+len(a.Verification)+len(a.Interventions) != 0 ||
		WindowsRoleKey(a) != key {
		return none, errWindowsRole
	}
	if _, err := hex.DecodeString(ruleVersion); err != nil || len(ruleVersion) != 40 || !strings.Contains(a.Prompt, ruleVersion) {
		return none, errWindowsRole
	}
	bound := make(map[string]bool)
	for _, id := range a.Rules {
		if id == "" || bound[id] {
			return none, errWindowsRole
		}
		bound[id] = true
	}
	var versioned bool
	type ruleInput struct {
		ID       string
		Priority int
		Content  string
	}
	var rules []ruleInput
	seen := make(map[string]bool)
	for _, rule := range inv.Assets.Rules {
		if rule.ID == "" || seen[rule.ID] || strings.TrimSpace(rule.Content) == "" ||
			rule.ProjectID != s.ProjectID && !rule.Shared ||
			!bound[rule.ID] && (!rule.Global || s.WorkflowID == "" || !slices.Contains(rule.WorkflowIDs, s.WorkflowID)) {
			return none, errWindowsRole
		}
		seen[rule.ID] = true
		header, _, _ := strings.Cut(rule.Content, "\n")
		if bound[rule.ID] && !rule.Shared && slices.Contains(strings.Fields(header), ruleVersion) {
			versioned = true
		}
		delete(bound, rule.ID)
		rules = append(rules, ruleInput{rule.ID, rule.Priority, rule.Content})
	}
	if !versioned || len(bound) != 0 {
		return none, errWindowsRole
	}
	role := WindowsCodexRole{Key: key, RuleVersion: ruleVersion, Schema: schema}
	// Bind only execution inputs. Editable display names and raw timestamps
	// do not enter the instructions or their fingerprint.
	inputs := inv.Inputs
	if len(inputs) == 0 {
		inputs = nil // Empty inputs are omitted on the wire.
	}
	raw, err := json.Marshal([]any{role, t.ID, t.RunID, inv.InvocationID, inv.NodeAttempt, inv.WindowsCandidateSHA, inv.WindowsFeedback, inputs, s, a.Prompt, a.Rules, rules, a.ArtifactOutputs, t.Prompt})
	if err != nil {
		return none, errWindowsRole
	}
	role.SHA256 = windowsDigest(string(raw))
	return role, nil
}

func (r WindowsCodexRole) Check(t RunnerTask) error {
	got, err := FreezeWindowsCodexRole(t, r.Key, r.RuleVersion, r.Schema)
	if err != nil || got != r {
		return errWindowsRole
	}
	return nil
}

// WindowsCodexSearch records completed CLI tool observations. Queries, page
// content and unselected URLs are never forwarded as text.
type WindowsCodexSearch struct {
	Action       string    `json:"action"`
	At           time.Time `json:"at"`
	CallSHA256   string    `json:"callSHA256"`
	QuerySHA256  []string  `json:"querySHA256,omitempty"`
	SourceSHA256 []string  `json:"sourceSHA256,omitempty"`
}

// Match reported public queries and citations to completed calls from one
// attempt. Search listings alone do not demonstrate access to a page.
func VerifiedWindowsResearch(events []WindowsCodexSearch, queries, sources []string) bool {
	if len(queries) == 0 || len(sources) == 0 {
		return false
	}
	searched, visited, calls := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range events {
		if _, err := hex.DecodeString(e.CallSHA256); err != nil || len(e.CallSHA256) != 64 || calls[e.CallSHA256] || e.At.IsZero() {
			return false
		}
		calls[e.CallSHA256] = true
		switch e.Action {
		case "search":
			for _, q := range e.QuerySHA256 {
				searched[q] = true
			}
		case "open_page", "find_in_page":
			for _, page := range e.SourceSHA256 {
				visited[page] = true
			}
		}
	}
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" || !searched[windowsDigest(q)] {
			return false
		}
	}
	for _, raw := range sources {
		digest := WindowsCodexSourceSHA256(raw)
		if digest == "" || !visited[digest] {
			return false
		}
	}
	return true
}

// The page returned by the tool can be cited with an additional fragment.
func WindowsCodexSourceSHA256(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	u.Fragment, u.RawFragment = "", ""
	u.Host = strings.ToLower(u.Host)
	return windowsDigest(u.String())
}

func windowsDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
