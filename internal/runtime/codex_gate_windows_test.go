package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// The official local server can start an ephemeral thread and invoke the
// built-in Gate without a model turn. No login or catalog RPC is needed.
func TestWindowsCodexGateWithoutModel(t *testing.T) {
	s, command := windowsProbeFixture(t)
	for _, dir := range []string{s.workspace, filepath.Dir(s.workspace)} {
		if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("unrelated synthetic marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"app-server", "--listen", "stdio://"}
	for i := 4; i < len(command.Argv)-1; i += 2 {
		switch command.Argv[i] {
		case "-c":
			args = append(args, command.Argv[i], command.Argv[i+1])
		case "--model": // Synthetic; never start a model turn.
		default:
			t.Fatal("unexpected exec option")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := s.cli(ctx, args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	prepareCommandProcess(cmd)
	cleanup, err := startCommandProcess(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		cancel()
		_ = cmd.Wait()
		cleanup()
	}()
	enc := json.NewEncoder(in)
	scanner := bufio.NewScanner(out)
	scanner.Buffer(nil, 1<<20)
	id := 0
	call := func(method string, params any, target any, wantCode ...int) {
		t.Helper()
		id++
		if err := enc.Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		if len(wantCode) > 0 {
			for scanner.Scan() {
				var response struct {
					ID    int
					Error struct{ Code int }
				}
				if json.Unmarshal(scanner.Bytes(), &response) == nil && response.ID == id {
					if response.Error.Code != wantCode[0] {
						t.Fatalf("%s error code=%d, want=%d", method, response.Error.Code, wantCode[0])
					}
					return
				}
			}
			t.Fatalf("%s missing expected rejection", method)
		}
		raw := codexLoginResult(scanner, id)
		if raw == nil || target != nil && json.Unmarshal(raw, target) != nil {
			t.Fatalf("%s failed or returned an unexpected result", method)
		}
	}
	call("initialize", map[string]any{"clientInfo": map[string]string{"name": "loopforge", "version": "1.0.0"}, "capabilities": map[string]bool{"experimentalApi": true}}, nil)
	if err := enc.Encode(map[string]string{"method": "initialized"}); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Config struct {
			Windows     struct{ Sandbox string }
			Default     string `json:"default_permissions"`
			Permissions map[string]struct{ Network struct{ Enabled *bool } }
		}
	}
	call("config/read", map[string]any{"includeLayers": false, "cwd": s.workspace}, &cfg)
	network := cfg.Config.Permissions[windowsCodexProfile].Network.Enabled
	if cfg.Config.Windows.Sandbox != "mxc" || cfg.Config.Default != windowsCodexProfile || network == nil || *network {
		t.Fatalf("MXC=%t default=%t network flag present=%t", cfg.Config.Windows.Sandbox == "mxc", cfg.Config.Default == windowsCodexProfile, network != nil)
	}
	t.Log("effective configuration: windows.sandbox=mxc default_permissions=loopforge-read network.enabled=false")
	var thread struct {
		Thread                  struct{ ID string }
		InstructionSources      []string
		RuntimeWorkspaceRoots   []string
		ActivePermissionProfile struct{ ID string }
		ApprovalPolicy          string
	}
	call("thread/start", map[string]any{"cwd": s.workspace, "ephemeral": true}, &thread)
	if thread.Thread.ID == "" || thread.ActivePermissionProfile.ID != windowsCodexProfile || thread.ApprovalPolicy != "never" || thread.InstructionSources == nil || len(thread.InstructionSources) != 0 ||
		!slices.Equal(thread.RuntimeWorkspaceRoots, []string{s.workspace}) {
		t.Fatalf("wrong thread scope: id=%t permission=%q approval=%q sources=%d roots=%d", thread.Thread.ID != "", thread.ActivePermissionProfile.ID, thread.ApprovalPolicy, len(thread.InstructionSources), len(thread.RuntimeWorkspaceRoots))
	}
	t.Log("ephemeral thread: permission=loopforge-read approval=never runtimeWorkspaceRoots=[workspace] instructionSources=[] with synthetic AGENTS.md in workspace and parent")
	var servers struct {
		Data []struct {
			Name  string
			Tools map[string]json.RawMessage
		}
	}
	call("mcpServerStatus/list", map[string]any{"threadId": thread.Thread.ID, "detail": "toolsAndAuthOnly"}, &servers)
	if len(servers.Data) != 1 || servers.Data[0].Name != gateMCPServerID || len(servers.Data[0].Tools) != 1 || servers.Data[0].Tools["submit_gate_result"] == nil {
		t.Fatalf("expected only the built-in Gate: %d servers", len(servers.Data))
	}
	resultPath := filepath.Join(s.workspace, ".agentflow/gate-results/read/attempt-1.json")
	submit := func(decision string, wantError bool) {
		t.Helper()
		var response struct{ IsError bool }
		params := map[string]any{"threadId": thread.Thread.ID, "server": gateMCPServerID, "tool": "submit_gate_result",
			"arguments": map[string]string{"decision": decision, "reason": "fixture"}}
		if wantError {
			call("mcpServer/tool/call", params, nil, -32602)
			return
		}
		call("mcpServer/tool/call", params, &response)
		if response.IsError {
			t.Errorf("submission %q error=%t", decision, response.IsError)
		}
	}
	submit("invalid", true)
	if _, err := os.Stat(resultPath); !os.IsNotExist(err) {
		t.Fatal("invalid Gate result was retained")
	}
	submit("pass", false)
	submit("fail", true)
	body, err := os.ReadFile(resultPath)
	var result domain.GateResult
	if err != nil || json.Unmarshal(body, &result) != nil || result.Decision != "pass" || strings.TrimSpace(result.Reason) != "fixture" {
		t.Fatal("Gate did not retain exactly the valid submission")
	}
	t.Log("one MCP server and one tool; invalid refused, valid submitted once, duplicate refused; no model turn")
	var control struct{ InstructionSources []string }
	call("thread/start", map[string]any{"cwd": s.workspace, "ephemeral": true, "config": map[string]any{
		"project_doc_max_bytes": 512, "project_root_markers": []string{"AGENTS.md"},
	}}, &control)
	if !slices.Equal(control.InstructionSources, []string{filepath.Join(s.workspace, "AGENTS.md")}) {
		t.Fatalf("instruction-source positive control: %d files", len(control.InstructionSources))
	}
	t.Log("positive control: enabling project documents loaded the workspace AGENTS.md")
}
