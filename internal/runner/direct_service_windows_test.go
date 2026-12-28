package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"golang.org/x/sys/windows"
)

type testDesktopHost struct {
	BackgroundWorker
	online atomic.Bool
}

func (h *testDesktopHost) Ready() bool { return h.online.Load() && h.BackgroundWorker.Ready() }

func TestDesktopServiceWindow(t *testing.T) {
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		t.Fatal(err)
	}
	if session == 0 || windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires an interactive non-elevated Windows desktop")
	}
	systemToolsOnly(t)
	task := fixtureTask()
	task.Workspace, task.LeaseOwner, task.MaxAttempts = "runs/run/workspace", task.RunnerID, 1
	task.Provider = domain.WindowsDesktopProvider
	marker := fmt.Sprintf("daemon-%d", time.Now().UnixNano())
	task.Command, task.Args = desktopWindowScript, []string{marker, fmt.Sprint(session)}
	task.Invocation.CodexAPIKey = "omit"
	task.Invocation.ReportOutputs, task.Invocation.ArtifactTransfer = true, true
	task.Invocation.OutputFiles = []string{"window.png"}
	task.Invocation.FreshOutputFiles = task.Invocation.OutputFiles
	var calls, starts, claims, uploads atomic.Int32
	ep, _ := localFixture(t, true, desktopPeer(session), func(ctx context.Context, v domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		calls.Add(1)
		if v.Provider != task.Provider || v.Invocation == nil || v.Invocation.CodexAPIKey != "" || len(v.Invocation.OutputFiles) != 0 || v.Invocation.ResumeSessionID != "" {
			t.Error("desktop projection")
		}
		return RunDesktopTask(ctx, v, emit)
	})
	waitLocal(t, ep, true)
	host := &testDesktopHost{BackgroundWorker: ep}
	background := &testBackgroundWorker{ready: true}
	changes := make(chan struct{}, 1)
	finished := make(chan CompleteRequest, 1)
	var waiting, online atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/register":
			fmt.Fprint(w, `{"runnerId":"target","sessionToken":"fixture-session"}`)
		case "/runners/connect":
			w.WriteHeader(404)
		case "/runners/heartbeat":
			var req HeartbeatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			for _, rt := range req.Runtimes {
				if rt.Provider == task.Provider {
					if rt.Status == "offline" {
						waiting.Store(true)
					}
					if rt.Status == "online" {
						online.Store(true)
					}
				} else if rt.Provider != "terminal" {
					t.Error(rt.Provider)
				}
			}
			fmt.Fprint(w, "{}")
		case runnerTaskClaimPath:
			var req ClaimRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if !slices.Contains(req.AvailableRuntimes, "terminal") {
				t.Error("lost terminal")
			}
			if !host.online.Swap(true) {
				if !waiting.Load() || !req.Preflight || slices.Contains(req.AvailableRuntimes, task.Provider) {
					t.Error("claimed offline desktop")
				}
				changes <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
					t.Error("stale preflight")
				}
				return
			}
			if claims.Load() > 0 {
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
				}
				w.WriteHeader(204)
				return
			}
			if !online.Load() || !slices.Contains(req.AvailableRuntimes, task.Provider) {
				t.Error("missing desktop")
			}
			if req.Preflight {
				fmt.Fprint(w, `{"taskAvailable":true}`)
				return
			}
			claims.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"task": task})
		case "/runners/tasks/task/start":
			starts.Add(1)
			fmt.Fprint(w, "{}")
		case "/runners/tasks/task/output-file":
			uploads.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil || r.URL.Query().Get("path") != "window.png" {
				t.Error("upload")
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil || img.Bounds().Dx() != 96 || img.Bounds().Dy() != 48 {
				t.Error("window", err)
				w.WriteHeader(400)
				return
			}
			for x, want := range map[int][3]uint32{24: {12, 73, 141}, 72: {246, 164, 38}} {
				red, green, blue, _ := img.At(x, 24).RGBA()
				if [3]uint32{red >> 8, green >> 8, blue >> 8} != want {
					t.Error("window pixels")
				}
			}
			json.NewEncoder(w).Encode(domain.ArtifactBlob{ID: domain.RunnerOutputBlobID(task.ID, "window.png"), Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))})
		case "/runners/tasks/task/complete":
			var result CompleteRequest
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			finished <- result
			fmt.Fprint(w, "{}")
		case "/runners/disconnect":
			w.WriteHeader(204)
		default:
			fmt.Fprint(w, "{}")
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := serviceFixture(t, srv.URL)
	cfg.DefaultWorkspaceRoot = t.TempDir()
	cfg.BackgroundWorker, cfg.DesktopWorker, cfg.ServiceChanges = background, host, changes
	done := make(chan error, 1)
	go func() { done <- RunServicePresence(ctx, cfg, nil) }()
	select {
	case res := <-finished:
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || !strings.Contains(res.Result, marker) || res.Outputs == nil || len(res.Outputs.FileBlobs) != 1 || !slices.Equal(res.Outputs.FreshOutputFiles, task.Invocation.OutputFiles) {
			t.Fatalf("desktop completion %+v", res)
		}
		t.Logf("%s 96x48 verified png=%+v", strings.TrimSpace(res.Result), res.Outputs.FileBlobs["window.png"])
	case err := <-done:
		t.Fatal("early stop", err)
	}
	if claims.Load() != 1 || starts.Load() != 1 || uploads.Load() != 1 || calls.Load() != 1 || background.calls.Load() != 0 {
		t.Fatal("incorrect route or count")
	}
}

