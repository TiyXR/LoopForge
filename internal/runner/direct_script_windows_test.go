package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"

	"golang.org/x/sys/windows"
)

func systemToolsOnly(t *testing.T) {
	t.Helper()
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	t.Setenv("PATH", sys+";"+filepath.Join(sys, "WindowsPowerShell", "v1.0"))
	for _, tool := range []string{"git", "bash", "sh", "codex", "claude", "python"} {
		if path, err := exec.LookPath(tool); err == nil {
			t.Fatalf("unexpected %s", path)
		}
	}
}

func windowsNegativeOne() int {
	code := ^uint32(0)
	return int(code)
}

func checkMissingInterpreter(t *testing.T, r CompleteRequest, tool string) {
	t.Helper()
	t.Logf("missing %s status=%s exit=%v error=%s", tool, r.Status, r.ExitCode, r.Error)
	if r.ExitCode != nil {
		t.Errorf("missing interpreter returned exit %d: %s", *r.ExitCode, r.Error)
	}
	if r.Status != domain.RunnerTaskFailed || !strings.Contains(r.Error, tool) || (r.Outputs != nil && r.Outputs.RecoveryState == domain.RunRecoveryRetryDecision) {
		t.Errorf("missing interpreter: %+v", r)
	}
}

func TestWindowsDirectScript(t *testing.T) {
	python := os.Getenv("TEST_PYTHON_DIR")
	systemToolsOnly(t)
	reports := make(chan CompleteRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/complete") {
			var report CompleteRequest
			if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
				t.Error(err)
			}
			reports <- report
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	d := &Daemon{cfg: Config{Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: filepath.Join(t.TempDir(), "现场 测试")}, state: daemonState{RunnerID: "win"}, client: NewClient(srv.URL), controls: map[string]chan string{}, pendingControls: map[string]string{}}
	defer d.closeAllRunSandboxes(t.Context())
	p := domain.SandboxProfile{Driver: domain.SandboxDriverWindowsDirect, ProjectID: "p", ID: "windows-direct-p-win", DirectRunnerID: "win"}
	task := domain.RunnerTask{ID: "script", RunID: "r", RunnerID: "win", Provider: "terminal", Workspace: "runs/r/workspace", NodeID: "n", Command: "'现场 0.1.0.23'; exit 23", Invocation: &domain.RunnerInvocation{DirectScriptLanguage: "powershell", RunID: "r", NodeID: "n", ReportOutputs: true}, Sandbox: &domain.RunnerSandboxSpec{Profile: p}}
	run := func(language, source string, args ...string) CompleteRequest {
		task.Invocation.DirectScriptLanguage = language
		task.Command = source
		task.Args = args
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		d.running = 1
		d.executeTask(ctx, task)
		select {
		case report := <-reports:
			return report
		default:
			t.Fatal("no report")
			return CompleteRequest{}
		}
	}
	check := func(report CompleteRequest, exit int, want string) {
		t.Helper()
		status := domain.RunnerTaskSuccess
		if exit != 0 {
			status = domain.RunnerTaskFailed
		}
		if report.ExitCode == nil || *report.ExitCode != exit || report.Status != status || !strings.Contains(report.Result, want) {
			t.Errorf("want exit %d output %q, got %+v", exit, want, report)
			return
		}
		t.Logf("status=%s exit=%d output=%q", report.Status, *report.ExitCode, report.Result)
	}
	check(run("powershell", task.Command), 23, "现场 0.1.0.23")
	check(run("powershell", `if ($PWD.Path -ne $env:AGENTFLOW_WORKSPACE -or $env:AGENTFLOW_EXECUTION_SCOPE -ne "run") {throw "cwd"}
 $args -join "|"`, "中 文", "a'\"$b", "", "尾"), 0, "中 文|a'\"$b||尾")
	checkMissingInterpreter(t, run("pwsh", "exit 0"), "pwsh.exe")
	for _, shell := range []string{"powershell", "pwsh"} {
		if shell == "pwsh" {
			dir := os.Getenv("TEST_PWSH_DIR")
			if dir == "" {
				continue
			}
			t.Setenv("PATH", os.Getenv("PATH")+";"+dir)
		}
		args := []string{"O’Brien", "‘中文’", "a'\"$b", "", "line1\r\nline2\n", "2026-01-02T03:04:05Z"}
		report := run(shell, "ConvertTo-Json -InputObject $args -Compress", args...)
		var got []string
		if report.Status != domain.RunnerTaskSuccess || report.ExitCode == nil || *report.ExitCode != 0 || json.Unmarshal([]byte(report.Result), &got) != nil || !slices.Equal(got, args) {
			t.Errorf("%s argument mismatch: %q err=%s", shell, report.Result, report.Error)
		} else {
			t.Logf("%s literal arguments: %q", shell, got)
		}
	}
	check(run("cmd", "echo 现场 %~1\r\nexit /b 23", "0.1.0.23 测试"), 23, "现场 0.1.0.23 测试")
	check(run("cmd", "echo 现场 0.1.0.23"), 0, "现场 0.1.0.23")
	for _, args := range [][]string{nil, {"argument"}} {
		check(run("cmd", "set \"ERRORLEVEL=0\"\necho 现场 0.1.0.23\nexit /b 23", args...), 23, "现场 0.1.0.23")
		check(run("cmd", "set \"ERRORLEVEL=23\"\necho 现场 0.1.0.23\nexit /b 0", args...), 0, "现场 0.1.0.23")
	}
	if matches, _ := filepath.Glob(filepath.Join(d.taskWorkspace(task), "lf-*.cmd")); len(matches) > 0 {
		t.Fatal(matches)
	}
	missing := run("python", "print('no')")
	checkMissingInterpreter(t, missing, "python.exe")
	check(run("cmd", "echo negative\nexit /b -1"), windowsNegativeOne(), "negative")
	if python != "" {
		t.Setenv("PATH", os.Getenv("PATH")+";"+python)
		check(run("python", "import sys; print('现场', sys.argv[1]);sys.exit(23)", "0.1.0.23 测试"), 23, "现场 0.1.0.23 测试")
	}
}

