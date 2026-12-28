package gitwork

import (
	"context"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

type withoutConsoleKey struct{}

// WithoutConsole opts a desktop worker's Git operations out of console creation.
func WithoutConsole(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutConsoleKey{}, true)
}

func gitCommandContext(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	if ctx.Value(withoutConsoleKey{}) == true {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	}
	return cmd
}
