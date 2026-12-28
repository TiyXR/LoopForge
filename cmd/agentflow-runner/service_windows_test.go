package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runner"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

type stopFixture struct {
	st     svc.Status
	result svc.Status
}

func (s *stopFixture) Query() (svc.Status, error) { return s.st, nil }
func (s *stopFixture) Control(cmd svc.Cmd) (svc.Status, error) {
	if cmd != svc.Stop {
		return svc.Status{}, windows.ERROR_INVALID_PARAMETER
	}
	s.st = s.result
	return svc.Status{State: svc.StopPending}, nil
}

func TestServiceStopResult(t *testing.T) {
	for _, tc := range []struct {
		name      string
		win, code uint32
		want      int
	}{
		{"normal", 0, 0, 0},
		{"timeout", uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR), 7, stopTimeout},
		{"registrationUnknown", uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR), 6, unknownBinding},
		{"win32", uint32(windows.ERROR_PROCESS_ABORTED), 0, scmFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stopFixture{st: svc.Status{State: svc.Running}, result: svc.Status{State: svc.Stopped, Win32ExitCode: tc.win, ServiceSpecificExitCode: tc.code}}
			if got := waitService(s, "stop", serviceConfig{}, 2*time.Second); got != tc.want {
				t.Fatalf("stop returned %d, want %d", got, tc.want)
			}
		})
	}
}

