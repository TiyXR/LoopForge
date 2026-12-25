package runtime

import (
	"errors"
	"fmt"
	"os"
)

// The personal Windows runner has no host Git cache, Git helpers or Docker cache.
// The caller already supports running without a repository cache.
func repositoryCacheParent() (string, error) {
	return "", fmt.Errorf("repository cache on Windows: %w", errors.ErrUnsupported)
}

func ensureRunnerGitDir(string) error {
	return fmt.Errorf("Git helpers on Windows: %w", errors.ErrUnsupported)
}

func makePrivateDependencyCacheDirectory(string) error {
	return fmt.Errorf("Docker dependency cache on Windows: %w", errors.ErrUnsupported)
}

func privateDependencyCacheDirectory(os.FileInfo) bool { return false }
