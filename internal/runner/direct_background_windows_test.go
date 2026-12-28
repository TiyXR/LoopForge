package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

type testBackgroundWorker struct {
	ready   bool
	calls   atomic.Int32
	execute func(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error)
}

func (w *testBackgroundWorker) Ready() bool { return w.ready }
func (w *testBackgroundWorker) Execute(ctx context.Context, t domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	w.calls.Add(1)
	if w.execute != nil {
		return w.execute(ctx, t, emit)
	}
	return RunBackgroundScript(ctx, t, emit)
}

func TestWindowsDirectBackground(t *testing.T) {
	systemToolsOnly(t)
	negative := -1
	if !validBackgroundResult(CompleteRequest{Status: domain.RunnerTaskFailed, ExitCode: &negative}) {
		t.Fatal("explicit negative exit was treated as unknown")
	}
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
	d := &Daemon{cfg: Config{WindowsService: true, Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: filepath.Join(t.TempDir(), "普通 后台")}, state: daemonState{RunnerID: "win"}, client: NewClient(srv.URL), controls: map[string]chan string{}, pendingControls: map[string]string{}}
	p := domain.SandboxProfile{Driver: domain.SandboxDriverWindowsDirect, ProjectID: "p", ID: "windows-direct-p-win", DirectRunnerID: "win", Description: "unused", Environment: map[string]string{"SAMPLE": "版本"}}
	task := domain.RunnerTask{ID: "bg", Attempt: 1, RunID: "r", RunnerID: "win", Provider: "terminal", Workspace: "runs/r/workspace", NodeID: "n", Command: "$env:SAMPLE; $args[0]; exit 23", Args: []string{"O’Brien 0.1.0.23"},
		Invocation: &domain.RunnerInvocation{DirectScriptLanguage: "powershell", RunID: "r", NodeID: "n", GitUserName: "unused", CodexAPIKey: "unused", GitHTTPUserID: 123}, Sandbox: &domain.RunnerSandboxSpec{Profile: p}}
	run := func(task domain.RunnerTask) CompleteRequest {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		d.running = 1
		d.executeTask(ctx, task)
		select {
		case report := <-reports:
			return report
		default:
			t.Fatal("no completion")
			return CompleteRequest{}
		}
	}
	d.refreshRuntimes(t.Context())
	if len(d.availableProviders()) != 0 || d.claimCapacity() != 0 {
		t.Fatal("advertised absent worker")
	}
	if r := run(task); r.Status != domain.RunnerTaskFailed || r.ExitCode != nil {
		t.Fatal(r)
	}
	worker := &testBackgroundWorker{}
	d.cfg.BackgroundWorker = worker
	if r := run(task); r.Status != domain.RunnerTaskFailed || worker.calls.Load() != 0 {
		t.Fatal(r)
	}
	for _, op := range []string{domain.RunnerWorkspaceOperationPrepare, domain.RunnerWorkspaceOperationTerminal, domain.RunnerWorkspaceOperationConversationCLI, domain.RunnerWorkspaceOperationLoginModels} {
		if r := d.readRunnerWorkspace(t.Context(), domain.RunnerWorkspaceRequest{Operation: op}); r.Status != 403 {
			t.Fatal(r)
		}
	}
	worker.ready = true
	d.cfg.MaxConcurrency = 4
	if len(d.availableProviders()) != 1 || d.claimCapacity() != 1 {
		t.Fatal("worker not available")
	}
	for _, change := range []func(*domain.RunnerTask){
		func(v *domain.RunnerTask) { v.Action = "windows_system_script" },
		func(v *domain.RunnerTask) { v.RunnerID = "other" },
		func(v *domain.RunnerTask) { v.Provider = "codex" },
		func(v *domain.RunnerTask) { v.Sandbox = nil },
		func(v *domain.RunnerTask) { v.ProjectCredentialIDs = []string{"x"} },
		func(v *domain.RunnerTask) { v.Invocation.Repository = &domain.RunnerRepository{} },
		func(v *domain.RunnerTask) { v.Invocation.OutputFiles = []string{"output"} },
	} {
		bad := task
		inv := *task.Invocation
		bad.Invocation = &inv
		change(&bad)
		if r := run(bad); r.Status != domain.RunnerTaskFailed || worker.calls.Load() != 0 {
			t.Fatal(r)
		}
	}
	worker.execute = func(_ context.Context, projected domain.RunnerTask, _ func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		data, _ := json.Marshal(projected)
		if strings.Contains(string(data), "unused") || projected.Invocation.GitHTTPUserID != 0 || projected.Workspace != d.taskWorkspace(task) || projected.Attempt != 1 {
			t.Error("incorrect worker projection")
		}
		return CompleteRequest{}, errors.New("connection lost")
	}
	if r := run(task); worker.calls.Load() != 1 || r.Status != domain.RunnerTaskFailed || r.ExitCode != nil || r.Outputs == nil || r.Outputs.RecoveryState != domain.RunRecoveryRetryDecision {
		t.Fatal(r)
	}
	if _, err := os.Stat(d.taskWorkspace(task)); !os.IsNotExist(err) {
		t.Fatal("controller prepared the workspace")
	}
	worker.execute = func(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		return CompleteRequest{Status: domain.RunnerTaskSuccess}, nil
	}
	if r := run(task); worker.calls.Load() != 2 || r.Status != domain.RunnerTaskFailed || r.ExitCode != nil || r.Outputs == nil || r.Outputs.RecoveryState != domain.RunRecoveryRetryDecision {
		t.Fatal(r)
	}
	worker.execute = nil
	if r := run(task); r.Status != domain.RunnerTaskFailed || r.ExitCode == nil || *r.ExitCode != 23 || r.Result != "版本\nO’Brien 0.1.0.23\n" {
		t.Fatal(r)
	}
	task.Command = "'现场 0.1.0.23'"
	if r := run(task); r.Status != domain.RunnerTaskSuccess || r.ExitCode == nil || *r.ExitCode != 0 || r.Result != "现场 0.1.0.23\n" {
		t.Fatal(r)
	}
	task.Invocation.DirectScriptLanguage = "python"
	task.Command = "print('no')"
	checkMissingInterpreter(t, run(task), "python.exe")
	task.Invocation.DirectScriptLanguage = "pwsh"
	task.Command = "exit 0"
	checkMissingInterpreter(t, run(task), "pwsh.exe")
	task.Invocation.DirectScriptLanguage = "cmd"
	task.Command = "echo negative\nexit /b -1"
	task.Args = nil
	if r := run(task); r.Status != domain.RunnerTaskFailed || r.ExitCode == nil || *r.ExitCode != windowsNegativeOne() || !strings.Contains(r.Result, "negative") {
		t.Fatal(r)
	}
	worker.ready = false
	if len(d.currentRuntimes()) != 0 || d.claimCapacity() != 0 || worker.calls.Load() != 7 {
		t.Fatal("stale readiness or duplicate execution")
	}
}

