package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

type stoppedRole struct {
	cvRRunnerSandbox
	cancel context.CancelFunc
	exit   int
}

func (s *stoppedRole) Exec(ctx context.Context, _ runtime.CommandSpec, sink runtime.EventSink) (string, error) {
	s.cancel()
	if s.exit >= 0 {
		sink(domain.TelemetryEvent{Name: "process.finished", Attributes: map[string]any{"exitCode": s.exit}})
	}
	return "", ctx.Err()
}

type exitTransport struct{}

func (exitTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
}

func TestWindowsRevisionCanceledExit(t *testing.T) {
	d := &Daemon{client: NewClient("https://example.invalid")}
	d.client.http.Transport = exitTransport{}
	task := domain.RunnerTask{ID: "cancel", Invocation: &domain.RunnerInvocation{
		WindowsCodex: &domain.WindowsCodexSelection{RequirementID: "R"},
	}}
	for _, exit := range []int{1, 0, -1} {
		ctx, cancel := context.WithCancel(t.Context())
		got := d.executeSandboxProcess(ctx, task, &stoppedRole{cancel: cancel, exit: exit}, runtime.CommandSpec{})
		cancel()
		if got.status != domain.RunnerTaskCanceled || got.exitCode != exit {
			t.Fatalf("got %s exit %d, want cancelled exit %d", got.status, got.exitCode, exit)
		}
	}
}

func windowsBindCode(t *testing.T, server *httptest.Server, user domain.User) string {
	t.Helper()
	signed, err := auth.NewClientFromEnv().SignUser(&auth.User{ID: user.ID, LoginName: user.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/api/runners/bind-codes", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "agentflow_user", Value: signed})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", server.URL)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var bind struct{ Code string }
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&bind) != nil || bind.Code == "" {
		t.Fatalf("binding status %d", resp.StatusCode)
	}
	return bind.Code
}

