package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsCodexUsesGeneratedGate(t *testing.T) {
	root := filepath.Join(t.TempDir(), "任务 A")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	resultPath := ".agentflow/gate-results/reviewer/attempt-1.json"
	compiled, err := materializeInvocation(root, "review", domain.ExecutorDefinition{Kind: "codex"},
		domain.AgentDefinition{ID: "reviewer"}, domain.AgentAssetBundle{}, InvocationOptions{GateResultPath: resultPath})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string
			Env     map[string]string
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, compiled.AgentRoot, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	gate := cfg.MCPServers[gateMCPServerID]
	if len(cfg.MCPServers) != 1 || gate.Command != ".agentflow/config/reviewer/gate-mcp.exe" || gate.Env["AGENTFLOW_GATE_RESULT_PATH"] != resultPath {
		t.Fatalf("unexpected Gate configuration: %s", raw)
	}
	if !slices.Contains(compiled.Args, `mcp_servers.agentflow-gate.command="`+gate.Command+`"`) {
		t.Fatalf("Codex is missing the generated Gate command: %v", compiled.Args)
	}
	cmd := exec.CommandContext(t.Context(), gate.Command)
	cmd.Dir = root
	cmd.Env = []string{"AGENTFLOW_GATE_RESULT_PATH=" + resultPath}
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"pass","reason":"fixture"}}}` + "\n")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "Gate result submitted") {
		t.Fatalf("submit generated Gate result: %v %s", err, out)
	}
	body, err := os.ReadFile(filepath.Join(root, resultPath))
	var result domain.GateResult
	if err != nil || json.Unmarshal(body, &result) != nil || result.Decision != "pass" || result.Reason != "fixture" {
		t.Fatalf("unexpected Gate result: %v %s", err, body)
	}
}

func TestWindowsCodexRejectsAdditionalAssets(t *testing.T) {
	for _, assets := range []domain.AgentAssetBundle{
		{Rules: []domain.RuleDefinition{{ID: "extra"}}},
		{Skills: []domain.SkillDefinition{{ID: "extra"}}},
		{MCPServers: []domain.MCPServerDefinition{{ID: "extra"}}},
	} {
		root := t.TempDir()
		_, err := materializeInvocation(root, "review", domain.ExecutorDefinition{Kind: "codex"},
			domain.AgentDefinition{ID: "reviewer"}, assets, InvocationOptions{})
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("unexpected materialization result: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, ".agentflow")); !os.IsNotExist(err) {
			t.Fatalf("unexpected files after rejection: %v", err)
		}
	}
}
