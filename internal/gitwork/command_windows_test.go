package gitwork

import (
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDesktopGitConsoleFlags(t *testing.T) {
	dir := t.TempDir()
	ctx := WithoutConsole(t.Context())
	for _, cmd := range []*exec.Cmd{
		command(ctx, dir, nil, []string{"--version"}),
		gitCommandContext(ctx, "--version"),
	} {
		if attr := cmd.SysProcAttr; attr == nil || attr.CreationFlags != windows.CREATE_NO_WINDOW || attr.HideWindow || attr.Token != 0 {
			t.Fatalf("unexpected Git process attributes: %+v", attr)
		}
	}
	if gitCommandContext(t.Context(), "--version").SysProcAttr != nil {
		t.Fatal("non-desktop Git changed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	out, err := RunWorkspaceCommand(ctx, dir, WorkspaceCommand{Args: []string{"--version"}, StdoutOnly: true})
	if err != nil || !strings.HasPrefix(out, "git version ") {
		t.Fatalf("Git output %q, error %v", out, err)
	}
}
