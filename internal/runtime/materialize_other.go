//go:build !windows

package runtime

import "os"

func linkAgentView(target, path string) error { return os.Symlink(target, path) }
