package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func serviceFixture(t *testing.T, url string) Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bind.once"), []byte("bind-fixture\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return Config{ServerURL: url, StatePath: filepath.Join(dir, "state.json")}
}

func TestServiceFirstBindRestartAndDisconnect(t *testing.T) {
	var registrations, beats, disconnects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("unexpected method")
		}
		if r.URL.Path != "/runners/register" && r.Header.Get("Authorization") != "Bearer fixture-session" {
			t.Error("missing session")
		}
		switch r.URL.Path {
		case "/runners/register":
			registrations.Add(1)
			var req RegisterRequest
			if r.Header.Get("X-Bootstrap-Token") != "bind-fixture" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Runtimes) > 0 {
				t.Error("unexpected registration")
			}
			fmt.Fprint(w, `{"runnerId":"fixture","sessionToken":"fixture-session"}`)
		case "/runners/heartbeat":
			beats.Add(1)
			fmt.Fprint(w, `{"expiresAt":"2099-01-01T00:00:00Z"}`)
		case "/runners/disconnect":
			disconnects.Add(1)
			w.WriteHeader(204)
		default:
			t.Error("unexpected task or control request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	cfg := serviceFixture(t, server.URL)
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		reported := false
		err := RunServicePresence(ctx, cfg, func(id string, online bool) error {
			reported = id == "fixture" && online
			cancel()
			return nil
		})
		cancel()
		if err != nil || !reported {
			t.Fatalf("presence failed %v", err)
		}
		for _, name := range []string{"bind.once", "bind.pending"} {
			if _, err := os.Stat(filepath.Join(filepath.Dir(cfg.StatePath), name)); !os.IsNotExist(err) {
				t.Fatal("material or pending marker left")
			}
		}
	}
	if registrations.Load() != 1 || beats.Load() != 2 || disconnects.Load() != 2 {
		t.Fatal("incorrect registration or lifecycle counts")
	}
}

func TestServiceUnconfirmedRegistrationNeverRetries(t *testing.T) {
	for _, failure := range []string{"server", "redirect", "lost", "storage"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			dir := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch failure {
				case "server":
					http.Error(w, "private fixture response", 500)
				case "redirect":
					http.Redirect(w, r, "/other", 302)
				case "lost":
					panic(http.ErrAbortHandler)
				case "storage":
					if err := os.Mkdir(filepath.Join(dir, "state.json"), 0700); err != nil {
						t.Error(err)
					}
					fmt.Fprint(w, `{"runnerId":"fixture","sessionToken":"fixture-session"}`)
				}
			}))
			defer server.Close()
			cfg := Config{ServerURL: server.URL, StatePath: filepath.Join(dir, "state.json")}
			for i := range 2 {
				if err := os.WriteFile(filepath.Join(dir, "bind.once"), []byte("bind-fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				err := RunServicePresence(t.Context(), cfg, nil)
				if err != ErrServiceUnknown && !(i == 1 && failure == "storage" && err == ErrServiceBinding) {
					t.Fatalf("unexpected result %v", err)
				}
			}
			if calls.Load() != 1 {
				t.Fatal("replayed registration")
			}
		})
	}
}

func TestServiceInvalidSavedStateAndRejectedSession(t *testing.T) {
	var beats atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/heartbeat":
			beats.Add(1)
		case "/runners/disconnect":
		default:
			t.Error("unexpected registration")
		}
		w.WriteHeader(401)
	}))
	defer server.Close()
	cfg := serviceFixture(t, server.URL)
	for _, state := range []string{"{", `{"runnerId":"id","sessionToken":"s","serverUrl":"other"}`,
		fmt.Sprintf(`{"runnerId":"id","sessionToken":"s","serverUrl":%q,"expiresAt":"2000-01-01T00:00:00Z"}`, server.URL),
		fmt.Sprintf(`{"runnerId":"id","sessionToken":"s","serverUrl":%q}`, server.URL)} {
		if err := os.WriteFile(cfg.StatePath, []byte(state), 0600); err != nil {
			t.Fatal(err)
		}
		if err := RunServicePresence(t.Context(), cfg, nil); !errors.Is(err, ErrServiceBinding) {
			t.Fatalf("unexpected result %v", err)
		}
	}
	if beats.Load() != 1 {
		t.Fatal("invalid state used")
	}
}

func TestServiceMissingMaterialAndOfflineHeartbeat(t *testing.T) {
	var registrations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/register":
			registrations.Add(1)
			fmt.Fprint(w, `{"runnerId":"fixture","sessionToken":"fixture-session"}`)
		case "/runners/heartbeat":
			w.WriteHeader(503)
		case "/runners/disconnect":
			w.WriteHeader(204)
		default:
			t.Error("unexpected call")
		}
	}))
	defer server.Close()
	cfg := Config{ServerURL: server.URL, StatePath: filepath.Join(t.TempDir(), "state.json")}
	t.Setenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN", "unused")
	if err := RunServicePresence(t.Context(), cfg, nil); err != ErrServiceBinding {
		t.Fatal("expected missing binding")
	}
	cfg = serviceFixture(t, server.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	offline := false
	err := RunServicePresence(ctx, cfg, func(id string, online bool) error {
		offline = id == "fixture" && !online
		cancel()
		return nil
	})
	if err != nil || !offline || registrations.Load() != 1 {
		t.Fatalf("offline report failed %v", err)
	}
}

