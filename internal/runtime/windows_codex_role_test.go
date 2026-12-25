package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gatemcp"
)

const roleRuleSource = "aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee"

func windowsRoleFixture(t *testing.T, key, name, brief string) (domain.RunnerTask, domain.WindowsCodexRole) {
	t.Helper()
	gate := ".agentflow/gate-results/" + key + "/attempt-1.json"
	agent := domain.AgentDefinition{ID: "agent-41", Name: "private display name", ProjectID: "project", Version: 7,
		ExecutorID: "codex", ExecutionRunnerID: "runner", Model: "synthetic", Effort: "high", Rules: []string{"rule-18"},
		Prompt: "role instructions " + roleRuleSource, ArtifactOutputs: []domain.ArtifactContract{{Name: name, Path: name + ".json", Required: true, MediaType: "application/json"}}}
	selection := &domain.WindowsCodexSelection{WorkflowID: "workflow", NodeID: key, GateResultPath: gate, ProjectID: agent.ProjectID,
		RunnerID: agent.ExecutionRunnerID, AgentID: agent.ID, AgentVersion: agent.Version, AgentPromptHash: domain.ContentHash(agent.Prompt),
		AuthMode: domain.RuntimeAuthLocal, CLIVersion: windowsCodexVersion, Model: agent.Model, Effort: agent.Effort}
	task := domain.RunnerTask{ID: "task-" + key, RunnerID: selection.RunnerID, NodeID: key, RunID: "run", Prompt: brief,
		Invocation: &domain.RunnerInvocation{InvocationID: "invoke-" + key, RunID: "run", NodeID: key, GateResultPath: gate, Agent: agent, WindowsCodex: selection,
			Executor: domain.ExecutorDefinition{ID: "codex", Kind: "codex", Protocol: "jsonl", Model: agent.Model, Effort: agent.Effort},
			Assets: domain.AgentAssetBundle{Rules: []domain.RuleDefinition{
				{ID: "rule-18", Name: "private rule name", ProjectID: "project", Priority: 10, Content: "common " + roleRuleSource + "\nsubmit_gate_result"},
				{ID: "rule-22", Global: true, WorkflowIDs: []string{"workflow"}, ProjectID: "project", Priority: 50, Content: "workflow first"},
			}},
		}}
	fields := `"role":{"type":"string","enum":["` + key + `"]},"summary":{"type":"string"},"roleVersion":{"type":"integer"},"ruleVersion":{"type":"string"}`
	required := `"role","summary","roleVersion","ruleVersion"`
	if key == "design" {
		fields += `,"decision":{"type":["string","null"]},"sources":{"type":"array","items":{"type":"object"}},"searchQueries":{"type":"array","items":{"type":"string"}}`
		required += `,"decision","sources","searchQueries"`
	}
	schema := `{"type":"object","properties":{` + fields + `},"required":[` + required + `],"additionalProperties":false}`
	binding, err := domain.FreezeWindowsCodexRole(task, key, roleRuleSource, schema)
	if err != nil {
		t.Fatal(err)
	}
	return task, binding
}

func roleSandbox(t *testing.T, task domain.RunnerTask) *WindowsCodex {
	t.Helper()
	return &WindowsCodex{id: task.ID, binary: "codex.exe", lock: &os.File{}, workspace: t.TempDir(), home: HostAgentCLIHome(t.TempDir())}
}

