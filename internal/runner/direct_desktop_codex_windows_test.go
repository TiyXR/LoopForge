package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gatemcp"
	"agentflow/internal/runtime"

	"golang.org/x/sys/windows"
)

func TestDesktopCodexAdmission(t *testing.T) {
	const configured = `C:\fixture\codex.exe`
	sessionErr := errors.New("session unavailable")
	task := codexFixture()
	task.Workspace = filepath.Join(t.TempDir(), "runs", task.RunID, "workspace")
	ready := func() bool { t.Fatal("unexpected tool probe"); return false }
	check := func() error { return nil }
	if _, err := NewDesktopExecutor(func() error { return sessionErr }, configured, ready)(t.Context(), task, nil); !errors.Is(err, sessionErr) {
		t.Fatal(err)
	}
	for _, run := range []LocalExecute{
		NewDesktopExecutor(check, "", ready), NewDesktopExecutor(check, "codex.exe", ready), NewDesktopExecutor(check, configured, nil), NewDesktopExecutor(check, configured, func() bool { return false }),
	} {
		if r, err := run(t.Context(), task, nil); err != nil || r.Status != domain.RunnerTaskFailed {
			t.Fatal(r, err)
		}
	}
	task.Invocation.Repository.CloneURL = "file:///unsupported"
	if r, err := NewDesktopExecutor(check, configured, func() bool { return true })(t.Context(), task, nil); err != nil || r.Status != domain.RunnerTaskFailed {
		t.Fatal(r, err)
	}
	if _, err := os.Stat(task.Workspace); !os.IsNotExist(err) {
		t.Fatal("workspace created before admission")
	}
	script := desktopScriptFixture(t)
	script.Invocation.DirectScriptLanguage = "cmd"
	if r, err := NewDesktopExecutor(check, configured, ready)(t.Context(), script, nil); err != nil || r.ExitCode == nil || *r.ExitCode != 23 {
		t.Fatal(r, err)
	}
}

const desktopGate = ".agentflow/gate-results/node/attempt-1.json"

