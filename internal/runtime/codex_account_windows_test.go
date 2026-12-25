package runtime

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestWindowsCodexDefaultProvider(t *testing.T) {
	s, _ := windowsProbeFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := s.cli(ctx, append(windowsCodexConfig(), "app-server", "--listen", "stdio://")...)
	if err := withWindowsAppServer(cmd, (*windowsAppServer).checkProvider); err != nil {
		t.Fatal(err)
	}
}

// Explicit operator-only verification. Never print an account response,
// full path, credential, raw event, or provider diagnostic.
func TestWindowsCodexOwnerDiscovery(t *testing.T) {
	if os.Getenv("LOOPFORGE_TEST_WINDOWS_OWNER_DISCOVERY") != "1" {
		t.Skip("requires explicit owner permission for read-only Codex discovery")
	}
	path, err := exec.LookPath("codex.exe")
	if err != nil {
		t.Fatal("Codex CLI unavailable")
	}
	c, err := DiscoverWindowsCodex(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Valid() {
		t.Fatal("invalid Codex catalog")
	}
	t.Logf("version=%s auth=chatgpt storage=file accountAlias=%s workspaceAlias=%s modelCount=%d", c.Version, c.Identity.AccountAlias, c.Identity.WorkspaceAlias, len(c.Models))
	for _, m := range c.Models {
		t.Logf("model=%s efforts=%v", m.ID, *m.DiscoveredReasoningEfforts)
	}
}

func TestWindowsCodexEmptyLogin(t *testing.T) {
	if os.Getenv("LOOPFORGE_TEST_WINDOWS_MXC") != "1" {
		t.Skip("requires local Codex 0.179.0 and MXC")
	}
	path, err := exec.LookPath("codex.exe")
	if err != nil {
		t.Fatal("Codex CLI unavailable")
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "synthetic")
	if c, err := DiscoverWindowsCodex(t.Context(), path); err != errWindowsProvider || c.Valid() {
		t.Fatal("key override not rejected")
	}
	t.Setenv("OPENAI_API_KEY", "")
	if c, err := DiscoverWindowsCodex(t.Context(), path); err != errWindowsLogin || c.Valid() {
		t.Fatalf("empty login must stop, got %v", err)
	}
}