// Exercise the durable HTTP cancellation fallback without a control socket.
// Process handles are acquired while both processes are alive, before cancel.
func TestWindowsDirectReconnectCancel(t *testing.T) {
	t.Run("foreground", func(t *testing.T) { testDirectCancellation(t, false) })
	t.Run("worker", func(t *testing.T) { testDirectCancellation(t, true) })
}
func testDirectCancellation(t *testing.T, service bool) {
	systemToolsOnly(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	p := domain.SandboxProfile{Driver: domain.SandboxDriverWindowsDirect, ProjectID: "p", ID: "windows-direct-p-win", DirectRunnerID: "win"}
	task := domain.RunnerTask{ID: "stop", Attempt: 1, RunID: "r", RunnerID: "win", Provider: "terminal", Workspace: "runs/r/workspace", NodeID: "n",
		Command: `$child = Start-Process powershell.exe -ArgumentList '-NoProfile -NonInteractive -Command Start-Sleep 25' -WindowStyle Hidden -PassThru
 Write-Output "tree $PID $($child.Id)"
 Start-Sleep 25`,
		Invocation: &domain.RunnerInvocation{DirectScriptLanguage: "powershell", RunID: "r", NodeID: "n"}, Sandbox: &domain.RunnerSandboxSpec{Profile: p}}
	var beats atomic.Int32
	var stop atomic.Bool
	handles := make(chan windows.Handle, 2)
	reports := make(chan CompleteRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/heartbeat":
			var hb HeartbeatRequest
			if json.NewDecoder(r.Body).Decode(&hb) != nil || hb.NativeSandboxAvailable || len(hb.Runtimes) != 1 || hb.Runtimes[0].Provider != "terminal" || !slices.Contains(hb.Runtimes[0].Capabilities, domain.WindowsDirectCapability) {
				t.Error("unexpected runtime report")
			}
			if beats.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		case runnerTaskClaimPath:
			var claim ClaimRequest
			if json.NewDecoder(r.Body).Decode(&claim) != nil || !slices.Equal(claim.AvailableRuntimes, []string{"terminal"}) {
				t.Error("claim was not terminal-only")
			}
			if claim.Preflight {
				json.NewEncoder(w).Encode(map[string]bool{"taskAvailable": true})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"task": task})
			return
		case "/runners/tasks/stop/events":
			var body struct{ Events []domain.RunnerTaskEvent }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			for _, event := range body.Events {
				if event.Type != "stdout" || !strings.HasPrefix(event.Data, "tree ") {
					continue
				}
				var parent, child uint32
				if _, err := fmt.Sscanf(event.Data, "tree %d %d", &parent, &child); err != nil {
					t.Error(err)
					return
				}
				for _, pid := range []uint32{parent, child} {
					h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
					if err != nil {
						t.Error(err)
						return
					}
					t.Cleanup(func() { windows.CloseHandle(h) })
					handles <- h
					if state, err := windows.WaitForSingleObject(h, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
						t.Errorf("PID %d not running", pid)
					}
				}
				stop.Store(true)
			}
		case "/runners/tasks/stop/control":
			if stop.Load() {
				json.NewEncoder(w).Encode(RenewResponse{DesiredState: domain.RunnerTaskDesiredCancel})
				return
			}
		case "/runners/tasks/stop/complete":
			var report CompleteRequest
			if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
				t.Error(err)
				return
			}
			reports <- report
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	d := &Daemon{cfg: Config{Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: filepath.Join(t.TempDir(), "现场 测试")}, state: daemonState{RunnerID: "win"}, client: NewClient(srv.URL), controls: map[string]chan string{}, pendingControls: map[string]string{}}
	defer d.closeAllRunSandboxes(t.Context())
	if service {
		worker := &testBackgroundWorker{ready: true}
		d.cfg.WindowsService = true
		d.cfg.BackgroundWorker = worker
		defer func() {
			if worker.calls.Load() != 1 {
				t.Errorf("worker calls=%d", worker.calls.Load())
			}
		}()
	}
	d.cfg.DisableAutoUpdate = true
	d.awaitingRunLimit.Store(true)
	d.refreshRuntimes(ctx)
	d.heartbeat(ctx)
	if d.claimCapacity() != 0 {
		t.Fatal("first heartbeat failed but capacity was released")
	}
	d.refreshRuntimes(ctx)
	d.heartbeat(ctx)
	if beats.Load() != 2 || d.claimCapacity() == 0 {
		t.Fatal("heartbeat did not recover")
	}
	leased, ok, err := d.claimTaskUncoordinated(ctx, d.availableProviders(), d.claimCapacity())
	if err != nil || !ok {
		t.Fatal("claim failed", err)
	}
	d.executeTask(ctx, *leased)
	if ctx.Err() != nil || len(handles) != 2 || len(reports) != 1 {
		t.Fatalf("cancel incomplete: handles=%d reports=%d err=%v", len(handles), len(reports), ctx.Err())
	}
	report := <-reports
	if report.Status != domain.RunnerTaskCanceled || report.ExitCode != nil || !strings.Contains(report.Result, "tree ") {
		t.Errorf("cancellation report %+v", report)
	}
	for range 2 {
		h := <-handles
		state, err := windows.WaitForSingleObject(h, 2000)
		if err != nil || state != windows.WAIT_OBJECT_0 {
			t.Errorf("process survived cancel: %d %v", state, err)
		}
	}
	t.Logf("HTTP 503 recovered; status=%s, exitCode=%v, parent and child stopped", report.Status, report.ExitCode)
}
