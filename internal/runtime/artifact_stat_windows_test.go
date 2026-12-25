package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsArtifactRewriteWithPreservedMtime(t *testing.T) {
	root := t.TempDir()
	const rel = "材料 A/库存.txt"
	path := filepath.Join(root, rel)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	modified := time.Unix(1680000000, 0)
	write := func(value string) os.FileInfo {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	first := write("入库=10")
	baseline, err := SnapshotArtifactOutputs(root, []string{rel})
	if err != nil {
		t.Fatal(err)
	}
	if !baseline.Unchanged(rel, first) {
		t.Fatal("unchanged output was marked fresh")
	}
	// A separate clock tick makes this a change-time test even on hosts with coarse timers.
	time.Sleep(30 * time.Millisecond)
	if baseline.Unchanged(rel, write("入库=20")) {
		t.Fatal("same-length rewrite with preserved modification time was missed")
	}
}
