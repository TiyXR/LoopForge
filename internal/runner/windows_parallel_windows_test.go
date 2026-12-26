package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

type windowsTestTransport func(*http.Request) (*http.Response, error)

func (f windowsTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// Run the real claim loop through workspace creation, material verification,
// private HOME setup and command preparation. The Start barrier denies every
// launch before any CLI process, account lookup or model call can occur.
func TestWindowsParallelExecutionStarts(t *testing.T) {
	root := t.TempDir()
	material := filepath.Join(root, "materials", "材料 A", "库存.txt")
	if err := os.MkdirAll(filepath.Dir(material), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(material, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := New(Config{ServerURL: "https://example.invalid", BootstrapToken: "fixture",
		DefaultWorkspaceRoot: root, StatePath: filepath.Join(root, "state.json")})
	if err != nil {
		t.Fatal(err)
	}
	d.state.RunnerID = "pc"
	selecting := boundWindowsTask("pc", "1").Invocation.WindowsCodex
	catalog := domain.WindowsCodexCatalog{Identity: selecting.Identity, Version: domain.WindowsCodexVersion,
		Models: []domain.CLIModel{{ID: selecting.Model, DiscoveredReasoningEfforts: &[]string{selecting.Effort}}}}
	d.runtimes = []domain.RunnerRuntime{catalog.RuntimeForRunner(filepath.Join(root, "codex.exe"), Version())}
	var claims atomic.Int32
	starts, finishes := make(chan string, 6), make(chan string, 6)
	release := make(chan struct{})
	d.client.http.Transport = windowsTestTransport(func(req *http.Request) (*http.Response, error) {
		path := req.URL.Path
		id, _, _ := strings.Cut(strings.TrimPrefix(path, "/runners/tasks/"), "/")
		resp := &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}
		switch {
		case path == runnerTaskClaimPath:
			var input ClaimRequest
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				return nil, err
			}
			if claims.Load() >= 6 {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			payload := map[string]any{"taskAvailable": true}
			if !input.Preflight {
				payload["task"] = boundWindowsTask("pc", fmt.Sprint(claims.Add(1)))
			}
			data, _ := json.Marshal(payload)
			resp.StatusCode, resp.Body = 200, io.NopCloser(strings.NewReader(string(data)))
		case strings.HasSuffix(path, "/start"):
			starts <- id
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-release:
				resp.StatusCode = http.StatusConflict
			}
		case strings.HasSuffix(path, "/complete"):
			var finished CompleteRequest
			if err := json.NewDecoder(req.Body).Decode(&finished); err != nil {
				return nil, err
			}
			finishes <- finished.Status
		case !strings.HasSuffix(path, "/lease/renew"):
			t.Errorf("unexpected task request %s", path)
		}
		return resp, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan error, 1)
	go func() { done <- d.claimLoop(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		drain, stop := context.WithTimeout(t.Context(), 3*time.Second)
		defer stop()
		if err := d.waitForTasks(drain); err != nil {
			t.Error(err)
		}
		homes, err := filepath.Glob(filepath.Join(root, "runs", "*", ".codex-home-*"))
		if err != nil || len(homes) != 0 {
			t.Error("shutdown left a private HOME behind")
		}
	}()
	wait := func(events <-chan string) string {
		t.Helper()
		select {
		case event := <-events:
			return event
		case <-ctx.Done():
			t.Fatal("timed out waiting for Windows tasks")
			return ""
		}
	}
	started := map[string]bool{}
	for range 5 {
		started[wait(starts)] = true
	}
	homes, err := filepath.Glob(filepath.Join(root, "runs", "*", ".codex-home-*"))
	if err != nil || len(homes) != 5 || len(started) != 5 || !started["rt-1"] || started["rt-6"] ||
		claims.Load() != 5 || d.claimCapacity() != 0 {
		t.Fatalf("starts=%v homes=%d claims=%d", started, len(homes), claims.Load())
	}
	if got := d.probeWindowsCodex(ctx, runtime.DiscoverWindowsCodex); got.Code != domain.WorkspaceErrorBusy {
		t.Fatal("owner probe entered during a task")
	}
	expired, stop := context.WithCancel(ctx)
	stop()
	if err := d.waitForTasks(expired); err != context.Canceled {
		t.Fatalf("shutdown treated blocked tasks as completed: %v", err)
	}
	low, unlimited := 2, 0
	d.applyRunLimit(&low)
	d.signalTaskControl("rt-1", domain.RunnerTaskDesiredCancel)
	if wait(finishes) != domain.RunnerTaskCanceled {
		t.Fatal("task cancellation did not reach its invocation")
	}
	release <- struct{}{}
	if wait(finishes) != domain.RunnerTaskFailed || claims.Load() != 5 || len(d.availableProviders()) != 1 {
		t.Fatal("ordinary failure revoked the account or lowered limit admitted another task")
	}
	d.applyRunLimit(&unlimited)
	if wait(starts) != "rt-6" {
		t.Fatal("sixth task did not start after the limit increased")
	}
	close(release)
	for range 4 {
		if wait(finishes) != domain.RunnerTaskFailed {
			t.Fatal("one cancellation affected other tasks")
		}
	}
}
