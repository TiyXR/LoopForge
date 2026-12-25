package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// The same generated MXC profile must work through the production probe and
// an actual command. Use only the synthetic tracked files, never a real repo.
func TestWindowsCodexRoleMXC(t *testing.T) {
	for _, mode := range []string{"development", "review", "design", "glob-rejected"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := windowsProbeFixture(t)
			role, head, artifact := mode, checkoutBase, "change"
			if role == "review" {
				head, artifact = checkoutNext, "review"
			} else if role == "design" {
				artifact = "design"
			} else if mode == "glob-rejected" {
				role = "development"
			}
			f := newCheckoutFixture(t, role, artifact, head)
			file, other := checkoutFile, "suite/service/other.py"
			if mode == "development" {
				// The CLI treats [] in a write grant as a filesystem glob.
				// Use the other allowed file, narrowing the approved design.
				file, other = other, file
				inv := f.task.Invocation
				in := &inv.Inputs[0]
				design := strings.Replace(checkoutDesign, checkoutFile, file, 1)
				in.SHA256 = WorkspaceContentSHA(design)
				f.write(filepath.Join(f.base, f.task.Workspace, in.Path), design)
				binding, err := domain.FreezeWindowsCodexRole(f.task, role, roleRuleSource, inv.WindowsRole.Schema)
				if err != nil {
					t.Fatal(err)
				}
				inv.WindowsRole = &binding
			}
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			s.id, s.checkout = f.task.ID, &f.c
			if _, err := s.PrepareRole(NewExecutorRunner(), f.task, f.c.role); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
			defer stop()
			var globRejected bool
			err := s.checkIsolation(ctx, func(e domain.TelemetryEvent) {
				if e.Name == "process.stderr" && strings.Contains(e.Message, "filesystem glob path") {
					globRejected = true
				}
			})
			if mode == "glob-rejected" {
				if err == nil || !globRejected {
					t.Fatal("expected a rejected glob grant")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			quote := func(name string) string { return strings.ReplaceAll(name, "'", "''") }
			file, other = filepath.Join(f.root, file), filepath.Join(f.root, other)
			newFile := filepath.Join(f.c.ServicePath, "new.py")
			body := fmt.Sprintf(`$ErrorActionPreference='Stop'
if ((Get-Content -Raw -LiteralPath '%s') -ne 'sample') {exit 31}
try {Add-Content -LiteralPath '%s' -Value 'x';exit 32} catch [UnauthorizedAccessException] {}
try {Set-Content -LiteralPath '%s' -Value 'x';exit 33} catch [UnauthorizedAccessException] {}
try {Get-Content -LiteralPath '%s' -Raw | Out-Null;exit 34} catch [UnauthorizedAccessException] {}
try {Add-Content -LiteralPath '%s' -Encoding ASCII -NoNewline -Value 'x';exit 0} catch [UnauthorizedAccessException] {exit 5}`,
				quote(file), quote(other), quote(newFile), quote(filepath.Join(f.base, windowsCheckoutFile)), quote(file))
			cmd := s.cli(ctx, s.sandboxArgs(body)...)
			_, err = runCommand(cmd, nil)
			want, contents := 5, "sample"
			if role == "development" {
				want, contents = 0, "samplex"
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want || (err == nil) != (want == 0) {
				t.Fatalf("MXC permission check failed, wanted exit %d, got %v", want, err)
			}
			if _, err := os.Stat(newFile); !os.IsNotExist(err) {
				t.Fatal("unexpected new file")
			}
			for path, expected := range map[string]string{file: contents, other: "sample"} {
				if raw, err := os.ReadFile(path); err != nil || string(raw) != expected {
					t.Fatal("unexpected content")
				}
			}
		})
	}
}

func TestWindowsCodexHostTestMXC(t *testing.T) {
	python := os.Getenv("LOOPFORGE_TEST_WINDOWS_PYTHON")
	if !filepath.IsAbs(python) {
		t.Skip("requires an explicit Python installation for the no-model MXC test")
	}
	const report = `{"cases":[{"acceptanceId":"A","expected":"中文","actual":"中文","status":"PASS"}]}` + "\r\n"
	for _, tc := range []struct {
		name, head string
		code       int
	}{{"configured", checkoutBase, 0}, {"empty-configuration", checkoutNext, 19}} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := windowsProbeFixture(t)
			f := newCheckoutFixture(t, "test", "test-report", tc.head)
			f.owner.PythonBinary = python
			script := fmt.Sprintf(`from pathlib import Path
import sys
assert sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode
assert len(sys.argv)==3 and sys.argv[1]==%q
Path(sys.argv[2],"proof").write_text("ok")
try:
    Path(__file__).open("ab").close()
    sys.exit(61)
except PermissionError:
    pass
sys.stderr.write("private diagnostic\n")
sys.stdout.buffer.write(%q.encode("utf-8"))
sys.exit(%d)
`, f.owner.Configuration, report, tc.code)
			f.write(filepath.Join(f.root, f.owner.TestEntry), script)
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			s.id, s.checkout = f.task.ID, &f.c
			if _, err := s.PrepareRole(NewExecutorRunner(), f.task, f.c.role); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
			defer stop()
			if err := s.checkIsolation(ctx, nil); err != nil {
				t.Fatal(err)
			}
			modelArgs := slices.Clone(s.command.Argv)
			var events []domain.TelemetryEvent
			if err := s.runRoleTests(ctx, func(e domain.TelemetryEvent) { events = append(events, e) }); err != nil {
				t.Fatal(err)
			}
			ran := s.role.test
			if ran == nil || ran.Stdout != report || ran.SHA256 != WorkspaceContentSHA(report) ||
				ran.TaskID != f.task.ID || ran.CandidateSHA != tc.head || ran.ConfigurationDigest != f.c.configurationDigest() ||
				ran.ExitCode == nil || *ran.ExitCode != tc.code || ran.Passed([]string{"A"}) != (tc.code == 0) {
				t.Fatal("lost exact stdout, identity or exit")
			}
			raw, err := json.Marshal(events)
			if err != nil || len(events) != 2 || events[0].Name != "process.started" || events[1].Name != "process.finished" ||
				events[0].Attributes["windowsStage"] != "test" || events[1].Attributes["windowsStage"] != "test" ||
				events[1].Attributes["testSHA256"] != ran.SHA256 || events[1].Attributes["exitCode"] != tc.code ||
				strings.Contains(string(raw), "private") || strings.Contains(string(raw), "中文") || strings.Contains(string(raw), "test.py") {
				t.Fatal("test evidence mismatch or exposed diagnostics")
			}
			input, err := io.ReadAll(s.command.Stdin)
			if err != nil || !strings.Contains(string(input), ran.SHA256) || strings.Contains(string(input), "private diagnostic") {
				t.Fatal("wrong model handoff")
			}
			if proof, err := os.ReadFile(filepath.Join(s.home.Path(), "test-output", "proof")); err != nil || string(proof) != "ok" {
				t.Fatal("missing test output")
			}
			if !slices.Equal(modelArgs, s.command.Argv) || windowsProfile(s.role).name != "loopforge-test" {
				t.Fatal("test entry changed model permissions")
			}
			// The test role can read the service but has no direct access to
			// the entry's writable directory. Results travel through stdin.
			body := fmt.Sprintf(`$ErrorActionPreference='Stop'
Get-Content -LiteralPath '%s' -Raw | Out-Null
try {Get-Content -LiteralPath '%s' -Raw | Out-Null;exit 42} catch [UnauthorizedAccessException] {}
exit 0`, strings.ReplaceAll(f.c.TestEntry, "'", "''"), strings.ReplaceAll(filepath.Join(s.home.Path(), "test-output", "proof"), "'", "''"))
			if _, err := runCommand(s.cli(ctx, s.sandboxArgs(body)...), nil); err != nil {
				t.Fatal("model sandbox inherited test output access or lost service access")
			}
			s.outputs = &domain.RunnerTaskOutputs{WindowsTest: ran, Files: map[string]string{
				f.task.Invocation.GateResultPath: `{"decision":"pass","reason":"done"}`,
			}}
			err = s.FinishRole(ctx, f.task)
			if tc.code == 0 && err != nil || tc.code != 0 && !errors.Is(err, errWindowsTest) {
				t.Fatal("model pass overrode test result")
			}
		})
	}
}