func TestDesktopServiceBoundaries(t *testing.T) {
	systemToolsOnly(t)
	var starts, uploads atomic.Int32
	host := &testDesktopHost{}
	bg := &testBackgroundWorker{ready: true}
	desk := &testBackgroundWorker{ready: true}
	host.BackgroundWorker = desk
	var withdraw atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/start") {
			starts.Add(1)
			if withdraw.Load() {
				host.online.Store(false)
			}
		}
		if strings.HasSuffix(r.URL.Path, "/output-file") {
			uploads.Add(1)
		}
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	d := &Daemon{cfg: Config{Direct: true, WindowsService: true, TerminalOnly: true, BackgroundWorker: bg, DefaultWorkspaceRoot: t.TempDir()}, state: daemonState{RunnerID: "target"}, client: NewClient(srv.URL)}
	d.refreshRuntimes(t.Context())
	task := fixtureTask()
	task.Provider, task.Workspace, task.LeaseOwner, task.MaxAttempts = domain.WindowsDesktopProvider, "runs/run/workspace", "target", 1
	task.Invocation.ReportOutputs, task.Invocation.ArtifactTransfer = true, true
	task.Invocation.OutputFiles = []string{"window.png"}
	task.Invocation.FreshOutputFiles = task.Invocation.OutputFiles
	reject := func(v domain.RunnerTask) {
		t.Helper()
		if got := d.dispatchBackground(t.Context(), v); got.Status != "failed" || got.ExitCode != nil || desk.calls.Load() != 0 || bg.calls.Load() != 0 {
			t.Fatal(got)
		}
	}
	if len(d.currentRuntimes()) != 1 {
		t.Fatal("unconfigured desktop advertised")
	}
	reject(task)
	d.cfg.DesktopWorker = host
	reject(task)
	host.online.Store(true)
	bad := task
	bad.Action = domain.RunnerTaskActionWindowsSystemScript
	reject(bad)
	bad = task
	bad.LeaseOwner = "other"
	reject(bad)
	task.Invocation.OutputFiles[0] = "../other.png"
	reject(task)
	task.Invocation.OutputFiles[0] = "window.png"
	if starts.Load() != 0 {
		t.Fatal("invalid route started")
	}
	withdraw.Store(true)
	reject(task)
	if starts.Load() != 1 {
		t.Fatal("missing start race")
	}
	withdraw.Store(false)
	host.online.Store(true)
	ws := d.taskWorkspace(task)
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "window.png"), []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	desk.execute = func(ctx context.Context, v domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		code := 0
		return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &code}, nil
	}
	got := d.dispatchBackground(t.Context(), task)
	if got.Outputs == nil || got.Outputs.FileErrors["window.png"] == "" || uploads.Load() != 0 || bg.calls.Load() != 0 {
		t.Fatal("stale desktop output", got)
	}
	desk.execute = func(ctx context.Context, v domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		return CompleteRequest{}, fmt.Errorf("lost desktop")
	}
	got = d.dispatchBackground(t.Context(), task)
	if got.Outputs == nil || got.Outputs.RecoveryState != domain.RunRecoveryRetryDecision || got.ExitCode != nil || uploads.Load() != 0 || desk.calls.Load() != 2 || bg.calls.Load() != 0 {
		t.Fatal("unexpected retry", got)
	}
}