func TestServiceLoopbackSite(t *testing.T) {
	exe := `C:\Test Dir\runner.exe`
	args := []string{"-server", "", "-state", `C:\Control\state.json`, "-workspace", `D:\work space\`, "-auto-update=false", "-system-operations", "-desktop-user-sid", "S-1-5-21-1-2-3-1001"}
	for _, site := range []string{"http://127.0.0.1:18090", "http://127.0.0.1:19653", "http://127.0.0.1:1", "http://127.0.0.1:65535", "https://example.invalid:8443"} {
		args[1] = site
		cfg, ok := parseService(args)
		if !ok || cfg.ServerURL != site {
			t.Errorf("service rejected %s", site)
			continue
		}
		c := mgr.Config{SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED, ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic, ServiceStartName: serviceAccount, BinaryPathName: windows.ComposeCommandLine(append([]string{exe}, serviceArgs(cfg)...))}
		got, ok := installedConfig(c, exe)
		if !ok || got.ServerURL != site || !got.SystemOperations || !got.DisableAutoUpdate || got.desktopSID != args[len(args)-1] || got.DefaultWorkspaceRoot != args[5] {
			t.Errorf("SCM round trip failed for %s", site)
		}
	}
	for _, site := range []string{
		"http://example.invalid:18090", "http://127.0.0.2:18090", "http://localhost:18090", "http://[::1]:18090", "http://127.0.0.1.example.invalid:18090",
		"http://127.0.0.1", "http://127.0.0.1:", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://127.0.0.1:018090", "http://127.0.0.1:xyz",
		"http://127.0.0.1:18090/", "http://127.0.0.1:18090/path", "http://127.0.0.1:18090?", "http://127.0.0.1:18090#", "http://user@127.0.0.1:18090", "ws://127.0.0.1:18090",
	} {
		args[1] = site
		if _, ok := parseService(args); ok {
			t.Errorf("accepted %s", site)
		}
	}
}

func TestServiceConfigRoundTrip(t *testing.T) {
	args := []string{"-server", "https://example.invalid/", "-state", `C:\Test 目录\state.json`, "-workspace", `D:\work space\`, "-desktop-user-sid", "S-1-5-21-1-2-3-1001"}
	cfg, ok := parseService(args)
	if !ok || !cfg.DisableAutoUpdate || cfg.BootstrapToken != "" {
		t.Fatal("config")
	}
	exe := `C:\Test Dir\runner.exe`
	c := mgr.Config{SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED, ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic, ServiceStartName: serviceAccount, BinaryPathName: windows.ComposeCommandLine(append([]string{exe}, serviceArgs(cfg)...))}
	got, ok := installedConfig(c, exe)
	if !ok || got.StatePath != cfg.StatePath || got.DefaultWorkspaceRoot != cfg.DefaultWorkspaceRoot || got.desktopSID != cfg.desktopSID {
		t.Fatal("invalid round trip")
	}
	c.ServiceStartName = "LocalSystem"
	if _, ok := installedConfig(c, exe); ok {
		t.Fatal("wrong account")
	}
	c.ServiceStartName = serviceAccount
	dev, ok := parseService(append(args, "-desktop-codex-exe", testDesktopCodexExe))
	if !ok {
		t.Fatal("desktop executable rejected")
	}
	c.BinaryPathName = windows.ComposeCommandLine(append([]string{exe}, serviceArgs(dev)...))
	got, ok = installedConfig(c, exe)
	if !ok || got.desktopCodexExe != testDesktopCodexExe || got.desktopSID != cfg.desktopSID || got.SystemOperations {
		t.Fatal("desktop executable lost during SCM round trip")
	}
	for _, extra := range []string{"-auto-update=true", "-token=fixture", "-server=https://user@example.invalid", "-state=state.json", "-direct", "-terminal-only"} {
		if _, ok := parseService(append(args, extra)); ok {
			t.Fatal("unsupported flag accepted")
		}
	}
}

func TestServiceControlAndSingleInstance(t *testing.T) {
	name := fmt.Sprintf(`Local\RunnerTest-%d`, os.Getpid())
	for _, cmd := range []svc.Cmd{svc.Stop, svc.Shutdown} {
		requests := make(chan svc.ChangeRequest, 4)
		states := make(chan svc.Status, 8)
		done := make(chan uint32, 1)
		go func() {
			_, code := runHandler(requests, states, name, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
			done <- code
		}()
		expect := func(want svc.State) {
			t.Helper()
			select {
			case got := <-states:
				if got.State != want {
					t.Fatalf("got %v want %v", got.State, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing status")
			}
		}
		expect(svc.StartPending)
		expect(svc.Running)
		other := make(chan svc.Status, 4)
		if _, code := runHandler(nil, other, name, func(context.Context) error { t.Error("duplicate instance"); return nil }); code != scmFailure {
			t.Fatal("duplicate")
		}
		requests <- svc.ChangeRequest{Cmd: svc.Interrogate}
		expect(svc.Running)
		requests <- svc.ChangeRequest{Cmd: cmd}
		expect(svc.StopPending)
		select {
		case code := <-done:
			if code != 0 {
				t.Fatal(code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("stop timed out")
		}
	}
}

func TestServicePresenceFreshness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	pid := uint32(os.Getpid())
	start, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range []presence{{PID: pid, Started: start, ID: "fixture", Online: true, At: time.Now()}, {PID: pid, Started: start + 1, ID: "fixture", Online: true, At: time.Now()}, {PID: pid, Started: start, ID: "fixture", Online: true, At: time.Now().Add(-2 * time.Minute)}} {
		raw, _ := json.Marshal(p)
		if err := os.WriteFile(path+".presence", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if readPresence(path, pid).Online != (i == 0) {
			t.Fatal("stale status", i)
		}
	}
}

func TestServiceStopHandlerFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{{"registrationUnknown", unknownBinding}, {"timeout", stopTimeout}} {
		t.Run(tc.name, func(t *testing.T) {
			if testing.Short() && tc.want == stopTimeout {
				t.Skip("real handler timeout")
			}
			requests := make(chan svc.ChangeRequest, 1)
			requests <- svc.ChangeRequest{Cmd: svc.Stop}
			states := make(chan svc.Status, 3)
			release := make(chan struct{})
			defer close(release)
			specific, code := runHandlerWithin(requests, states, fmt.Sprintf(`Local\RunnerStopTest-%d`, os.Getpid()), workerStopBudget, func(ctx context.Context) error {
				<-ctx.Done()
				if tc.want == stopTimeout {
					<-release
					return ctx.Err()
				}
				return runner.ErrServiceUnknown
			})
			if !specific || int(code) != tc.want {
				t.Fatalf("handler specific=%v code=%d", specific, code)
			}
			s := &stopFixture{st: svc.Status{State: svc.Stopped, Win32ExitCode: uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR), ServiceSpecificExitCode: code}}
			if got := waitService(s, "stop", serviceConfig{}, time.Second); got != tc.want {
				t.Fatalf("stop returned %d", got)
			}
		})
	}
}

func TestServiceRoleSeparation(t *testing.T) {
	exe := `C:\Program Files\runner.exe`
	worker := mgr.Config{SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED, ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic, ServiceStartName: workerAccount, BinaryPathName: windows.ComposeCommandLine([]string{exe, "service", "worker"})}
	if workerAccount != `NT AUTHORITY\LocalService` || serviceAccount != `NT SERVICE\AgentFlowRunner` || !workerConfigOK(worker, exe) {
		t.Fatal("incorrect worker identity")
	}
	if _, ok := installedConfig(worker, exe); ok {
		t.Fatal("worker accepted as controller")
	}
	for _, arg := range []string{"-server", "-state", "-token", "-system-operations", "-terminal-only"} {
		bad := worker
		bad.BinaryPathName += " " + arg
		if workerConfigOK(bad, exe) || serviceCommand([]string{"worker", arg}) != badConfig {
			t.Fatalf("worker accepted %s", arg)
		}
	}
	worker.ServiceStartName = serviceAccount
	if workerConfigOK(worker, exe) {
		t.Fatal("controller identity on worker")
	}
	args := []string{"-server", "https://example.invalid", "-state", `C:\private\state.json`, "-workspace", `C:\work`}
	cfg, ok := parseService(args)
	if !ok || cfg.SystemOperations {
		t.Fatal("system operations must default off")
	}
	cfg, ok = parseService(append(args, "-system-operations"))
	if !ok || !cfg.SystemOperations {
		t.Fatal("explicit option lost")
	}
	worker.BinaryPathName = windows.ComposeCommandLine(append([]string{exe}, serviceArgs(cfg)...))
	if actual, valid := installedConfig(worker, exe); !valid || !actual.SystemOperations {
		t.Fatal("installed option lost")
	}
	worker.ServiceStartName = workerAccount
	if _, valid := installedConfig(worker, exe); valid {
		t.Fatal("worker account on control")
	}
}

func TestServiceWorkerInstance(t *testing.T) {
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	st := svc.Status{State: svc.Running, ProcessId: pid}
	for _, pair := range []struct {
		name string
		peer uint32
		seen int64
		want bool
	}{
		{"current", pid, started + 100, true}, {"restarted", pid + 1, started + 100, false}, {"reusedPID", pid, started - 100, false},
	} {
		var p presence
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"WorkerConnected":true,"WorkerReady":true,"WorkerPID":%d,"WorkerSeen":%d}`, pair.peer, pair.seen)), &p); err != nil {
			t.Fatal(err)
		}
		_, connected, ready := workerStatus(p, []serviceControl{&stopFixture{st: st}})
		if connected != pair.want || ready != pair.want {
			t.Errorf("%s connected=%t ready=%t want %t", pair.name, connected, ready, pair.want)
		}
	}
}

