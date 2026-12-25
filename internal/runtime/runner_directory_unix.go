//go:build !windows

package runtime

import (
	"fmt"
	"os"
	"syscall"
)

func repositoryCacheParent() (string, error) {
	parent := fmt.Sprintf("/tmp/.loopforge-repository-cache-%d", os.Geteuid())
	if err := os.Mkdir(parent, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("repository cache directory must be private and owned by the running user")
	}
	return parent, nil
}

func ensureRunnerGitDir(dir string) error {
	if err := os.Mkdir(dir, 0o755); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("Git helper directory must be owned by the Runner: %s", dir)
	}
	return nil
}

func makePrivateDependencyCacheDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !privateDependencyCacheDirectory(info) {
		return fmt.Errorf("dependency cache must be a private, service-owned directory")
	}
	return nil
}

func privateDependencyCacheDirectory(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && info.IsDir() && info.Mode().Perm() == 0700
}