func TestDesktopServiceBusyHeartbeat(t *testing.T) {
	systemToolsOnly(t)
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r := domain.Runner{ID: "target", Name: "win", OS: "windows", Status: domain.RunnerStatusOnline, RunnerVersion: Version()}
	must(store.PutRunner(r))
	queue := func(id string) {
		must(store.PutRunnerTask(domain.RunnerTask{ID: id, Provider: domain.WindowsDesktopProvider, RunnerID: r.ID}))
	}
	queue("waiting")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var calls, connections atomic.Int32
	// Pause the second handshake after the first connection has closed.
	// This exercises the rotation gap without depending on the retry delay.
	rotating, resume := make(chan struct{}), make(chan struct{})
	peer := func(pid uint32) bool {
		if connections.Add(1) == 2 {
			close(rotating)
			select {
			case <-resume:
			case <-ctx.Done():
				return false
			}
		}
		return testPeer(pid)
	}
	ep, stop := localFixture(t, false, peer, func(ctx context.Context, v domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return CompleteRequest{}, ctx.Err()
		}
		return RunBackgroundScript(ctx, v, emit)
	})
	waitLocal(t, ep, true)
	reports := make(chan HeartbeatRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/runners/heartbeat" {
			var req HeartbeatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			reports <- req
		}
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	desk := &testBackgroundWorker{}
	d := &Daemon{cfg: Config{WindowsService: true, Direct: true, BackgroundWorker: ep, DesktopWorker: desk, DefaultWorkspaceRoot: t.TempDir()}, state: daemonState{RunnerID: r.ID}, client: NewClient(srv.URL)}
	d.refreshRuntimes(ctx)
	beat := func() domain.Runner {
		t.Helper()
		d.heartbeat(ctx)
		select {
		case report := <-reports:
			now := time.Now()
			must(store.RunnerHeartbeat(r.ID, report, now, now.Add(time.Hour)))
			v, _ := store.Runner(r.ID)
			t.Logf("heartbeat=%s tasks=%d terminal=%v desktop=%s capacity=%d", report.Status, report.RunningTasks, v.SupportsWindowsDirect(), v.WindowsDesktopStatus(), d.claimCapacity())
			return v
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return domain.Runner{}
		}
	}
	if beat().WindowsDesktopStatus() != domain.RuntimeStatusOffline || d.claimCapacity() != 1 {
		t.Fatal("idle")
	}
	task := fixtureTask()
	task.Workspace, task.Command = "runs/run/workspace", "Write-Output 'ordinary'"
	d.running = 1
	done := make(chan CompleteRequest, 1)
	go func() { done <- d.dispatchBackground(ctx, task) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if ep.Ready() || !ep.Connected() || d.claimCapacity() != 0 {
		t.Fatal("not busy")
	}
	busy := beat()
	_, err = store.ExpireRunnerTasks(time.Now().Add(3 * time.Minute))
	must(err)
	v, _ := store.RunnerTask("waiting")
	close(release)
	result := <-done
	d.running = 0
	if result.Status != domain.RunnerTaskSuccess || !strings.Contains(result.Result, "ordinary") || calls.Load() != 1 {
		t.Fatal(result)
	}
	if !busy.SupportsWindowsDirect() || busy.WindowsDesktopStatus() != domain.RuntimeStatusOffline || v.Status != domain.RunnerTaskQueued || v.Attempt != 0 {
		t.Fatalf("waiting task=%s attempt=%d error=%s", v.Status, v.Attempt, v.Error)
	}
	select {
	case <-rotating:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if ep.Connected() || ep.Ready() || d.claimCapacity() != 0 || len(d.availableProviders()) != 0 {
		t.Fatal("disconnected worker accepted work")
	}
	gap := beat()
	_, err = store.ExpireRunnerTasks(time.Now().Add(3 * time.Minute))
	must(err)
	v, _ = store.RunnerTask("waiting")
	if gap.SupportsWindowsDirect() || gap.WindowsDesktopStatus() != domain.RuntimeStatusOffline || v.Status != domain.RunnerTaskQueued || v.Attempt != 0 {
		t.Fatalf("rotation task=%s attempt=%d error=%s", v.Status, v.Attempt, v.Error)
	}
	desk.ready = true
	if beat().WindowsDesktopStatus() != domain.RuntimeStatusOffline || d.claimCapacity() != 0 || len(d.availableProviders()) != 0 {
		t.Fatal("desktop alone enabled a claim")
	}
	if _, ok, err := store.ClaimRunnerTask(r.ID, []string{domain.WindowsDesktopProvider}, time.Now(), time.Minute); err != nil || ok {
		t.Fatal("stale desktop claim during pipe rotation", err)
	}
	close(resume)
	waitLocal(t, ep, true)
	if beat().WindowsDesktopStatus() != domain.RuntimeStatusOnline || d.claimCapacity() != 1 {
		t.Fatal("not restored")
	}
	claimed, ok, err := store.ClaimRunnerTask(r.ID, d.availableProviders(), time.Now(), time.Minute)
	must(err)
	if !ok || claimed.ID != "waiting" || claimed.Attempt != 1 {
		t.Fatal("desktop not claimed once")
	}
	queue("removed")
	d.cfg.DesktopWorker = nil
	if beat().WindowsDesktopStatus() != domain.RuntimeStatusDisabled {
		t.Fatal("not removed")
	}
	_, err = store.ExpireRunnerTasks(time.Now().Add(3 * time.Minute))
	must(err)
	if v, _ := store.RunnerTask("removed"); v.Status != domain.RunnerTaskFailed {
		t.Fatal("withdrawn desktop not expired")
	}
	stop()
	waitLocal(t, ep, false)
	if beat().SupportsWindowsDirect() || d.claimCapacity() != 0 {
		t.Fatal("idle disconnected worker")
	}
}
