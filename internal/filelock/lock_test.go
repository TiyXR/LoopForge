package filelock

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSharedAndExclusiveLocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "任务 A.lock")
	open := func() *os.File {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	first, second, writer := open(), open(), open()
	for _, reader := range []*os.File{first, second} {
		if err := TryShared(reader); err != nil {
			t.Fatal(err)
		}
	}
	for _, reader := range []*os.File{first, second} {
		if err := TryExclusive(writer); !Contended(err) {
			t.Fatalf("writer should wait for all readers, got %v", err)
		}
		if err := Release(reader); err != nil {
			t.Fatal(err)
		}
	}
	if err := TryExclusive(writer); err != nil {
		t.Fatal(err)
	}
	if err := TryShared(first); !Contended(err) {
		t.Fatalf("reader should wait for writer, got %v", err)
	}
	if err := TryExclusive(second); !Contended(err) {
		t.Fatalf("another writer acquired the lock, got %v", err)
	}
	if err := Release(writer); err != nil {
		t.Fatal(err)
	}
	if err := TryExclusive(second); err != nil {
		t.Fatalf("cannot reacquire released lock: %v", err)
	}
}