// Run the test binary as the projected executor. No repository, login or model.
func TestDesktopCodexChild(t *testing.T) {
	mode := os.Getenv("T05_SYNTHETIC_CHILD")
	if mode == "" {
		return
	}
	hwnd, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
	if hwnd != 0 && windows.IsWindowVisible(windows.HWND(hwnd)) {
		os.Exit(26)
	}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(os.Args[0], exe) || len(os.Args) < 8 || !slices.Equal(os.Args[3:8], []string{"exec", "--json", "--sandbox", "workspace-write", "--skip-git-repo-check"}) {
		os.Exit(24)
	}
	model := slices.Index(os.Args, "--model")
	effort := slices.Index(os.Args, `model_reasoning_effort="medium"`)
	if model < 0 || model+1 >= len(os.Args) || os.Args[model+1] != "gpt-6.2-sol" || effort < 1 || os.Args[effort-1] != "-c" {
		os.Exit(25)
	}
	if err := os.WriteFile("child.started", []byte(mode), 0600); err != nil {
		os.Exit(16)
	}
	if !strings.Contains(strings.Join(os.Args, " "), "agentflow-gate") || os.Getenv("GIT_TERMINAL_PROMPT") != "0" {
		os.Exit(17)
	}
	if _, err := os.Stat(desktopGate); !os.IsNotExist(err) {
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
	if mode != "stale" && mode != "missing" {
		if err := os.WriteFile("check.txt", []byte("new"), 0600); err != nil {
			os.Exit(20)
		}
	}
	if mode != "noGate" {
		request := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"rework","reason":"fixture","actionRequired":"repeat"}}}`
		if err := gatemcp.Run(strings.NewReader(request), io.Discard, desktopGate); err != nil {
			os.Exit(21)
		}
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
	for _, mode := range []string{
		"success", "noGate", "stale", "missing",
		"lateWithdraw", "lateSession", "lateCancel",
		"checkout", "withdraw", "login", "failure", "cancel", "disconnect", "cleanup",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			task := codexFixture()
			task.Workspace = filepath.Join(t.TempDir(), "runs", task.RunID, "workspace")
			inv := task.Invocation
			inv.Executor.Binary = "never-run-from-claim.exe"
			inv.Executor.Model, inv.Executor.Effort = "gpt-6.2-sol", "medium"
			inv.Executor.Protocol = "jsonl"
			inv.Executor.Args = []string{"-test.run=^TestDesktopCodexChild$", "--", "exec", "--json", "--sandbox", "workspace-write", "--skip-git-repo-check"}
			// First dispatch: no previous outputs, recovery enabled for run scope.
			inv.GateResultPath = desktopGate
			inv.OutputFiles = []string{"check.txt", desktopGate}
			inv.RecoverOutputs = true
			wire, err := ProjectDesktopCodexTask(task)
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("fixture failure")
			var checked, logged bool
			var cleanups int
			d := desktopExecutor{
				codexExe: exe,
				checkSession: func() error {
					if logged && mode == "lateSession" {
						return failure
					}
					return nil
				},
				codexReady: func() bool { return !(checked && mode == "withdraw" || logged && mode == "lateWithdraw") },
				checkout: func(_ context.Context, w string, i *domain.RunnerInvocation, _ ...bool) error {
					checked = true
					if len(i.Repositories) != 1 || i.Repository != nil || w != task.Workspace {
						t.Fatal("not projected")
					}
					if mode == "checkout" {
						return failure
					}
					return seedDesktopOutputs(w, mode)
				},
				login: func(sb runtime.Sandbox, provider, run, node string) (map[string]string, func() error, error) {
					logged = true
					if !checked || provider != "codex" || run != task.RunID || node != task.NodeID || sb.Workspace() != task.Workspace {
						t.Fatal("login scope")
					}
					if mode == "login" {
						return nil, nil, failure
					}
					if mode == "lateCancel" {
						cancel()
					}
					return map[string]string{"T05_SYNTHETIC_CHILD": mode}, func() error {
						cleanups++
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
			if !checked || logged != (mode != "checkout" && mode != "withdraw") || cleanups > 1 || (cleanups == 1) != (logged && mode != "login") {
				t.Fatalf("lifecycle %v %v %v: %+v", checked, logged, cleanups, r)
			}
			if wire.Invocation.Executor.Binary != "never-run-from-claim.exe" {
				t.Fatal("mutated claim binary")
			}
			if !wire.Invocation.RecoverOutputs || len(wire.Invocation.FreshOutputFiles) != 0 {
				t.Fatal("changed wire defaults")
			}
			if strings.HasPrefix(mode, "late") {
				if _, err := os.Stat(filepath.Join(task.Workspace, "child.started")); !os.IsNotExist(err) {
					t.Fatal("child started after withdrawal", err)
				}
				if stdout || stderr || r.Outputs != nil || r.ExitCode != nil {
					t.Fatalf("after withdrawal stdout=%v stderr=%v outputs=%v status=%s", stdout, stderr, r.Outputs != nil, r.Status)
				}
				if mode == "lateSession" {
					if !errors.Is(err, failure) {
						t.Fatal(err)
					}
					return
				}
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
			case "lateCancel":
				if r.Status != domain.RunnerTaskCanceled {
					t.Fatal(r)
				}
			case "withdraw", "lateWithdraw":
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
			case "success", "stale", "missing", "noGate":
				if !stderr || !stdout || r.Status != domain.RunnerTaskSuccess || r.Result != "fixture result" {
					t.Fatal(r)
				}
				checkDesktopOutputs(t, wire, r.Outputs, mode)
			}
		})
	}
}

func seedDesktopOutputs(w, mode string) error {
	files := map[string]string{desktopGate: "stale", "fixtures/attempt-1.json": `{"decision":"pass","reason":"old"}`, "fixtures/check.txt": "old fixture"}
	if mode != "missing" {
		files["check.txt"] = "old checkout"
	}
	for rel, data := range files {
		path := filepath.Join(w, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			return err
		}
	}
	return nil
}

func checkDesktopOutputs(t *testing.T, task domain.RunnerTask, out *domain.RunnerTaskOutputs, mode string) {
	t.Helper()
	var gate domain.GateResult
	raw := out.Files[desktopGate]
	if mode == "noGate" {
		if raw != "" {
			t.Errorf("unsubmitted gate: %s", raw)
		}
	} else if json.Unmarshal([]byte(raw), &gate) != nil || gate.Decision != "rework" {
		t.Errorf("wrong gate: %s", raw)
	}
	if len(out.Recovered) != 0 {
		t.Errorf("unexpected recovery: %v", out.Recovered)
	}
	if mode == "stale" && out.FileErrors["check.txt"] != runtime.ErrStaleArtifactOutput.Error() {
		t.Errorf("unchanged output not marked stale: %v", out.FileErrors)
	}
	want := 0
	if mode == "success" || mode == "noGate" {
		want = 1
	}
	if len(out.FreshOutputFiles) != want || (want == 1 && out.FreshOutputFiles[0] != "check.txt") {
		t.Errorf("fresh outputs: %v", out.FreshOutputFiles)
	}
	var uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "PUT" || r.URL.Query().Get("path") != "check.txt" || string(b) != "new" {
			t.Errorf("unexpected upload %q: %v", b, err)
		}
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	d := Daemon{client: NewClient(server.URL)}
	d.uploadTaskOutputs(t.Context(), task, out)
	if int(uploads.Load()) != want || len(out.FileBlobs) != want {
		t.Errorf("uploads=%d blobs=%d want=%d", uploads.Load(), len(out.FileBlobs), want)
	}
}
