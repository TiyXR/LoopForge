package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOnlyArtifactInputRejectsLinkedReplacementAndRemoval(t *testing.T) {
	workspace := t.TempDir()
	const rel = ".agentflow/inputs/design/notes.txt"
	if err := WriteArtifactInput(workspace, rel, "", strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(workspace, rel)
	outside := filepath.Join(t.TempDir(), "other.txt")
	if err := os.Link(target, outside); err != nil {
		t.Fatal(err)
	}
	if err := WriteArtifactInput(workspace, rel, "", strings.NewReader("replacement")); err == nil {
		t.Fatal("replaced an input with another hard link")
	}
	if err := RemoveArtifactInputs(workspace, []string{rel}); err == nil {
		t.Fatal("retired an input with another hard link")
	}
	for _, path := range []string{outside, target} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&0200 != 0 {
			t.Fatal("changed linked input attributes", path, err)
		}
		body, err := os.ReadFile(path)
		if err != nil || string(body) != "original" {
			t.Fatal("changed linked input content", path, err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil || len(entries) != 1 {
		t.Fatal("left a staged replacement behind", entries, err)
	}
}
