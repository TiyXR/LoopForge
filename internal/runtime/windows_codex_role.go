package runtime

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"agentflow/internal/domain"
)

// windowsRoleTurn belongs to a single CLI process. Neither queried pages
// nor the JSON answer can be inherited by a later attempt.
type windowsRoleTurn struct {
	domain.WindowsCodexRole
	version                      int
	path, instructions, answer   string
	required                     []string
	tools                        map[string]string
	calls                        map[string]bool
	searches                     []domain.WindowsCodexSearch
	used                         bool
	profile                      windowsMXC
	writable                     []string
	prompt, localContext         string
	test                         *domain.WindowsTestExecution
	read                         *domain.WindowsFocusRead
	readCommand                  string
	readVerified, commandStarted bool
}

// The v1 Prepare path never infers a role from a prompt or filename.
func (s *WindowsCodex) PrepareRole(r *ExecutorRunner, task domain.RunnerTask, binding domain.WindowsCodexRole) (CommandSpec, error) {
	if err := binding.Check(task); err != nil {
		return CommandSpec{}, err
	}
	inv := task.Invocation
	if s.role != nil || s.selection.ValidMaterial() || !filepath.IsLocal(inv.GateResultPath) || !filepath.IsAbs(s.home.Path()) {
		return CommandSpec{}, errors.ErrUnsupported
	}
	if _, err := os.Lstat(filepath.Join(s.workspace, filepath.FromSlash(inv.GateResultPath))); !os.IsNotExist(err) {
		return CommandSpec{}, errWindowsGate
	}
	var schema struct {
		Type                 string
		Properties           map[string]json.RawMessage
		Required             []string
		AdditionalProperties *bool
	}
	var key struct{ Enum []string }
	if json.Unmarshal([]byte(binding.Schema), &schema) != nil || schema.Type != "object" ||
		schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Required) != len(schema.Properties) ||
		schema.Properties["roleVersion"] == nil || schema.Properties["ruleVersion"] == nil || schema.Properties["summary"] == nil ||
		binding.Key == "design" && (schema.Properties["decision"] == nil || schema.Properties["sources"] == nil) ||
		json.Unmarshal(schema.Properties["role"], &key) != nil || !slices.Equal(key.Enum, []string{binding.Key}) {
		return CommandSpec{}, errWindowsMaterial
	}
	for _, field := range schema.Required {
		if _, ok := schema.Properties[field]; !ok {
			return CommandSpec{}, errWindowsMaterial
		}
		delete(schema.Properties, field)
	}
	role := &windowsRoleTurn{WindowsCodexRole: binding, version: inv.Agent.Version, path: inv.Agent.ArtifactOutputs[0].Path,
		instructions: binding.Instructions(task), prompt: task.Prompt, required: schema.Required, tools: make(map[string]string)}
	if inv.WindowsRole != nil {
		if *inv.WindowsRole != binding || s.checkout == nil || s.checkout.role != binding {
			return CommandSpec{}, errWindowsCheckout
		}
		if err := s.bindRole(task, role); err != nil {
			return CommandSpec{}, err
		}
	}
	return s.prepare(r, task, role)
}

// RoleOutputs is populated only after the real Gate file, model, CLI exit
// and login cleanup have all been verified. A non-pass Gate is preserved.
func (s *WindowsCodex) RoleOutputs() *domain.RunnerTaskOutputs { return s.outputs }

// A later model failure must not erase the bound host command. Never
// expose a Gate, file, model answer or candidate on this diagnostic path.
func (s *WindowsCodex) FailedTestEvidence() *domain.RunnerTaskOutputs {
	if s.selection.RequirementID == "" || s.role == nil || s.role.Key != "test" || s.role.test == nil || s.role.test.TaskID != s.id {
		return nil
	}
	return &domain.RunnerTaskOutputs{WindowsTest: s.role.test}
}

const windowsRoleSchema = "output-schema.json"

// Check exact top-level keys, including duplicates. The CLI enforces the
// supplied schema. Business validation stays with the workflow.
func (r *windowsRoleTurn) acceptAnswer(raw, decision, reason string) error {
	var result struct {
		Role, Summary, RuleVersion string
		RoleVersion                int
		Decision                   *string
		SearchQueries              []string
		Sources                    []struct{ URL string }
	}
	if len(raw) > domain.MaxInlineRunnerArtifactBytes || json.Unmarshal([]byte(raw), &result) != nil ||
		result.Role != r.Key || result.RoleVersion != r.version || result.RuleVersion != r.RuleVersion ||
		result.Summary != reason || strings.TrimSpace(reason) != reason || reason == "" || len(reason) > 4000 || strings.ContainsAny(reason, "\r\n\x00") {
		return errWindowsGate
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return windowsInvalidFrame
	}
	remaining := make(map[string]bool, len(r.required))
	for _, key := range r.required {
		remaining[key] = true
	}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || !remaining[key] || dec.Decode(&value) != nil {
			return windowsInvalidFrame
		}
		delete(remaining, key)
	}
	if len(remaining) != 0 {
		return windowsInvalidFrame
	}
	if r.Key == "design" {
		if decision != "pass" && result.Decision != nil {
			return errWindowsGate
		}
		if decision == "pass" {
			if result.Decision == nil || !slices.Contains([]string{"reuse", "configure", "implement"}, *result.Decision) {
				return errWindowsGate
			}
			var urls []string
			for _, source := range result.Sources {
				urls = append(urls, source.URL)
			}
			if !domain.VerifiedWindowsResearch(r.searches, result.SearchQueries, urls) {
				return windowsMissingResearch
			}
		}
	}
	r.answer = raw
	return nil
}

func (t *windowsTurn) roleOutputs(workspace, path string) (*domain.RunnerTaskOutputs, error) {
	raw, err := readWorkspaceFile(workspace, filepath.Join(workspace, filepath.FromSlash(path)))
	var gate domain.GateResult
	if err != nil || t.role == nil || t.role.answer == "" || !t.gateDone || !t.answered ||
		json.Unmarshal(raw, &gate) != nil || gate.Decision != t.decision || gate.Reason != t.gate || !windowsPlainGate(gate) {
		return nil, errWindowsGate
	}
	encoded, err := json.Marshal(gate)
	if err != nil {
		return nil, errWindowsGate
	}
	return &domain.RunnerTaskOutputs{
		Files:            map[string]string{path: string(encoded), t.role.path: t.role.answer},
		FreshOutputFiles: []string{t.role.path}, WindowsTest: t.role.test,
	}, nil
}

func windowsPlainGate(g domain.GateResult) bool {
	return g.ActionRequired == "" && g.Summary == "" && len(g.Findings)+len(g.Route) == 0
}

func (t *windowsTurn) completed() {
	event := domain.TelemetryEvent{Category: "lifecycle", Name: "agent.completed", Phase: "finish"}
	if r := t.role; r != nil {
		event.Attributes = map[string]any{
			"role": r.Key, "roleSHA256": r.SHA256,
			"schemaSHA256": WorkspaceContentSHA(r.Schema), "artifactSHA256": WorkspaceContentSHA(r.answer),
			"gateDecision": t.decision, "webSearch": r.searches,
		}
		t.attachReceipt(event.Attributes)
	}
	t.emit(event)
}

func (t *windowsTurn) attachReceipt(attrs map[string]any) {
	if t.role != nil && t.input != nil && t.input.sent {
		attrs["role"], attrs["roleSHA256"] = t.role.Key, t.role.SHA256
		maps.Copy(attrs, t.input.receipt)
	}
}
