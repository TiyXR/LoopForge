package runtime

import (
	"errors"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsTerminalDoesNotTakeOwnership(t *testing.T) {
	var pool TerminalPool
	release := func() { t.Error("failed open took the caller's lease") }
	req := domain.WorkspaceTerminalRequest{Operation: "open"}
	if _, err := pool.Handle(t.TempDir(), "run:1", req, release); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("local terminal: %v", err)
	}
	if _, err := pool.HandleSandboxWithGit(t.Context(), nil, "run:1", req, release, TerminalGitCredentials{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("sandbox terminal: %v", err)
	}
	if pool.Active() || pool.HasScope("run:1") || pool.HasRunScope("run") {
		t.Fatal("failed open left a session")
	}
}

func TestWindowsBrowserUnavailable(t *testing.T) {
	t.Setenv("AGENTFLOW_BROWSER", "always")
	if BrowserEnabled() {
		t.Fatal("Windows runner advertised a host browser")
	}
	if _, err := FindChromium(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("unexpected Chromium lookup: %v", err)
	}
}