func TestWindowsCodexBindReconnect(t *testing.T) {
	t.Setenv("AGENTFLOW_SESSION_SECRET", "synthetic-session-for-runner-test")
	server, s, _ := newDaemonTestServer(t)
	user, _ := s.User(1)
	root := t.TempDir()
	t.Setenv("PATH", root)
	if got := DetectRuntimes(t.Context(), nil); len(got) != 0 {
		t.Fatalf("empty installation advertised %d runtimes", len(got))
	}
	for _, name := range []string{"codex.exe", "claude.exe", "codex.cmd"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("non-executable inventory fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{ServerURL: server.URL, Name: "personal", StatePath: filepath.Join(root, "state.json"), DefaultWorkspaceRoot: filepath.Join(root, "workspace"),
		BootstrapToken: windowsBindCode(t, server, user), MaxConcurrency: 8, HeartbeatInterval: 50 * time.Millisecond}
	var id string
	for attempt := 0; attempt < 2; attempt++ {
		d, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		waitFor(t, 5*time.Second, "control socket", d.wsOnline.Load)
		connected := time.Now().UTC()
		waitFor(t, 5*time.Second, "heartbeat", func() bool {
			r, ok := s.Runner(d.runnerID())
			return ok && r.LastSeenAt != nil && r.LastSeenAt.After(connected) && r.Status == domain.RunnerStatusOnline
		})
		if attempt == 0 {
			id = d.runnerID()
		}
		r, ok := s.Runner(id)
		if !ok || id != d.runnerID() || len(s.Runners()) != 1 || r.OwnerUserID != user.ID || r.OS != "windows" || r.Arch != "amd64" ||
			r.RunnerVersion != domain.RunnerVersionWindowsParallel || r.NativeSandboxAvailable || r.WindowsCodexReady() || len(r.Runtimes) != 1 ||
			r.Runtimes[0].Provider != "codex" || r.Runtimes[0].BinaryPath != "codex.exe" || r.Runtimes[0].Status != domain.RuntimeStatusOffline ||
			!filepath.IsAbs(d.currentRuntimes()[0].BinaryPath) || len(d.availableProviders()) != 0 {
			t.Fatalf("invalid machine identity or discovered capabilities after connection %d", attempt)
		}
		if d.taskConcurrency() != 5 || r.RunLimit != 5 || r.MaxConcurrency != 5 {
			t.Fatal("Windows default must be five on initial registration and restart")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if r, ok := s.Runner(id); !ok || r.Status != domain.RunnerStatusOffline {
			t.Fatal("disconnect lost the machine or left it online")
		}
		cfg.BootstrapToken = ""
	}
}

// Use the real registration and heartbeat client. Only the local discovery
// result is synthetic. No CLI, login file or daemon service is needed.
func TestWindowsCodexBuildCatalog(t *testing.T) {
	t.Setenv("AGENTFLOW_SESSION_SECRET", "synthetic-session-for-runner-test")
	server, store, _ := newDaemonTestServer(t)
	user, _ := store.User(1)
	root := t.TempDir()
	t.Setenv("PATH", root)
	binary := filepath.Join(root, "codex.exe")
	if err := os.WriteFile(binary, []byte("inventory only"), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := New(Config{ServerURL: server.URL, StatePath: filepath.Join(root, "state.json"), DefaultWorkspaceRoot: root,
		BootstrapToken: windowsBindCode(t, server, user)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := d.ensureRegistered(ctx); err != nil {
		t.Fatal(err)
	}
	id := d.runnerID()
	if err := store.BeginWindowsCatalogProbe(id, user.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	catalog := domain.WindowsCodexCatalog{Version: domain.WindowsCodexVersion,
		Identity: domain.WindowsCodexIdentity{AccountAlias: strings.Repeat("a", 24), WorkspaceAlias: strings.Repeat("b", 24)},
		Models:   []domain.CLIModel{{ID: "local", DiscoveredReasoningEfforts: &[]string{"high"}}}}
	probe := func() domain.RunnerWorkspaceResponse {
		return d.probeWindowsCodex(ctx, func(_ context.Context, path string) (domain.WindowsCodexCatalog, error) {
			if path != binary {
				t.Fatal("discovery did not use the local installation")
			}
			return catalog, nil
		})
	}
	reply := probe()
	var discovered domain.WindowsCodexCatalog
	if reply.Status != 200 || json.Unmarshal(reply.Payload, &discovered) != nil || len(d.availableProviders()) != 1 {
		t.Fatal("local owner probe failed")
	}
	if err := store.FinishWindowsCatalogProbe(id, user.ID, "owner", discovered); err != nil {
		t.Fatal(err)
	}
	d.heartbeat(ctx)
	verified, _ := store.Runner(id)
	if !verified.WindowsCatalog().Valid() || verified.RunnerVersion != domain.RunnerVersionWindowsParallel ||
		verified.Runtimes[0].Capabilities[0] != domain.RuntimeCapabilityWindowsParallel || verified.Runtimes[0].BinaryPath != "codex.exe" {
		t.Fatal("runner and platform disagreed on the verified protocol")
	}
	atomic.StoreInt32(&d.running, 1)
	if response := probe(); response.Code != domain.WorkspaceErrorBusy || len(d.availableProviders()) != 1 {
		t.Fatal("busy probe withdrew verified login")
	}
	atomic.StoreInt32(&d.running, 0)
	catalog.Identity.WorkspaceAlias = strings.Repeat("c", 24)
	if probe().Status != 502 || len(d.availableProviders()) != 0 || d.currentRuntimes()[0].WindowsIdentity.Valid() {
		t.Fatal("changed identity remained claimable")
	}
	d.heartbeat(ctx)
	if lost, _ := store.Runner(id); lost.WindowsCodexReady() || len(lost.LoginModels) != 0 {
		t.Fatal("platform retained withdrawn login")
	}
	if probe().Status != 200 {
		t.Fatal("fresh discovery failed")
	}
	d.cfg.BootstrapToken = windowsBindCode(t, server, user)
	if err := d.reregister(ctx); err != nil {
		t.Fatal(err)
	}
	if rebound, _ := store.Runner(id); d.runnerID() != id || !rebound.CanProbeWindowsCodex() || rebound.WindowsCodexReady() || len(d.availableProviders()) != 0 {
		t.Fatal("renewal carried a verified login across sessions")
	}
}

// Exercise a stale/legacy server reply directly. The only outgoing request
// must be a failed completion, before Start, workspace creation or any CLI.
func TestWindowsCodexRejectBeforeStart(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var result CompleteRequest
		calls.Add(1)
		if r.URL.Path != "/runners/tasks/rejected/complete" || json.NewDecoder(r.Body).Decode(&result) != nil ||
			result.Status != domain.RunnerTaskFailed || result.Error != domain.WindowsCodexUnavailable {
			t.Errorf("unexpected runner call %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	root := t.TempDir()
	d, err := New(Config{ServerURL: server.URL, BootstrapToken: "fixture", StatePath: filepath.Join(root, "state.json"), DefaultWorkspaceRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	d.state.RunnerID = "bound"
	d.runtimes = []domain.RunnerRuntime{{Provider: "codex", Status: domain.RuntimeStatusOffline, AuthMode: domain.RuntimeAuthLocal}}
	d.running = 1
	d.executeTask(t.Context(), domain.RunnerTask{
		ID: "rejected", RunnerID: "bound", RunID: "test", Provider: "terminal", Command: "rejected-test-command", Workspace: "runs/test/workspace",
	})
	if calls.Load() != 1 || d.running != 0 {
		t.Fatal("unexpected request count or slot leak")
	}
	if _, err := os.Stat(filepath.Join(root, "runs", "test")); !os.IsNotExist(err) {
		t.Fatal("rejected work created a run directory")
	}
}
