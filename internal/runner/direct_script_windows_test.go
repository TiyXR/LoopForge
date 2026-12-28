package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWindowsDirectScript(t *testing.T) {
	python := os.Getenv("TEST_PYTHON_DIR")
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	t.Setenv("PATH", sys+";"+filepath.Join(sys, "WindowsPowerShell", "v1.0"))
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
	if missing.Status != domain.RunnerTaskFailed || !strings.Contains(missing.Error, "python.exe") {
		t.Fatal(missing)
	}
	if python != "" {
		t.Setenv("PATH", os.Getenv("PATH")+";"+python)
		check(run("python", "import sys; print('现场', sys.argv[1]);sys.exit(23)", "0.1.0.23 测试"), 23, "现场 0.1.0.23 测试")
	}
}