func TestWindowsCodexRoleBinding(t *testing.T) {
	for name, change := range map[string]func(*domain.RunnerTask){
		"task":         func(task *domain.RunnerTask) { task.ID += "2" },
		"machine":      func(task *domain.RunnerTask) { task.RunnerID = "other" },
		"no-machine":   func(task *domain.RunnerTask) { task.RunnerID = "" },
		"brief":        func(task *domain.RunnerTask) { task.Prompt += " extra" },
		"prompt":       func(task *domain.RunnerTask) { task.Invocation.Agent.Prompt += " extra" },
		"version":      func(task *domain.RunnerTask) { task.Invocation.Agent.Version++ },
		"old-rule":     func(task *domain.RunnerTask) { task.Invocation.Assets.Rules[0].Content = "old version" },
		"missing-rule": func(task *domain.RunnerTask) { task.Invocation.Assets.Rules = task.Invocation.Assets.Rules[1:] },
		"changed-rule": func(task *domain.RunnerTask) { task.Invocation.Assets.Rules[0].Content += " extra" },
		"priority":     func(task *domain.RunnerTask) { task.Invocation.Assets.Rules[1].Priority++ },
		"unbound":      func(task *domain.RunnerTask) { task.Invocation.Assets.Rules[1].Global = false },
		"wrong-target": func(task *domain.RunnerTask) { task.Invocation.Assets.Rules[1].WorkflowIDs = []string{"another"} },
		"duplicate":    func(task *domain.RunnerTask) { task.Invocation.Assets.Rules[1] = task.Invocation.Assets.Rules[0] },
		"output":       func(task *domain.RunnerTask) { task.Invocation.Agent.ArtifactOutputs[0].Path = "unapproved.json" },
		"resume":       func(task *domain.RunnerTask) { task.Invocation.ResumeSessionID = "old" },
		"v1-material": func(task *domain.RunnerTask) {
			task.Invocation.WindowsCodex.MaterialPath = domain.WindowsCodexMaterialPath
		},
	} {
		t.Run(name, func(t *testing.T) {
			task, binding := windowsRoleFixture(t, "requirements", "requirement", "brief")
			change(&task)
			if binding.Check(task) == nil {
				t.Fatal("unbound input accepted")
			}
		})
	}
	task, binding := windowsRoleFixture(t, "requirements", "requirement", "brief")
	s := roleSandbox(t, task)
	if _, err := s.Prepare(NewExecutorRunner(), task); err == nil {
		t.Fatal("v1 selected a role implicitly")
	}
	binding.Schema += " "
	if _, err := s.PrepareRole(NewExecutorRunner(), task, binding); err == nil {
		t.Fatal("replaced schema accepted")
	}
	if files, _ := os.ReadDir(s.workspace); len(files) != 0 {
		t.Fatal("failed binding modified workspace")
	}
}

const roleSearchEvents = `{"type":"item.started","item":{"type":"tool_call","tool":"exec","id":"box"}}
{"type":"item.started","item":{"type":"web_search","id":"search","call_id":"c1","query":"","action":{"type":"other"}}}
{"type":"item.completed","item":{"type":"web_search","id":"search","call_id":"c1","query":"private query","action":{"type":"search"}}}
{"type":"item.completed","item":{"type":"tool_call","tool":"exec","id":"box"}}
{"type":"item.started","item":{"type":"web_search","id":"other","call_id":"c2","action":{"type":"other"}}}
{"type":"item.completed","item":{"type":"web_search","id":"other","call_id":"c2","action":{"type":"other"}}}
{"type":"item.started","item":{"type":"web_search","id":"open","call_id":"c3","action":{"type":"other"}}}
{"type":"item.completed","item":{"type":"web_search","id":"open","call_id":"c3","action":{"type":"open_page","url":"https://example.org/doc"},"results":[{"url":"https://example.org/doc","content":"private page"}]}}
`

const roleGateEvents = `{"type":"item.started","item":{"type":"mcp_tool_call","id":"gate","tool":"submit_gate_result","server":"agentflow-gate","status":"in_progress","arguments":{"decision":"pass","reason":"简报"}}}
{"type":"item.completed","item":{"type":"mcp_tool_call","id":"gate","tool":"submit_gate_result","server":"agentflow-gate","status":"completed","arguments":{"decision":"pass","reason":"简报"},"result":{"content":[]}}}
`

func roleAnswer(role, extra string) string {
	return `{"role":"` + role + `","roleVersion":7,"ruleVersion":"` + roleRuleSource + `","summary":"简报"` + extra + "}"
}

const roleDesignExtra = `,"decision":"reuse","sources":[{"url":"https://example.org/doc#api"}],"searchQueries":["private query"]`

func simulateRoleTurn(t *testing.T, role windowsRoleTurn, events, answer string, exit int) *windowsTurn {
	t.Helper()
	role.tools = make(map[string]string)
	turn := newWindowsTurn("", "", func(e domain.TelemetryEvent) {
		raw, err := json.Marshal(e)
		if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "example.org") || strings.Contains(string(raw), "简报") {
			t.Fatal("raw role data escaped")
		}
		if e.Name == "agent.completed" && (e.Attributes["artifactSHA256"] != WorkspaceContentSHA(answer) || e.Attributes["roleSHA256"] != role.SHA256) {
			t.Fatal("unbound completion")
		}
	})
	turn.role = &role
	transcript := `{"type":"thread.started","thread_id":"11111111-2222-4333-8444-555555555555"}
{"type":"turn.started"}
` + events + `{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":` + strconv.Quote(answer) + `}}
{"type":"turn.completed","usage":{"input_tokens":25,"output_tokens":5,"cached_input_tokens":0,"cache_write_input_tokens":0,"reasoning_output_tokens":0}}`
	for frame := range strings.SplitSeq(transcript, "\n") {
		turn.observe(domain.TelemetryEvent{Name: "process.stdout", Message: frame})
	}
	turn.observe(domain.TelemetryEvent{Name: "process.finished", Attributes: map[string]any{"exitCode": exit}})
	return turn
}

