package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// Only a completed process has an exit code. A launch error is a known
// failure, but has no process status to report.
func directProcessExit(err error) *int {
	code := 0
	if err != nil {
		var exited *exec.ExitError
		if !errors.As(err, &exited) || exited.ProcessState == nil || !exited.Exited() {
			return nil
		}
		code = exited.ExitCode()
	}
	return &code
}

// directScript uses structured arguments and the original source. Never feed
// commands prepared for a POSIX gate or a legacy task into a Windows shell.
func directScript(task domain.RunnerTask, workspace string) (runtime.CommandSpec, func(), error) {
	cmd := runtime.CommandSpec{Provider: "script", WindowsNewConsole: true}
	cleanup := func() {}
	inv := task.Invocation
	env := map[string]string{"AGENTFLOW_WORKSPACE": workspace, "AGENTFLOW_EXECUTION_SCOPE": domain.ExecutionScopeRun, "AGENTFLOW_WORK_BRANCHES": inv.DirectWorkBranches}
	switch inv.DirectScriptLanguage {
	case "powershell", "pwsh":
		// -Command works on Windows PowerShell without changing execution policy.
		// Keep all argument data out of the PowerShell parser, including
		// typographic quotes and newlines. Empty values remain empty strings.
		var code strings.Builder
		code.WriteString("[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)\n$ErrorActionPreference = 'Stop'\n$lfArgs = @(\n")
		for i, arg := range task.Args {
			key := fmt.Sprintf("AGENTFLOW_PS_ARG_%d", i)
			env[key] = arg
			code.WriteString("[string]$env:" + key + "\n")
		}
		code.WriteString(")\n& {\n" + task.Command + "\n} @lfArgs\nif (!$?) { if ($LASTEXITCODE) {exit $LASTEXITCODE}; exit 1 }")
		cmd.Argv = []string{inv.DirectScriptLanguage + ".exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", code.String()}
	case "python":
		binary, err := exec.LookPath("python.exe")
		if err != nil || strings.Contains(strings.ToLower(binary), `\microsoft\windowsapps\`) {
			return cmd, cleanup, fmt.Errorf("Python interpreter python.exe not installed on this runner")
		}
		cmd.Argv = append([]string{binary, "-X", "utf8", "-u", "-c", task.Command}, task.Args...)
	case "cmd":
		// Run the file directly so cmd reports its exit code without reading
		// %ERRORLEVEL%. Expand quoted data once, without CALL's second parse.
		var args []string
		for i, arg := range task.Args {
			if strings.ContainsAny(arg, "\x00\r\n\"%") {
				return cmd, cleanup, fmt.Errorf("batch argument contains a quote, percent sign, newline or NUL")
			}
			key := fmt.Sprintf("AGENTFLOW_BATCH_ARG_%d", i)
			env[key] = "\"" + arg + "\""
			args = append(args, "%"+key+"%")
		}
		f, err := os.CreateTemp(workspace, "lf-*.cmd")
		if err != nil {
			return cmd, cleanup, err
		}
		cleanup = func() { _ = os.Remove(f.Name()) }
		body := "@echo off\r\nchcp 65001 >nul || exit /b 1\r\n"

		_, err = f.WriteString(body + strings.ReplaceAll(strings.ReplaceAll(task.Command, "\r\n", "\n"), "\n", "\r\n") + "\r\n")
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			cleanup()
			return cmd, func() {}, err
		}
		cmd.Argv = append([]string{"cmd.exe", "/d", "/v:off", "/c", filepath.Base(f.Name())}, args...)
	default:
		return cmd, cleanup, fmt.Errorf("unsupported direct script language %q", inv.DirectScriptLanguage)
	}
	return runtime.WithCommandEnvironment(cmd, env), cleanup, nil
}