type sampledWorker struct {
	changes chan struct{}
	samples chan uint32
}

func (w sampledWorker) Changes() <-chan struct{} { return w.changes }
func (w sampledWorker) Snapshot() (uint32, int64, bool) {
	pid := <-w.samples
	return pid, time.Now().UnixNano(), pid != 0
}

func TestServicePipePresenceTransitions(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	path := filepath.Join(t.TempDir(), "state.json")
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	w := sampledWorker{make(chan struct{}, 1), make(chan uint32, 4)}
	w.samples <- pid
	done := make(chan error, 1)
	go func() {
		done <- publishPresence(ctx, path, presence{PID: pid, Started: started}, w, func(ctx context.Context, report func(string, bool) error) error {
			if err := report("sample", true); err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		})
	}()
	var beat time.Time
	for i, peer := range []uint32{pid, 0, pid} {
		if i != 0 {
			w.samples <- peer
			w.changes <- struct{}{}
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			p := readPresence(path, pid)
			if p.Online && p.ID == "sample" && p.WorkerPID == peer && p.WorkerConnected == (peer != 0) && p.WorkerReady == (peer != 0) {
				if i == 0 {
					beat = p.At
				} else if !beat.Equal(p.At) {
					t.Fatal("worker event refreshed heartbeat")
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("transition %d not published", i)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type gatedWorker struct{ resume chan struct{} }

func (w gatedWorker) Changes() <-chan struct{}        { <-w.resume; return nil }
func (w gatedWorker) Snapshot() (uint32, int64, bool) { return 0, 0, false }

func TestServiceStopDuringHeartbeatReport(t *testing.T) {
	for _, tc := range []struct {
		name string
		want uint32
	}{{"stopBeforeDelivery", 0}, {"writeFailure", scmFailure}} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/runners/heartbeat":
					fmt.Fprint(w, "{}")
				case "/runners/disconnect":
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Error("unexpected request")
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"runnerId":"fixture","sessionToken":"fixture-session","serverUrl":%q}`, server.URL)), 0600); err != nil {
				t.Fatal(err)
			}
			worker := gatedWorker{make(chan struct{})}
			if tc.want == scmFailure {
				if err := os.Mkdir(path+".presence", 0700); err != nil {
					t.Fatal(err)
				}
				close(worker.resume)
			}
			requests := make(chan svc.ChangeRequest, 1)
			states := make(chan svc.Status, 4)
			reported := make(chan struct{}, 1)
			specific, code := runHandler(requests, states, fmt.Sprintf(`Local\ReportStopTest-%d`, os.Getpid()), func(ctx context.Context) error {
				return publishPresence(ctx, path, presence{}, worker, func(ctx context.Context, report func(string, bool) error) error {
					if tc.want == 0 {
						defer close(worker.resume)
					}
					return runner.RunServicePresence(ctx, runner.Config{ServerURL: server.URL, StatePath: path}, func(id string, online bool) error {
						if !online || id != "fixture" {
							t.Error("missing successful heartbeat")
						}
						reported <- struct{}{}
						if tc.want == 0 {
							// Hold the writer outside select until Stop cancels this report.
							requests <- svc.ChangeRequest{Cmd: svc.Stop}
							<-ctx.Done()
						}
						return report(id, online)
					})
				})
			})
			if len(reported) != 1 || code != tc.want || specific != (tc.want != 0) {
				t.Fatalf("reports=%d specific=%v code=%d want %d", len(reported), specific, code, tc.want)
			}
		})
	}
}

func TestServiceExecutionReadiness(t *testing.T) {
	for _, tc := range []struct {
		action        string
		online, ready bool
		want          int
	}{
		{"status", true, false, 0}, {"ready", false, true, offline}, {"ready", true, false, workerUnavailable}, {"ready", true, true, 0},
	} {
		if got := readiness(tc.action, presence{Online: tc.online}, tc.ready); got != tc.want {
			t.Errorf("%+v got %d", tc, got)
		}
	}
	if serviceCommand([]string{"start", "-require-ready"}) != badConfig {
		t.Fatal("accepted status option on start")
	}
}

type stoppingWorker struct {
	requests chan svc.ChangeRequest
	mode     string
	release  chan struct{}
}

func (w stoppingWorker) Ready() bool { return true }
func (w stoppingWorker) Execute(ctx context.Context, _ domain.RunnerTask, _ func(domain.RunnerTaskEvent) error) (runner.CompleteRequest, error) {
	w.requests <- svc.ChangeRequest{Cmd: svc.Stop}
	<-ctx.Done()
	switch w.mode {
	case "confirmed":
		return runner.CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	case "unconfirmed":
		<-w.release
	}
	return runner.CompleteRequest{}, runner.ErrLocalUnknown
}

func TestServiceStopInFlight(t *testing.T) {
	for _, mode := range []string{"confirmed", "lost", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			if testing.Short() && mode == "unconfirmed" {
				t.Skip("native 12 second fallback")
			}
			w := stoppingWorker{make(chan svc.ChangeRequest, 1), mode, make(chan struct{})}
			defer close(w.release)
			completion := make(chan runner.CompleteRequest, 1)
			disconnected := make(chan bool, 1)
			task := domain.RunnerTask{ID: "task", Attempt: 1, RunnerID: "win", RunID: "r", NodeID: "n", Provider: "terminal", Command: "fixture", Workspace: "runs/r/workspace",
				Invocation: &domain.RunnerInvocation{RunID: "r", NodeID: "n", DirectScriptLanguage: "powershell"},
				Sandbox:    &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: domain.SandboxDriverWindowsDirect, ID: "windows-direct-p-win", ProjectID: "p", DirectRunnerID: "win"}}}
			srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/runners/connect":
					out.WriteHeader(404)
				case "/runners/tasks/claim":
					json.NewEncoder(out).Encode(map[string]any{"task": task})
				case "/runners/tasks/task/complete":
					var result runner.CompleteRequest
					if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
						t.Error(err)
					}
					completion <- result
					fmt.Fprint(out, "{}")
				case "/runners/disconnect":
					disconnected <- len(completion) == 1
					out.WriteHeader(204)
				default:
					fmt.Fprint(out, "{}")
				}
			}))
			defer srv.Close()
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"runnerId":"win","sessionToken":"fixture","serverUrl":%q}`, srv.URL)), 0600); err != nil {
				t.Fatal(err)
			}
			states := make(chan svc.Status, 4)
			done := make(chan struct{})
			specific, code := runHandler(w.requests, states, fmt.Sprintf(`Local\InFlight-%d`, os.Getpid()), func(ctx context.Context) error {
				defer close(done)
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				return runner.RunServicePresence(ctx, runner.Config{ServerURL: srv.URL, StatePath: path, DefaultWorkspaceRoot: filepath.Join(dir, "work"), BackgroundWorker: w}, nil)
			})
			if code != 0 || specific || len(completion) != 1 || len(disconnected) != 1 {
				t.Errorf("at handler return: code=%d completion=%d disconnect=%d", code, len(completion), len(disconnected))
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("daemon still running")
			}
			if len(disconnected) != 1 || !<-disconnected {
				t.Fatal("disconnect before completion")
			}
			result := <-completion
			if mode == "confirmed" {
				if result.Status != domain.RunnerTaskCanceled {
					t.Fatal(result.Status)
				}
			} else if result.Status != domain.RunnerTaskFailed || result.ExitCode != nil || result.Outputs == nil || result.Outputs.RecoveryState != domain.RunRecoveryRetryDecision {
				t.Fatalf("unknown result lost: %+v", result)
			}
		})
	}
}