// Exercise the real Gate writer while replaying synthetic CLI observations.
// Only a short summary is passed to the next independently prepared role.
func TestWindowsCodexRoleHandoff(t *testing.T) {
	brief := "--sandbox=workspace-write private brief"
	for _, tc := range []struct{ key, name string }{{"requirements", "requirement"}, {"design", "design"}, {"development", "change"}, {"review", "review"}, {"test", "test-report"}} {
		if !t.Run(tc.key, func(t *testing.T) {
			task, binding := windowsRoleFixture(t, tc.key, tc.name, brief)
			s := roleSandbox(t, task)
			cmd, err := s.PrepareRole(NewExecutorRunner(), task, binding)
			if err != nil {
				t.Fatal(err)
			}
			stdin, err := io.ReadAll(cmd.Stdin)
			args := strings.Join(cmd.Argv, " ")
			if err != nil || string(stdin) != brief || strings.Contains(args, brief) || strings.Contains(args, "private") || strings.Contains(args, "--ephemeral") ||
				!slices.Contains(cmd.Argv, `web_search="live"`) || slices.Contains(cmd.Argv, `web_search="disabled"`) ||
				!slices.Contains(cmd.Argv, `permissions.loopforge-read.network.enabled=false`) || !slices.Contains(cmd.Argv, "--output-schema") ||
				!slices.Contains(cmd.Argv, `mcp_servers.agentflow-gate.enabled_tools=["submit_gate_result"]`) ||
				!slices.Contains(cmd.Argv, "developer_instructions="+strconv.Quote(s.role.instructions)) || !strings.Contains(s.role.instructions, "workflow first\n\ncommon ") ||
				!strings.HasSuffix(s.role.instructions, task.Invocation.Agent.Prompt) || task.Invocation.Assets.Rules[0].Priority != 10 {
				t.Fatal("role instructions, permissions or input changed")
			}
			if _, err := s.material(); err != nil {
				t.Fatal("schema mismatch")
			}
			if s.RoleOutputs() != nil {
				t.Fatal("role produced outputs before execution")
			}
			events, extra := roleGateEvents, ""
			if tc.key == "design" {
				events, extra = roleSearchEvents+events, roleDesignExtra
			}
			answer := roleAnswer(tc.key, extra)
			turn := simulateRoleTurn(t, *s.role, events, answer, 0)
			summary, err := turn.result()
			if err != nil || summary != "简报" {
				t.Fatalf("invalid result: %v", err)
			}
			if tc.key == "design" {
				searches := turn.role.searches
				if len(searches) != 2 || searches[0].At.IsZero() || !slices.Equal(searches[0].QuerySHA256, []string{WorkspaceContentSHA("private query")}) ||
					!slices.Contains(searches[1].SourceSHA256, WorkspaceContentSHA("https://example.org/doc")) {
					t.Fatal("lost typed research evidence")
				}
			}
			gate := task.Invocation.GateResultPath
			if _, err := turn.roleOutputs(s.workspace, gate); !errors.Is(err, errWindowsGate) {
				t.Fatal("missing Gate file accepted")
			}
			req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"pass","reason":"简报"}}}`
			if err := gatemcp.Run(strings.NewReader(req), io.Discard, filepath.Join(s.workspace, gate)); err != nil {
				t.Fatal(err)
			}
			out, err := turn.roleOutputs(s.workspace, gate)
			if err != nil || len(out.Files) != 2 || out.Files[tc.name+".json"] != answer || out.Files[gate] == "" {
				t.Fatal("missing structured result or Gate")
			}
			turn.completed()
			if err := os.WriteFile(filepath.Join(s.home.Path(), windowsRoleSchema), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.material(); err == nil {
				t.Fatal("changed schema accepted")
			}
			brief = summary
		}) {
			return
		}
	}
}

func TestWindowsCodexRoleEvidence(t *testing.T) {
	task, binding := windowsRoleFixture(t, "design", "design", "brief")
	s := roleSandbox(t, task)
	if _, err := s.PrepareRole(NewExecutorRunner(), task, binding); err != nil {
		t.Fatal(err)
	}
	valid := roleAnswer("design", roleDesignExtra)
	const events = roleSearchEvents + roleGateEvents
	const hit = `"action":{"type":"search"},"results":[{"url":"https://example.org/doc"}]`
	listed := strings.Replace(events, `"action":{"type":"search"}`, hit, 1)
	batch := strings.Replace(events, `"action":{"type":"search"}`, `"action":{"type":"search","queries":["first","second"]}`, 1)
	t.Run("grouped-queries", func(t *testing.T) {
		answer := strings.Replace(valid, `"private query"`, `"first","second"`, 1)
		if _, err := simulateRoleTurn(t, *s.role, batch, answer, 0).result(); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		name, frames, answer string
		exit                 int
	}{
		{"missing-search", roleGateEvents, valid, 0},
		{"open-only", strings.Replace(events, `"type":"search"`, `"type":"other"`, 1), valid, 0},
		{"missing-query", strings.Replace(events, "private query", "", 1), valid, 0},
		{"mismatched-call", strings.Replace(events, "c1", "c4", 1), valid, 0},
		{"repeated-call", strings.ReplaceAll(events, "c3", "c1"), valid, 0},
		{"reused-unclassified-call", strings.ReplaceAll(events, "c3", "c2"), valid, 0},
		{"unreported-search", events, strings.Replace(valid, `"private query"`, "", 1), 0},
		{"invented-query", events, strings.Replace(valid, "private query", "paraphrased query", 1), 0},
		{"batch-display-label", batch, valid, 0},
		{"listed-then-404", strings.Replace(listed, `"content":"private page"`, `"error":{"status":404}`, 1), valid, 0},
		{"listed-only", strings.Replace(listed, `"type":"open_page"`, `"type":"other"`, 1), valid, 0},
		{"unverified-url", events, strings.Replace(valid, "example.org", "unseen.example", 1), 0},
		{"error-response", strings.Replace(events, `"content":"private page"`, `"error":{"status":404}`, 1), valid, 0},
		{"duplicate-gate", events + roleGateEvents, valid, 0},
		{"late-search", roleGateEvents + roleSearchEvents, valid, 0},
		{"reroute", `{"type":"item.completed","item":{"type":"error","severity":"warning","message":"model rerouted: private"}}` + "\n" + events, valid, 0},
		{"failed-exit", events, valid, 1},
		{"changed-gate", strings.Replace(events, "pass", "fail", 1), valid, 0},
		{"mismatched-summary", events, strings.Replace(valid, "简报", "other", 1), 0},
		{"duplicate-key", events, strings.Replace(valid, `"decision":`, `"decision":"implement","decision":`, 1), 0},
		{"old-version", events, strings.Replace(valid, `"roleVersion":7`, `"roleVersion":6`, 1), 0},
		{"invalid-role", events, strings.Replace(valid, "design", "test", 1), 0},
		{"empty-decision", events, strings.Replace(valid, `"reuse"`, "null", 1), 0},
		{"command", `{"type":"item.started","item":{"type":"command_execution"}}` + "\n" + events, valid, 0},
		{"write", `{"type":"item.completed","item":{"type":"file_change"}}` + "\n" + events, valid, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := simulateRoleTurn(t, *s.role, tc.frames, tc.answer, tc.exit)
			if result, err := got.result(); err == nil || result != "" {
				t.Fatal("accepted unverifiable evidence")
			}
		})
	}
	for _, decision := range []string{"fail", "rework"} {
		t.Run(decision, func(t *testing.T) {
			answer := roleAnswer("design", `,"decision":null,"sources":[],"searchQueries":[]`)
			turn := simulateRoleTurn(t, *s.role, strings.ReplaceAll(roleGateEvents, "pass", decision), answer, 0)
			if result, err := turn.result(); err != nil || result != "简报" {
				t.Fatal("lost diagnostic")
			}
			file := "test-gate.json"
			for _, d := range []string{"pass", decision} {
				gate := fmt.Sprintf(`{"decision":%q,"reason":"简报"}`, d)
				if err := os.WriteFile(filepath.Join(s.workspace, file), []byte(gate), 0600); err != nil {
					t.Fatal(err)
				}
				out, err := turn.roleOutputs(s.workspace, file)
				if d == "pass" {
					if err == nil || out != nil {
						t.Fatal("conflicting Gate file accepted")
					}
				} else if err != nil || out.Files[file] != gate || out.Files["design.json"] != answer {
					t.Fatal("lost Gate decision")
				}
			}
		})
	}
}

func TestWindowsCodexRoleDispatch(t *testing.T) {
	task, role := windowsRoleFixture(t, "requirements", "requirement", "short brief")
	inv := task.Invocation
	sel := inv.WindowsCodex
	sel.Identity = domain.WindowsCodexIdentity{AccountAlias: strings.Repeat("1", 24), WorkspaceAlias: strings.Repeat("2", 24)}
	sel.OwnerUserID, sel.WorkflowRevision, sel.SandboxProfileID = 1, 2, "native"
	sel.RunnerVersion = domain.RunnerVersionWindowsRoles
	catalog := domain.WindowsCodexCatalog{Version: sel.CLIVersion, Identity: sel.Identity, Models: []domain.CLIModel{{ID: sel.Model, DiscoveredReasoningEfforts: &[]string{sel.Effort}}}}
	rt := catalog.Runtime("codex.exe")
	rt.Capabilities = []string{domain.RuntimeCapabilityWindowsRoles}
	runner := domain.Runner{ID: task.RunnerID, OwnerUserID: 1, OS: "windows", Arch: "amd64", RunnerVersion: sel.RunnerVersion, Status: domain.RunnerStatusOnline, MaxConcurrency: 1, RunLimit: 1,
		SharedProjectIDs: []string{sel.ProjectID}, Runtimes: []domain.RunnerRuntime{rt}, LoginModels: map[string][]domain.CLIModel{"codex": catalog.Models}}
	inv.CredentialSource = domain.RuntimeAuthLocal
	inv.NodeAttempt, inv.DisableBrowser, inv.ReportOutputs = 1, true, true
	inv.OutputFiles = []string{inv.Agent.ArtifactOutputs[0].Path, inv.GateResultPath}
	task.Provider, task.MaxAttempts = "codex", 1
	task.Workspace = domain.WindowsRoleWorkspace(task.RunID, task.NodeID, inv.NodeAttempt)
	task.Sandbox = &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: sel.SandboxProfileID, Driver: domain.SandboxDriverNative, ProjectID: sel.ProjectID}}
	binding, err := domain.FreezeWindowsCodexRole(task, role.Key, role.RuleVersion, role.Schema)
	if err != nil {
		t.Fatal(err)
	}
	inv.WindowsRole = &binding
	if err := runner.CheckWindowsCodexDispatch(task); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	var delivered domain.RunnerTask
	if err := json.Unmarshal(raw, &delivered); err != nil {
		t.Fatal(err)
	}
	if err := runner.CheckWindowsCodexDispatch(delivered); err != nil {
		t.Fatal("wire", err)
	}
	old := runner
	old.RunnerVersion = domain.RunnerVersionWindowsCodex
	if old.WindowsCodexReady() {
		t.Fatal("mismatched capability")
	}
	old.Runtimes = []domain.RunnerRuntime{catalog.Runtime("codex.exe")}
	if !old.WindowsCodexReady() || old.CheckWindowsCodexDispatch(task) == nil {
		t.Fatal("v1 readiness or version boundary")
	}
	for name, change := range map[string]func(*domain.RunnerTask){
		"wrong-node":      func(q *domain.RunnerTask) { q.Workspace = domain.WindowsRoleWorkspace(q.RunID, "other", 1) },
		"changed-attempt": func(q *domain.RunnerTask) { q.Invocation.NodeAttempt++ },
		"changed-input": func(q *domain.RunnerTask) {
			q.Invocation.Inputs = []domain.RunnerInputFile{{Path: "requirement.json", ArtifactID: "other", SHA256: strings.Repeat("a", 64)}}
		},
		"unbound-file":  func(q *domain.RunnerTask) { q.Invocation.OutputFiles = []string{"other.json", inv.GateResultPath} },
		"no-contract":   func(q *domain.RunnerTask) { q.Invocation.WindowsRole = nil },
		"extra-command": func(q *domain.RunnerTask) { q.Command = "blocked" },
	} {
		t.Run(name, func(t *testing.T) {
			copyTask, copyInv := task, *inv
			copyTask.Invocation = &copyInv
			change(&copyTask)
			if runner.CheckWindowsCodexDispatch(copyTask) == nil {
				t.Fatal("stale dispatch accepted")
			}
		})
	}
}
