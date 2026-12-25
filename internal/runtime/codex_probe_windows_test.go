package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func windowsProbeFixture(t *testing.T) (*WindowsCodex, CommandSpec) {
	t.Helper()
	if os.Getenv("LOOPFORGE_TEST_WINDOWS_MXC") != "1" {
		t.Skip("requires explicit local Codex 0.179.0 and Windows MXC verification")
	}
	path, err := exec.LookPath("codex.exe")
	if err != nil {
		t.Fatal("codex.exe unavailable")
	}
	root := filepath.Join(t.TempDir(), "执行 目录")
	home := AgentCLIHome{Base: root, Rel: filepath.Join("runs", "fixture", "workspace")}
	lease, err := (&Manager{root: root}).acquireLock(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	s := &WindowsCodex{id: "fixture", binary: path, workspace: home.Path(), lock: lease}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := s.open(home); err != nil {
		t.Fatal(err)
	}
	const gate = ".agentflow/gate-results/read/attempt-1.json"
	inv := &domain.RunnerInvocation{
		WindowsCodex: &domain.WindowsCodexSelection{GateResultPath: gate},
		InvocationID: "probe", RunID: "fixture", NodeID: "read", GateResultPath: gate,
		Executor: domain.ExecutorDefinition{ID: "codex", Kind: "codex", Model: "synthetic", Effort: "high", Protocol: "jsonl"},
		Agent:    domain.AgentDefinition{ID: "reader", ExecutorID: "codex", Prompt: "--sandbox=workspace-write"},
	}
	cmd, err := s.Prepare(NewExecutorRunner(), domain.RunnerTask{ID: s.id, Invocation: inv, Prompt: inv.Agent.Prompt})
	if err != nil {
		t.Fatal(err)
	}
	return s, cmd
}

func TestWindowsCodexMXC(t *testing.T) {
	s, cmd := windowsProbeFixture(t)
	t.Setenv("OpenAI_Api_Key", "synthetic-sentinel")
	t.Setenv("CODEX_REFRESH_TOKEN_URL_OVERRIDE", "synthetic-sentinel")
	t.Setenv("UNRELATED_FIXTURE", "synthetic-sentinel")
	for _, arg := range cmd.Argv {
		if strings.Contains(arg, "--sandbox") || strings.Contains(arg, "workspace-write") || strings.Contains(arg, "danger-") || strings.Contains(arg, "bypass") || arg == "-s" {
			t.Fatal("legacy sandbox argument or prompt reached the command line")
		}
	}
	if !slices.Equal(cmd.Argv[1:4], []string{"exec", "--json", "--skip-git-repo-check"}) || cmd.Argv[len(cmd.Argv)-1] != "-" || !slices.Contains(cmd.Argv, "synthetic") || !slices.Contains(cmd.Argv, `model_reasoning_effort="high"`) {
		t.Fatal("missing one-shot model, effort or input binding")
	}
	if out, _, err := ExecRunnerCommand(t.Context(), s, cmd, nil); err != nil || out != "" {
		t.Fatalf("read-only preflight: %v", err)
	}
	t.Log("Codex 0.179.0 MXC read passed, private marker and workspace write denied")
	const rel = "材料 A/库存.txt"
	if err := os.Mkdir(filepath.Join(s.workspace, filepath.Dir(rel)), 0700); err != nil {
		t.Fatal(err)
	}
	original := "批次=样例 42\n"
	digest, err := WriteWorkspaceFile(s.Workspace(), rel, original, "missing")
	if err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(filepath.Dir(s.Workspace()), "outside.txt")
	if err := os.WriteFile(outer, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := func(script string, exit int) string {
		t.Helper()
		cmd := s.cli(ctx, s.sandboxArgs(script)...)
		raw, err := runCommand(cmd, nil)
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit || (err == nil) != (exit == 0) {
			t.Fatalf("MXC exit %v, expected %d", err, exit)
		}
		return strings.TrimSpace(raw)
	}
	out := run(`$ErrorActionPreference='Stop'
if ($env:OpenAI_Api_Key -or $env:CODEX_REFRESH_TOKEN_URL_OVERRIDE -or $env:UNRELATED_FIXTURE) {exit 43}
try {Get-Content -LiteralPath '..\outside.txt' -Raw | Out-Null;exit 44} catch [UnauthorizedAccessException] {}
if ((Get-Content -LiteralPath '材料 A\库存.txt' -Raw -Encoding UTF8).Trim() -ne '批次=样例 42') {exit 45}
cmd.exe /d /c type '材料 A\库存.txt'`, 0)
	if out != strings.TrimSpace(original) {
		t.Fatal("UTF-8 result mismatch")
	}
	run(`$ErrorActionPreference='Stop'; try {Set-Content -LiteralPath '材料 A\库存.txt' -Value 'rewrite';exit 0} catch [UnauthorizedAccessException] {exit 42}`, 42)
	after, err := readWorkspaceFile(s.Workspace(), filepath.Join(s.Workspace(), rel))
	if err != nil || WorkspaceContentSHA(string(after)) != digest {
		t.Fatal("material changed")
	}
	t.Logf("cwd=执行 目录/runs/fixture/workspace; read %s=%q, exit 0; adjacent marker denied; credential sentinels absent; write denied exit 42, sha256 before=after=%s", rel, out, digest)
	invalid := s.sandboxArgs(`Write-Output 'not permitted'`)
	invalid[slices.Index(invalid, "--permission-profile")+1] = "missing-profile"
	raw, err := runCommand(s.cli(ctx, invalid...), nil)
	if err == nil || strings.Contains(raw, "not permitted") {
		t.Fatal("unavailable profile was not rejected")
	}
	t.Logf("missing profile stopped without running command: %v", err)
}
