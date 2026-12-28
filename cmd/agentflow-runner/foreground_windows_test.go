package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runner"
)

func TestForegroundWindowsModes(t *testing.T) {
	// Run the actual foreground entry in a child so flag.Parse and log.Fatal
	// cannot affect the test binary or read the developer's saved session.
	if os.Getenv("RUNNER_TEST_FOREGROUND") == "1" {
		os.Args = append([]string{"agentflow-runner"}, os.Args[3:]...)
		main()
		return
	}
	reports := make(chan runner.RegisterRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request runner.RegisterRequest
		if r.URL.Path != "/runners/register" || json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Errorf("unexpected request %s", r.URL.Path)
		} else {
			reports <- request
		}
		http.Error(w, "test registration refused", http.StatusForbidden)
	}))
	defer server.Close()
	run := func(want string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		root := t.TempDir()
		flags := []string{"-test.run=^TestForegroundWindowsModes$", "--", "-server", server.URL, "-state", filepath.Join(root, "state.json"), "-workspace", filepath.Join(root, "现场 测试"), "-auto-update=false"}
		cmd := exec.CommandContext(ctx, os.Args[0], append(flags, args...)...)
		cmd.Dir = root
		sys := os.Getenv("SystemRoot")
		cmd.Env = []string{"RUNNER_TEST_FOREGROUND=1", "SystemRoot=" + sys, "PATH=" + filepath.Join(sys, "System32"), "TEMP=" + root, "TMP=" + root, "USERPROFILE=" + root}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), want) {
			t.Fatalf("args %v: %v %s", args, err, out)
		}
	}
	run("binding code is required")
	run("terminal-only requires direct", "-terminal-only")
	run("unexpected positional arguments", "direct", "-terminal-only")
	run("unexpected positional arguments", "-direct", "true", "-terminal-only")
	run("binding code is required", "-direct", "-terminal-only")
	run("test registration refused", "-direct", "-terminal-only", "-token", "synthetic")
	select {
	case report := <-reports:
		if report.OS != "windows" || report.NativeSandboxAvailable || len(report.Runtimes) != 1 || report.Runtimes[0].Provider != "terminal" || !slices.Contains(report.Runtimes[0].Capabilities, domain.WindowsDirectCapability) {
			t.Fatalf("unexpected foreground report %+v", report.Runtimes)
		}
	default:
		t.Fatal("missing registration")
	}
}
