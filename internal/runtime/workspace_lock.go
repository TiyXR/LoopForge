package runtime

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"agentflow/internal/filelock"
)

const sandboxLockDir = ".locks"

func (m *Manager) lockPath(id string) string {
	return filepath.Join(m.root, sandboxLockDir, safeID(id)+".lock")
}

func (m *Manager) acquireLock(ctx context.Context, id string) (*os.File, error) {
	return m.acquireWorkspaceLock(ctx, id, filelock.TryExclusive)
}

func (m *Manager) acquireWorkspaceLock(ctx context.Context, id string, tryLock func(*os.File) error) (*os.File, error) {
	if err := os.MkdirAll(filepath.Join(m.root, sandboxLockDir), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(m.lockPath(id), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(ctx, f, tryLock); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func flockExclusive(ctx context.Context, f *os.File) error {
	return flock(ctx, f, filelock.TryExclusive)
}

func flock(ctx context.Context, f *os.File, tryLock func(*os.File) error) error {
	for {
		err := tryLock(f)
		if err == nil {
			return nil
		}
		if !filelock.Contended(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func unlockFile(f *os.File) error {
	if f == nil {
		return nil
	}
	_ = filelock.Release(f)
	return f.Close()
}

func (m *Manager) workspaceInUse(name string) bool {
	if m == nil || name == "" || name == sandboxLockDir {
		return false
	}
	path := m.lockPath(name)
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	err = filelock.TryExclusive(f)
	if err != nil {
		return true
	}
	_ = filelock.Release(f)
	return false
}