func TestServiceHeartbeatRedirect(t *testing.T) {
	for _, status := range []int{302, 307, 304} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/runners/register":
					fmt.Fprint(w, `{"runnerId":"fixture","sessionToken":"fixture-session"}`)
				case "/runners/heartbeat":
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(status)
					fmt.Fprint(w, "{}")
				case "/runners/disconnect":
					w.WriteHeader(204)
				default:
					t.Error("unexpected redirect")
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			reported := false
			err := RunServicePresence(ctx, serviceFixture(t, server.URL), func(_ string, online bool) error {
				reported = true
				if online {
					t.Errorf("HTTP %d reported online", status)
				}
				cancel()
				return nil
			})
			if err != nil || !reported {
				t.Fatalf("heartbeat missing %v", err)
			}
		})
	}
}

func TestServiceReissueAfterRefusal(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/register":
			calls.Add(1)
			if r.Header.Get("X-Bootstrap-Token") != "bind-fresh" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="AgentFlow Runner"`)
				http.Error(w, "invalid or expired", 401)
				return
			}
			fmt.Fprint(w, `{"runnerId":"fixture","sessionToken":"fixture-session"}`)
		case "/runners/heartbeat":
			fmt.Fprint(w, "{}")
		case "/runners/disconnect":
			w.WriteHeader(204)
		default:
			t.Error("unexpected endpoint")
		}
	}))
	defer server.Close()
	cfg := serviceFixture(t, server.URL)
	dir := filepath.Dir(cfg.StatePath)
	for i, code := range []string{"bind-expired", "bind-replayed", "bind-fresh"} {
		if err := os.WriteFile(filepath.Join(dir, "bind.once"), []byte(code), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		online := false
		err := RunServicePresence(ctx, cfg, func(_ string, ok bool) error { online = ok; cancel(); return nil })
		cancel()
		if i < 2 && (err != ErrServiceBinding || online) {
			t.Errorf("refusal %d got %v, want binding required", i, err)
		}
		if i == 2 && (err != nil || !online) {
			t.Errorf("fresh binding failed: %v", err)
		}
		for _, name := range []string{"bind.once", "bind.pending"} {
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Errorf("attempt %d retained %s", i, name)
			}
		}
	}
	if calls.Load() != 3 {
		t.Errorf("got %d registration attempts, want 3", calls.Load())
	}
}

func TestServiceHeartbeatRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("real heartbeat interval")
	}
	var calls, beats atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/register":
			calls.Add(1)
			fmt.Fprint(w, `{"runnerId":"fixture","sessionToken":"fixture-session"}`)
		case "/runners/heartbeat":
			if beats.Add(1) == 1 {
				panic(http.ErrAbortHandler)
			}
			fmt.Fprint(w, "{}")
		case "/runners/disconnect":
			w.WriteHeader(204)
		case "/runners/connect":
			w.WriteHeader(404)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	var reports []bool
	err := RunServicePresence(ctx, serviceFixture(t, server.URL), func(id string, online bool) error {
		if id != "fixture" {
			t.Error("identity changed")
		}
		reports = append(reports, online)
		if len(reports) == 2 {
			cancel()
		}
		return nil
	})
	if err != nil || calls.Load() != 1 || len(reports) != 2 || reports[0] || !reports[1] {
		t.Fatalf("recovery reports=%v registrations=%d err=%v", reports, calls.Load(), err)
	}
}

func TestServiceDaemonWorker(t *testing.T) {
	systemToolsOnly(t)
	for _, mode := range []string{"normal", "cancel", "lost", "stop-unconfirmed", "ordinary-enabled", "system-disabled", "system-enabled", "system-nonzero", "system-cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			var calls, binds, claims, starts, disconnects atomic.Int32
			var capable atomic.Bool
			var systemCapable atomic.Bool
			system := strings.HasPrefix(mode, "system-")
			enabled := mode == "ordinary-enabled" || system && mode != "system-disabled"
			finished := make(chan CompleteRequest, 1)
			task := fixtureTask()
			task.Workspace = "runs/run/workspace"
			task.Command = "Write-Output 'worker-ok'"
			if system {
				task.Action = domain.RunnerTaskActionWindowsSystemScript
				task.LeaseOwner = task.RunnerID
				task.MaxAttempts = 1
				task.Command = "Write-Output 'controller-ok'"
				if mode == "system-nonzero" {
					task.Command += "; exit 23"
				}
			}
			if mode == "cancel" || mode == "lost" || mode == "system-cancel" {
				task.Command += "; Start-Sleep -Seconds 30"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/runners/register":
					binds.Add(1)
					fmt.Fprint(w, `{"runnerId":"target","sessionToken":"fixture-session"}`)
				case "/runners/heartbeat":
					var req HeartbeatRequest
					if json.NewDecoder(r.Body).Decode(&req) != nil {
						t.Error("heartbeat")
					}
					for _, rt := range req.Runtimes {
						if rt.Provider != "terminal" {
							t.Error("unexpected provider")
						}
						for _, cap := range rt.Capabilities {
							if cap == domain.WindowsSystemCapability {
								systemCapable.Store(true)
							}
							if cap == domain.WindowsDirectCapability {
								capable.Store(true)
							}
						}
					}
					fmt.Fprint(w, "{}")
				case "/runners/connect":
					w.WriteHeader(404)
				case runnerTaskClaimPath:
					var req ClaimRequest
					if json.NewDecoder(r.Body).Decode(&req) != nil || req.Capacity != 1 {
						t.Error("claim")
					}
					if claims.Load() != 0 {
						select {
						case <-r.Context().Done():
						case <-time.After(time.Second):
						}
						w.WriteHeader(204)
						return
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
				case "/runners/tasks/task/events", "/runners/tasks/task/lease/renew":
					fmt.Fprint(w, "{}")
				case "/runners/tasks/task/control":
					if mode == "cancel" || mode == "system-cancel" {
						fmt.Fprint(w, `{"desiredState":"cancel"}`)
					} else {
						fmt.Fprint(w, "{}")
					}
				case "/runners/tasks/task/complete":
					var result CompleteRequest
					if json.NewDecoder(r.Body).Decode(&result) != nil {
						t.Error("completion")
					}
					finished <- result
					fmt.Fprint(w, "{}")
				case "/runners/disconnect":
					disconnects.Add(1)
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			serviceCtx, stopService := context.WithCancel(ctx)
			defer stopService()
			release := make(chan struct{})
			received := make(chan time.Time, 1)
			defer close(release)
			drop := make(chan context.CancelFunc, 1)
			ep, stop := localFixture(t, false, testPeer, func(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
				calls.Add(1)
				if mode == "stop-unconfirmed" {
					stopService()
					<-ctx.Done()
					received <- time.Now()
					// Keep the pipe connected without acknowledging cancellation.
					<-release
					return CompleteRequest{}, ErrLocalUnknown
				}
				return RunBackgroundScript(ctx, task, func(ev domain.RunnerTaskEvent) error {
					if mode == "lost" {
						select {
						case disconnect := <-drop:
							disconnect()
						default:
						}
					}
					return emit(ev)
				})
			})
			drop <- stop
			waitLocal(t, ep, true)
			cfg := serviceFixture(t, srv.URL)
			cfg.DefaultWorkspaceRoot = t.TempDir()
			cfg.BackgroundWorker = ep
			cfg.SystemOperations = enabled
			cfg.ServiceChanges = ep.Changes()
			done := make(chan error, 1)
			go func() { done <- RunServicePresence(serviceCtx, cfg, nil) }()
			var result CompleteRequest
			select {
			case result = <-finished:
				if mode == "stop-unconfirmed" {
					select {
					case at := <-received:
						if time.Since(at) < 9*time.Second {
							t.Fatal("premature completion before pipe deadline")
						}
					default:
						t.Fatal("worker never received cancellation")
					}
				}
			case err := <-done:
				t.Fatalf("daemon stopped early %v", err)
			case <-ctx.Done():
				t.Fatal("completion timeout")
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			wantWorker, wantStart := int32(1), int32(1)
			if system {
				wantWorker = 0
			}
			if system && !enabled {
				wantStart = 0
			}
			if systemCapable.Load() != enabled {
				t.Errorf("windows-system-v1=%v want %v", systemCapable.Load(), enabled)
			}
			if calls.Load() != wantWorker || binds.Load() != 1 || claims.Load() != 1 || starts.Load() != wantStart || disconnects.Load() != 1 || !capable.Load() {
				t.Fatalf("worker=%d bind=%d claims=%d starts=%d disconnect=%d capability=%v result=%+v", calls.Load(), binds.Load(), claims.Load(), starts.Load(), disconnects.Load(), capable.Load(), result)
			}
			switch mode {
			case "system-disabled":
				if result.Status != "failed" || result.ExitCode != nil {
					t.Fatal(result)
				}
			case "system-enabled", "system-nonzero":
				wantStatus, wantCode := "success", 0
				if mode == "system-nonzero" {
					wantStatus, wantCode = "failed", 23
				}
				if result.Status != wantStatus || result.ExitCode == nil || *result.ExitCode != wantCode || !strings.Contains(result.Result, "controller-ok") {
					t.Fatalf("%+v", result)
				}
			case "normal", "ordinary-enabled":
				if result.Status != "success" || result.ExitCode == nil || *result.ExitCode != 0 || !strings.Contains(result.Result, "worker-ok") {
					t.Fatalf("%+v", result)
				}
			case "cancel", "system-cancel":
				if result.Status != "canceled" {
					t.Fatalf("%+v", result)
				}
			case "lost", "stop-unconfirmed":
				if result.Status != "failed" || result.ExitCode != nil || result.Outputs == nil || result.Outputs.RecoveryState != domain.RunRecoveryRetryDecision {
					t.Fatalf("%+v", result)
				}
			}
		})
	}
}
