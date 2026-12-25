package runtime

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/filelock"
	"golang.org/x/sys/windows"
)

// Hold both locks in another process. No login files or identities are read.
func TestWindowsCodexLocks(t *testing.T) {
	const helper = "LOOPFORGE_LOCK_FIXTURE"
	if os.Getenv(helper) == "child" {
		for _, lock := range []struct {
			path string
			try  func(*os.File) error
		}{{os.Args[len(os.Args)-2], filelock.TryShared}, {os.Args[len(os.Args)-1], filelock.TryExclusive}} {
			f, err := os.OpenFile(lock.path, os.O_RDWR|os.O_CREATE, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := lock.try(f); err != nil {
				t.Fatal(err)
			}
		}
		_, _ = os.Stdout.WriteString("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	root := filepath.Join(t.TempDir(), "锁 目录")
	m := &Manager{root: root}
	state := &runnerLoginManager{stateDir: filepath.Join(root, "state")}
	source := runnerLoginSource{provider: "codex", path: filepath.Join(root, "fixture")}
	_, path, err := state.entry(source)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := m.acquireLock(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if err := unlockFile(lock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWindowsCodexLocks$", "--", m.lockPath("run"), path+".lock")
	child.Env = []string{helper + "=child"}
	child.Dir = root
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	prepareCommandProcess(child)
	cleanup, err := startCommandProcess(child)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	defer func() {
		if child.ProcessState == nil {
			cancel()
			_ = child.Wait()
		}
	}()
	var ready [5]byte
	if _, err := io.ReadFull(out, ready[:]); err != nil || string(ready[:]) != "ready" {
		t.Fatal("child failed to lock")
	}
	reader, err := os.OpenFile(m.lockPath("run"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := filelock.TryShared(reader); err != nil {
		t.Fatal(err)
	}
	if err := unlockFile(reader); err != nil {
		t.Fatal(err)
	}
	write := func(*runnerLoginEntry, string) (runnerLoginSnapshot, error) { return runnerLoginSnapshot{}, nil }
	for _, try := range []func(context.Context) error{
		func(ctx context.Context) error { _, err := m.acquireLock(ctx, "run"); return err },
		func(ctx context.Context) error { _, err := state.locked(ctx, source, write); return err },
	} {
		wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		err := try(wait)
		stop()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("lock was not held: %v", err)
		}
	}
	in.Close()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	lock, err = m.acquireLock(ctx, "run")
	if err != nil {
		t.Fatal(err)
	}
	if err := unlockFile(lock); err != nil {
		t.Fatal(err)
	}
	if _, err := state.locked(ctx, source, write); err != nil {
		t.Fatal(err)
	}
	t.Log("cross-process shared reader, exclusive conflicts, cancellation and reacquisition passed")
}

func TestWindowsCodexFileReplacement(t *testing.T) {
	const name = "材料 A/库存.txt"
	root := t.TempDir()
	path := filepath.Join(root, name)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	first, err := WriteWorkspaceFile(root, name, "入库=19", "missing")
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := SnapshotArtifactOutputs(root, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = WriteWorkspaceFile(root, name, "入库=20", first)
	windows.CloseHandle(h)
	if err == nil {
		t.Fatal("replacement succeeded despite denied delete sharing")
	}
	raw, err := readWorkspaceFile(root, path)
	if err != nil || WorkspaceContentSHA(string(raw)) != first {
		t.Fatal("failed replacement changed the original")
	}
	next, err := WriteWorkspaceFile(root, name, "入库=20", first)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || baseline.Unchanged(name, info) || first == next {
		t.Fatal("replacement not detected")
	}
	raw, err = readWorkspaceFile(root, path)
	if err != nil || WorkspaceContentSHA(string(raw)) != next {
		t.Fatal("replacement content mismatch")
	}
	t.Logf("locked replacement refused, original preserved; replacement after release detected, sha256 %s -> %s", first, next)
}
