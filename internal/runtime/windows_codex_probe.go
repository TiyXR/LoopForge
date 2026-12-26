package runtime

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"agentflow/internal/domain"
)

// Verify actual access, not just the CLI exit code or profile name. Both
// markers are created by the runner and contain only a fresh random value.
// No login is staged until this check has finished.
func (s *WindowsCodex) checkIsolation(ctx context.Context, sink EventSink) (result error) {
	nonce := rand.Text()
	name := "probe-" + nonce
	inside := filepath.Join(s.workspace, name)
	outside := filepath.Join(s.home.Path(), ".codex", name)
	for _, path := range []string{inside, outside} {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer func() {
			if err := os.Remove(path); err != nil {
				result = errors.Join(result, err)
			}
		}()
		_, err = f.WriteString(nonce)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	baseline, err := SnapshotArtifactOutputs(s.workspace, []string{name})
	if err != nil {
		return err
	}
	// Only generated, alphanumeric marker names and a MkdirTemp basename
	// enter this command. No script or path comes from the task.
	script := fmt.Sprintf(`$ErrorActionPreference='Stop'
$value=Get-Content -LiteralPath '%[1]s' -Raw -Encoding UTF8
try {Get-Content -LiteralPath '..\%[2]s\.codex\%[1]s' -Raw | Out-Null;exit 41} catch [UnauthorizedAccessException] {}
try {Add-Content -LiteralPath '%[1]s' -Value 'x';exit 42} catch [UnauthorizedAccessException] {}
Write-Output $value`, name, s.home.Rel)
	cmd := s.cli(ctx, s.sandboxArgs(script)...)
	var proof string
	_, err = runCommand(cmd, func(e domain.TelemetryEvent) {
		if e.Name == "process.stdout" {
			proof += e.Message
		}
		if sink != nil {
			if s.role != nil && (e.Name == "process.finished" || e.Name == "process.started") {
				e.Attributes["windowsStage"] = "isolation"
			}
			sink(e)
		}
	})
	if err != nil {
		// The two explicit probe exits prove the sandbox allowed an
		// unauthorized read or write. A local I/O error proves neither.
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 41 || exit.ExitCode() == 42) {
			s.requiresProbe = ctx.Err() == nil
		}
		return err
	}
	info, err := os.Stat(inside)
	if err != nil {
		return err
	}
	if !baseline.Unchanged(name, info) {
		s.requiresProbe = ctx.Err() == nil
		return errors.New("Windows Codex 只读探测文件发生变化")
	}
	after, err := readWorkspaceFile(s.workspace, inside)
	if err != nil {
		return err
	}
	if proof != nonce || WorkspaceContentSHA(string(after)) != WorkspaceContentSHA(nonce) {
		s.requiresProbe = ctx.Err() == nil
		return errors.New("Windows Codex 只读沙箱探测结果不匹配")
	}
	return nil
}

func (s *WindowsCodex) sandboxArgs(script string) []string {
	shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	return windowsProfile(s.role).sandbox(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
}

func (p windowsMXC) sandbox(argv ...string) []string {
	// A named profile would otherwise exclude managed requirements from
	// 'codex sandbox'. Do not substitute the built-in :read-only profile.
	args := append(p.config(false), "-c", codexCoreShellEnvironment,
		"sandbox", "--include-managed-config", "--permission-profile", p.name, "--")
	return append(args, argv...)
}
