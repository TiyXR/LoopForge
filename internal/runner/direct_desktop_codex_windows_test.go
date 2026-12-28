package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gatemcp"
	"agentflow/internal/runtime"
)

func TestDesktopCodexAdmission(t *testing.T) {
	sessionErr := errors.New("session unavailable")
	task := codexFixture()
	task.Workspace = filepath.Join(t.TempDir(), "runs", task.RunID, "workspace")
	ready := func() bool { t.Fatal("unexpected tool probe"); return false }
	check := func() error { return nil }
	if _, err := NewDesktopExecutor(func() error { return sessionErr }, true, ready)(t.Context(), task, nil); !errors.Is(err, sessionErr) {
		t.Fatal(err)
	}
	for _, run := range []LocalExecute{
		NewDesktopExecutor(check, false, ready), NewDesktopExecutor(check, true, nil), NewDesktopExecutor(check, true, func() bool { return false }),
	} {
		if r, err := run(t.Context(), task, nil); err != nil || r.Status != domain.RunnerTaskFailed {
			t.Fatal(r, err)
		}
	}
	task.Invocation.Repository.CloneURL = "file:///unsupported"
	if r, err := NewDesktopExecutor(check, true, func() bool { return true })(t.Context(), task, nil); err != nil || r.Status != domain.RunnerTaskFailed {
		t.Fatal(r, err)
	}
	if _, err := os.Stat(task.Workspace); !os.IsNotExist(err) {
		t.Fatal("workspace created before admission")
	}
	script := desktopScriptFixture(t)
	script.Invocation.DirectScriptLanguage = "cmd"
	if r, err := NewDesktopExecutor(check, true, ready)(t.Context(), script, nil); err != nil || r.ExitCode == nil || *r.ExitCode != 23 {
		t.Fatal(r, err)
	}
}

// Run the test binary as the projected executor. No repository, login or model.
func TestDesktopCodexChild(t *testing.T) {
	mode := os.Getenv("T05_SYNTHETIC_CHILD")
	if mode == "" {
		return
	}
	if !strings.Contains(strings.Join(os.Args, " "), "agentflow-gate") || os.Getenv("GIT_TERMINAL_PROMPT") != "0" {
		os.Exit(17)
	}
	if _, err := os.Stat("gate.json"); !os.IsNotExist(err) {
		os.Exit(18)
	}
	fmt.Fprintln(os.Stderr, "fixture ready")
	switch mode {
	case "cancel", "disconnect":
		time.Sleep(8 * time.Second)
		os.Exit(19)
	case "failure":
		os.Exit(23)
	}
	if err := os.WriteFile("check.txt", []byte("new"), 0600); err != nil {
		os.Exit(20)
	}
	request := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"rework","reason":"fixture","actionRequired":"repeat"}}}`
	if err := gatemcp.Run(strings.NewReader(request), io.Discard, "gate.json"); err != nil {
		os.Exit(21)
	}
	fmt.Println(`{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"fixture result"}}`)
	fmt.Println(`{"type":"turn.completed"}`)
	os.Exit(0)
}

func TestDesktopCodexLocalExecution(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("AGENTFLOW_GATE_MCP_BINARY") == "" {
		// Only the materialized command is needed. The child uses gatemcp.Run.
		gate := filepath.Join(t.TempDir(), "fixture.exe")
		if err := os.WriteFile(gate, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGENTFLOW_GATE_MCP_BINARY", gate)
	}
	for _, mode := range []string{"success", "checkout", "withdraw", "login", "failure", "cancel", "disconnect", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			task := codexFixture()
			task.Workspace = filepath.Join(t.TempDir(), "runs", task.RunID, "workspace")
			inv := task.Invocation
			inv.Executor.Binary = exe
			inv.Executor.Protocol = "jsonl"
			inv.Executor.Args = []string{"-test.run=^TestDesktopCodexChild$", "--"}
			inv.OutputFiles = append(inv.OutputFiles, "check.txt")
			inv.FreshOutputFiles = []string{"check.txt"}
			wire, err := ProjectDesktopCodexTask(task)
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("fixture failure")
			var checked, logged, cleaned bool
			d := desktopExecutor{checkSession: func() error { return nil }, development: true, codexReady: func() bool { return !checked || mode != "withdraw" },
				checkout: func(_ context.Context, w string, i *domain.RunnerInvocation, _ ...bool) error {
					checked = true
					if len(i.Repositories) != 1 || i.Repository != nil || w != task.Workspace {
						t.Fatal("not projected")
					}
					if mode == "checkout" {
						return failure
					}
					return os.WriteFile(filepath.Join(w, "gate.json"), []byte("stale"), 0600)
				},
				login: func(sb runtime.Sandbox, provider, run, node string) (map[string]string, func() error, error) {
					logged = true
					if !checked || provider != "codex" || run != task.RunID || node != task.NodeID || sb.Workspace() != task.Workspace {
						t.Fatal("login scope")
					}
					if mode == "login" {
						return nil, nil, failure
					}
					return map[string]string{"T05_SYNTHETIC_CHILD": mode}, func() error {
						cleaned = true
						if mode == "cleanup" {
							return failure
						}
						return nil
					}, nil
				},
			}
			var stderr, stdout bool
			r, err := d.execute(ctx, wire, func(ev domain.RunnerTaskEvent) error {
				if ev.Type == "stderr" && ev.Data == "fixture ready" {
					stderr = true
					if mode == "cancel" {
						cancel()
					}
					if mode == "disconnect" {
						return failure
					}
				}
				if ev.Type == "stdout" {
					stdout = true
				}
				return nil
			})
			if !checked || logged != (mode != "checkout" && mode != "withdraw") || cleaned != (logged && mode != "login") {
				t.Fatalf("lifecycle %v %v %v: %+v", checked, logged, cleaned, r)
			}
			if mode == "disconnect" {
				if !errors.Is(err, failure) || r.Status != "" {
					t.Fatal(r, err)
				}
				return
			}
			if err != nil || !validDesktopCodexResult(wire.Invocation, r) {
				t.Fatal(r, err)
			}
			switch mode {
			case "withdraw":
				if r.Status != domain.RunnerTaskFailed || !strings.Contains(r.Error, "unavailable") {
					t.Fatal(r)
				}
			case "checkout", "login", "cleanup":
				if r.Status != domain.RunnerTaskFailed || !strings.Contains(r.Error, failure.Error()) {
					t.Fatal(r)
				}
			case "cancel":
				if !stderr || r.Status != domain.RunnerTaskCanceled || r.Outputs != nil {
					t.Fatal(r)
				}
			case "failure":
				if !stderr || r.Status != domain.RunnerTaskFailed || r.ExitCode == nil || *r.ExitCode != 23 || r.Outputs == nil || len(r.Outputs.Files) != 0 {
					t.Fatal(r)
				}
			case "success":
				if !stderr || !stdout || r.Status != domain.RunnerTaskSuccess || r.Result != "fixture result" {
					t.Fatal(r)
				}
				var gate domain.GateResult
				if json.Unmarshal([]byte(r.Outputs.Files["gate.json"]), &gate) != nil || gate.Decision != "rework" || len(r.Outputs.FreshOutputFiles) != 1 || r.Outputs.FreshOutputFiles[0] != "check.txt" {
					t.Fatal(r.Outputs)
				}
			}
		})
	}
}
