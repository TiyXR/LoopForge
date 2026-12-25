package runtime

import (
	"errors"
	"os"
)

// gitIndexLockOwnerUID cannot prove Unix ownership on Windows; keep the lock.
func gitIndexLockOwnerUID(os.FileInfo) (uint32, bool) { return 0, false }

// The Windows runner does not inherit trust from linked worktrees.
func openCodexGitMetadata(string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
