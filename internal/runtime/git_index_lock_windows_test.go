package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsKeepsUnconfirmedGitIndexLock(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, status := range []string{"absent", "0", "1"} {
		t.Run("lsof-"+status, func(t *testing.T) {
			workspace, lock := agentIndexRepo(t)
			const marker = "unknown owner"
			if err := os.WriteFile(lock, []byte(marker), 0600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			t.Setenv("PATH", bin+";"+filepath.Dir(git))
			t.Setenv("PATHEXT", ".EXE;.CMD")
			if status != "absent" {
				if err := os.WriteFile(filepath.Join(bin, "lsof.cmd"), []byte("@exit /b "+status+"\r\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := exec.LookPath("lsof"); (err == nil) != (status != "absent") {
				t.Fatalf("unexpected lsof lookup: %v", err)
			}
			if _, confirmed, err := gitIndexLockInUse(t.Context(), lock); confirmed || !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("lock inspection: confirmed=%v err=%v", confirmed, err)
			}
			if err := clearLegacyProjectAgentGitIndex(t.Context(), workspace); err == nil || !strings.Contains(err.Error(), "cannot safely inspect index lock") {
				t.Errorf("expected unresolved lock conflict, got %v", err)
			}
			if got, err := os.ReadFile(lock); err != nil || string(got) != marker {
				t.Fatalf("unknown lock changed: %q, %v", got, err)
			}
		})
	}
}
