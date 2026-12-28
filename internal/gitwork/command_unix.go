//go:build !windows

package gitwork

import (
	"context"
	"os/exec"
)

func gitCommandContext(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "git", args...)
}
