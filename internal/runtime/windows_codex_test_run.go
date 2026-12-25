package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
)

// The host runs the bound test entry in MXC before staging the CLI login.
// The configuration, including an empty string, is one literal argument.
func (s *WindowsCodex) runRoleTests(ctx context.Context, sink EventSink) error {
	c := s.checkout
	output := filepath.Join(s.home.Path(), "test-output")
	if err := os.Mkdir(output, 0700); err != nil {
		return errWindowsTest
	}
	profile := windowsPathProfile("loopforge-test-entry",
		[]string{s.workspace, c.ServicePath, filepath.Dir(c.PythonBinary), c.TestEntry}, []string{output})
	args := profile.sandbox(c.PythonBinary, "-I", "-S", "-B", c.TestEntry, c.Configuration, output)
	result, err := runWindowsTestCommand(ctx, s.cli(ctx, args...), sink)
	if err != nil {
		return err
	}
	result.TaskID, result.CandidateSHA, result.ConfigurationDigest = s.id, c.HeadSHA, c.configurationDigest()
	s.role.test = result
	report, err := json.Marshal(result)
	if err != nil {
		return errWindowsTest
	}
	const note = "\n\n本次宿主测试的实际结果。按验收编号核对 stdout 的 cases，逐字引用 expected 和 actual，commandOrJob 使用 command，exitCode 为整个进程的退出值。非零、失败、跳过、缺项或缺证不得通过。无需重复执行。\n"
	s.command.Stdin = io.MultiReader(s.command.Stdin, strings.NewReader(note+string(report)))
	return nil
}

func runWindowsTestCommand(ctx context.Context, cmd *exec.Cmd, sink EventSink) (*domain.WindowsTestExecution, error) {
	// processWriter joins stderr and normalizes line endings. Observe stdout
	// before that transformation so the host and platform hash the same bytes.
	var stdout strings.Builder
	var tooLarge, complete bool
	var pid int
	hash := sha256.New()
	result := &domain.WindowsTestExecution{Command: "python -I -S -B test-entry"}
	capture := CommandSpec{observeOutput: func(stream string, p []byte) {
		if stream != "process.stdout" {
			return
		}
		hash.Write(p)
		if len(p) > domain.MaxInlineRunnerArtifactBytes-stdout.Len() {
			tooLarge = true
		}
		if !tooLarge {
			stdout.Write(p)
		}
	}}
	_, err := runCommand(cmd, func(e domain.TelemetryEvent) {
		switch e.Name {
		case "process.started":
			pid, _ = e.Attributes["pid"].(int)
		case "process.finished":
			code, ok := e.Attributes["exitCode"].(int)
			complete = ok && code >= 0 && pid > 0 && e.Attributes["pid"] == pid && e.Attributes["outputIncomplete"] == false
			result.SHA256, result.ExitCode = hex.EncodeToString(hash.Sum(nil)), &code
			e.Attributes["testSHA256"] = result.SHA256
		default:
			return
		}
		if sink != nil {
			e.Message = e.Name
			e.Attributes["windowsStage"] = "test"
			sink(e)
		}
	}, capture)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// A nonzero exit with a complete report is diagnostic evidence. A pass
	// decision is checked separately against the unmodified host result.
	var exit *exec.ExitError
	result.Stdout = stdout.String()
	if err != nil && !errors.As(err, &exit) || !complete || tooLarge ||
		!utf8.ValidString(result.Stdout) || !json.Valid([]byte(result.Stdout)) {
		return nil, errWindowsTest
	}
	return result, nil
}