func TestSystemScriptBoundaries(t *testing.T) {
	w := &testBackgroundWorker{ready: true}
	d := &Daemon{cfg: Config{WindowsService: true, Direct: true, TerminalOnly: true, SystemOperations: true, BackgroundWorker: w, DefaultWorkspaceRoot: t.TempDir()}, state: daemonState{RunnerID: "target"}}
	var started atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/start") {
			started.Add(1)
			d.mu.Lock()
			d.runtimes = nil
			d.mu.Unlock()
		}
		fmt.Fprint(out, "{}")
	}))
	defer srv.Close()
	d.client = NewClient(srv.URL)
	d.refreshRuntimes(t.Context())
	if !d.systemReady() {
		t.Fatal("missing system runtime")
	}
	task := domain.RunnerTask{ID: "task", RunID: "run", NodeID: "node", Attempt: 1, Provider: "terminal", Workspace: filepath.Join(t.TempDir(), "runs", "run", "workspace"), RunnerID: "target",
		Sandbox:    &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: "windows-direct-p-target", ProjectID: "p", DirectRunnerID: "target", Driver: domain.SandboxDriverWindowsDirect}},
		Invocation: &domain.RunnerInvocation{RunID: "run", NodeID: "node", DirectScriptLanguage: "powershell"}}
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.MaxAttempts = 1
	task.LeaseOwner = "target"
	task.Command = "Write-Output 'not expected'"
	if _, err := ProjectBackgroundTask(task); err == nil {
		t.Fatal("worker projection accepted system")
	}
	for _, desktop := range []bool{false, true} {
		if _, err := localTask(task, desktop); err == nil {
			t.Fatal("system task accepted by local pipe")
		}
	}
	if r, err := RunBackgroundScript(t.Context(), task, nil); err != nil || r.Status != "failed" || r.ExitCode != nil {
		t.Fatal("worker ran system script")
	}
	task.Workspace = "runs/run/workspace"
	reject := func(t *testing.T, v domain.RunnerTask) {
		t.Helper()
		got := d.dispatchBackground(t.Context(), v)
		if got.Status != "failed" || got.ExitCode != nil || w.calls.Load() != 0 || started.Load() != 0 {
			t.Fatalf("unexpected execution: %+v", got)
		}
	}
	for name, change := range map[string]func(*domain.RunnerTask){
		"wrong-machine":    func(v *domain.RunnerTask) { v.RunnerID = "other" },
		"wrong-lease":      func(v *domain.RunnerTask) { v.LeaseOwner = "other" },
		"retry":            func(v *domain.RunnerTask) { v.MaxAttempts = 2 },
		"repeat":           func(v *domain.RunnerTask) { v.Attempt = 2 },
		"workspace":        func(v *domain.RunnerTask) { v.Workspace = "runs/other/workspace" },
		"stale-invocation": func(v *domain.RunnerTask) { v.Invocation.NodeID = "different" },
		"credentials":      func(v *domain.RunnerTask) { v.ProjectCredentialIDs = []string{"fixture"} },
		"AI":               func(v *domain.RunnerTask) { v.Provider = "codex" },
		"desktop":          func(v *domain.RunnerTask) { v.Provider = "windows-desktop" },
		"unknown":          func(v *domain.RunnerTask) { v.Action = "other" },
	} {
		t.Run(name, func(t *testing.T) { v := task; inv := *task.Invocation; v.Invocation = &inv; change(&v); reject(t, v) })
	}
	w.ready = false
	reject(t, task)
	ordinary := task
	ordinary.Action = ""
	reject(t, ordinary)
	w.ready = true
	d.cfg.SystemOperations = false
	reject(t, task)
	d.refreshRuntimes(t.Context())
	d.cfg.SystemOperations = true
	reject(t, task) // switch alone without current advertised capability
	d.cfg.WindowsService = false
	d.refreshRuntimes(t.Context())
	if d.systemReady() {
		t.Fatal("foreground offered system")
	}
	reject(t, task)
	d.cfg.WindowsService = true
	d.refreshRuntimes(t.Context())
	got := d.dispatchBackground(t.Context(), task)
	if started.Load() != 1 || got.Status != "failed" || got.ExitCode != nil || w.calls.Load() != 0 || !strings.Contains(got.Error, "capability unavailable") {
		t.Fatalf("capability withdrawn at start: %+v", got)
	}
}
