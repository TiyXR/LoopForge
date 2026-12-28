package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

const testDesktopCodexExe = `C:\合成 & Tools\Codex CLI\codex.exe`

func TestServiceDesktopInstallOrder(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	valid := user.User.Sid.String()
	cfg := serviceConfig{desktopSID: valid, desktopCodexExe: testDesktopCodexExe}
	var creates, registrations int
	create := func() int {
		creates++
		return 0
	}
	register := func(_ context.Context, sid, codexExe string) error {
		registrations++
		if sid != valid || codexExe != testDesktopCodexExe || creates != 1 {
			return desktop.ErrUser
		}
		return nil
	}
	for _, sid := range []string{"S-1-5-18", "S-1-5-19", "S-1-5-20", "S-1-5-32-545"} {
		if code := installServices(serviceConfig{desktopSID: sid}, create, register); code != badConfig || creates != 0 || registrations != 0 {
			t.Errorf("%s code=%d SCM writes=%d registrations=%d", sid, code, creates, registrations)
		}
	}
	if code := installServices(cfg, create, register); code != 0 || creates != 1 || registrations != 1 {
		t.Fatalf("corrected installation code=%d writes=%d registrations=%d", code, creates, registrations)
	}
	if code := installServices(serviceConfig{}, create, register); code != 0 || creates != 2 || registrations != 1 {
		t.Fatal("background-only install")
	}
	if code := installServices(cfg, func() int { return scmFailure }, register); code != scmFailure || registrations != 1 {
		t.Fatal("scheduled after service creation failure")
	}
}

func TestServiceDesktopConfig(t *testing.T) {
	const sid = "S-1-5-21-1-2-3-1001"
	args := []string{"-server", "https://example.invalid", "-state", `C:\Control dir\state.json`, "-workspace", `C:\work`, "-auto-update=false", "-desktop-user-sid", sid}
	if _, ready, ok := parseServiceWait("start", nil); !ok || ready {
		t.Fatal("installer start")
	}
	if timeout, ready, ok := parseServiceWait("status", []string{"-timeout", "90s", "-require-ready"}); !ok || !ready || timeout != 90*time.Second {
		t.Fatal("installer readiness")
	}
	c, ok := parseService(args)
	if !ok || c.desktopSID != sid {
		t.Fatal("user SID lost")
	}
	round, ok := parseService(serviceArgs(c)[2:])
	if !ok || round.desktopSID != sid || round.desktopCodexExe != "" {
		t.Fatal("SCM arguments lost SID")
	}
	if _, ok = parseService(append(args, "-desktop-user-sid", sid)); ok {
		t.Fatal("duplicate target")
	}
	if _, ok = parseService(append(args[:len(args)-1], "invalid")); ok {
		t.Fatal("invalid SID")
	}
	if serviceCommand([]string{"worker", "-desktop-user-sid", sid}) != badConfig {
		t.Fatal("SID reached worker")
	}
}

func TestServiceDesktopCodexConfig(t *testing.T) {
	const flag = "-desktop-codex-exe"
	base := []string{"-server", "http://127.0.0.1:18090", "-state", `C:\Control dir\state.json`, "-workspace", `C:\work`, "-auto-update=false"}
	if _, ok := parseService(append(base, flag, testDesktopCodexExe)); ok {
		t.Fatal("accepted path without designated SID")
	}
	args := append(base, "-desktop-user-sid", "S-1-5-21-1-2-3-1001")
	for _, bad := range []string{"", "codex.exe", `C:codex.exe`, `1:\Tools\codex.exe`, `_:\Tools\codex.exe`, `C:\agent\codex.cmd`, `\\server\bin\codex.exe`, `C:\tool" -x "codex.exe`} {
		if _, ok := parseService(append(args, flag, bad)); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, good := range []string{testDesktopCodexExe, "c" + testDesktopCodexExe[1:]} {
		cfg, ok := parseService(append(args, flag, good))
		if !ok || cfg.desktopCodexExe != good {
			t.Errorf("did not preserve %q", good)
		}
	}
	if _, ok := parseService(append(args, flag, testDesktopCodexExe, flag, testDesktopCodexExe)); ok {
		t.Fatal("accepted duplicate path")
	}
	if serviceCommand([]string{"worker", flag, testDesktopCodexExe}) != badConfig {
		t.Fatal("path reached worker")
	}
}

func TestConsoleActivation(t *testing.T) {
	p := desktopPresence{DesktopConfigured: true, DesktopCode: 11, DesktopStage: "session_enumerate", DesktopWin32: 259}
	calls := 0
	start := func(_ context.Context, _, _ string, console uint32) (desktop.Session, error) {
		calls++
		if console != 7 {
			t.Fatal("wrong console")
		}
		return desktop.Session{ID: console}, nil
	}
	activate := func() int { return activateDesktop(t.Context(), serviceConfig{}, p, start) }
	if activate() != 11 || calls != 0 {
		t.Fatal("scheduled without listener")
	}
	p.ConsoleCandidate = 7
	if activate() != 0 || calls != 1 || readiness("ready", presence{Online: true, desktopPresence: p}, true) != 11 {
		t.Fatal("activation must not imply readiness")
	}
	for _, wrong := range []desktop.Session{{ID: 8}, {ID: 7, Protocol: 2}} {
		if activateDesktop(t.Context(), serviceConfig{}, p, func(context.Context, string, string, uint32) (desktop.Session, error) {
			return wrong, nil
		}) != 11 {
			t.Fatal("wrong activation target")
		}
	}
	p.DesktopStage = "pipe_console_peer"
	if activate() != 11 || calls != 1 {
		t.Fatal("schedule after peer failure")
	}
}

func TestServiceDesktopActivation(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{desktop.ErrWaiting, 9}, {desktop.ErrLocked, 9}, {desktop.ErrAmbiguous, 10}, {windows.ERROR_ACCESS_DENIED, 12}, {windows.ERROR_FILE_EXISTS, 2}, {desktop.ErrUser, 2}, {errors.New("unknown"), 11},
	} {
		if got := desktopResult(tc.err); got != tc.code {
			t.Errorf("mapped %v to %d", tc.err, got)
		}
	}
	calls := 0
	cfg := serviceConfig{desktopSID: "fixture", desktopCodexExe: testDesktopCodexExe}
	start := func(ctx context.Context, sid, codexExe string, console uint32) (desktop.Session, error) {
		calls++
		if sid != "fixture" || codexExe != testDesktopCodexExe {
			t.Fatal("wrong target")
		}
		return desktop.Session{ID: 7}, nil
	}
	p := presence{Online: true, desktopPresence: desktopPresence{DesktopConfigured: true}}
	if readiness("ready", p, false) != 8 || readiness("status", p, true) != 0 {
		t.Fatal("platform / background precedence")
	}
	for _, code := range []int{9, 10, 11, 12} {
		p.DesktopCode = code
		if readiness("ready", p, true) != code {
			t.Fatal(code)
		}
		activateDesktop(t.Context(), cfg, p.desktopPresence, start)
	}
	if calls != 0 {
		t.Fatal("scheduled before listener")
	}
	p.DesktopCode = 0
	p.DesktopSession = 7
	if activateDesktop(t.Context(), cfg, p.desktopPresence, start) != 0 || calls != 1 {
		t.Fatal("activation failed")
	}
	p.DesktopConnected, p.DesktopAdapterReady = true, true
	if activateDesktop(t.Context(), cfg, p.desktopPresence, start) != 0 || calls != 1 || readiness("ready", p, true) != 0 {
		t.Fatal("duplicate start or missing readiness")
	}
	p.DesktopConnected = false
	p.DesktopSession = 8
	if activateDesktop(t.Context(), cfg, p.desktopPresence, start) != 11 {
		t.Fatal("session change not reported")
	}
}

func TestServiceDesktopWait(t *testing.T) {
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	s := &stopFixture{st: svc.Status{State: svc.Running, ProcessId: pid}}
	cfg := serviceConfig{desktopSID: "fixture"}
	cfg.StatePath = filepath.Join(t.TempDir(), "state.json")
	p := presence{PID: pid, Started: started, ID: "machine", Online: true, At: time.Now(),
		WorkerPID: pid, WorkerSeen: started, WorkerConnected: true, WorkerReady: true}
	check := func(action string, want int) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.StatePath+".presence", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if got := waitService(s, action, cfg, time.Nanosecond, s); got != want {
			t.Fatalf("%s returned %d, want %d", action, got, want)
		}
	}
	check("ready", 11)
	p.DesktopConfigured = true
	for _, code := range []int{9, 10, 12} {
		p.DesktopCode = code
		check("ready", code)
	}
	p.DesktopCode, p.DesktopSession = 0, 7
	p.DesktopConnected = true
	check("status", 0)
	check("ready", 11)
	p.DesktopAdapterReady = true
	check("ready", 0)
	p.WorkerReady = false
	check("ready", 8)
	p.WorkerReady = true
	p.At = time.Now().Add(-2 * time.Minute)
	check("ready", offline)
	p.At = time.Now()
	p.desktopPresence = desktopPresence{}
	cfg.desktopSID = ""
	check("ready", 0)
}

func TestServiceDesktopHostEvents(t *testing.T) {
	requests := make(chan svc.ChangeRequest, 8)
	statuses := make(chan svc.Status, 8)
	events := make(chan uint32, 1)
	updates := make(chan desktopPresence)
	type selected struct {
		id  uint32
		err error
	}
	selection := make(chan selected, 1)
	listening := make(chan context.Context, 2)
	finished := make(chan uint32, 1)
	defer func() {
		select {
		case requests <- svc.ChangeRequest{Cmd: svc.Stop}:
		default:
		}
	}()
	go func() {
		_, code := runHandlerWithin(requests, statuses, fmt.Sprintf(`Local\DesktopHostTest-%d`, os.Getpid()), 3*time.Second, func(ctx context.Context) error {
			host := newDesktopHost(ctx, "fixture")
			host.selectSession = func(string) (desktop.Session, error) {
				select {
				case s := <-selection:
					return desktop.Session{ID: s.id}, s.err
				case <-ctx.Done():
					return desktop.Session{}, ctx.Err()
				}
			}
			host.listen = func(c context.Context, sid string, id uint32, console bool) (*runner.LocalEndpoint, error) {
				if sid != "fixture" || id == 0 {
					return nil, desktop.ErrSession
				}
				listening <- c
				return new(runner.LocalEndpoint), nil
			}
			observeDesktop(ctx, host, events, updates)
			return nil
		}, events)
		finished <- code
	}()
	next := func() svc.Status {
		select {
		case s := <-statuses:
			return s
		case <-time.After(2 * time.Second):
			t.Fatal("SCM blocked")
			return svc.Status{}
		}
	}
	if next().State != svc.StartPending || next().Accepts&svc.AcceptSessionChange == 0 {
		t.Fatal("not subscribed")
	}
	requests <- svc.ChangeRequest{Cmd: svc.Interrogate}
	if next().State != svc.Running {
		t.Fatal("SCM blocked during selection")
	}
	transition := func(event, id uint32, err error, want int) desktopPresence {
		t.Helper()
		if event != 0 {
			requests <- svc.ChangeRequest{Cmd: svc.SessionChange, EventType: event}
		}
		selection <- selected{id, err}
		deadline := time.After(2 * time.Second)
		for {
			select {
			case p := <-updates:
				if p.DesktopAdapterReady || p.DesktopConnected {
					t.Fatal("false ready")
				}
				if p.DesktopSession == id && p.DesktopCode == want {
					return p
				}
			case <-deadline:
				t.Fatalf("missing event %d", event)
			}
		}
	}
	transition(0, 0, desktop.ErrWaiting, 9)
	for _, tc := range []struct {
		stage string
		err   windows.Errno
		code  int
	}{
		{"session_enumerate", windows.ERROR_ACCESS_DENIED, 12},
		{"session_query_5", windows.ERROR_CTX_WINSTATION_ACCESS_DENIED, 11},
		{"session_owner_lookup", windows.ERROR_NONE_MAPPED, 11},
	} {
		err := desktop.NewFailure(tc.stage, fmt.Errorf("private fixture: %w", tc.err))
		p := transition(windows.WTS_SESSION_LOGON, 0, err, tc.code)
		if p.DesktopStage != tc.stage || p.DesktopWin32 != uint32(tc.err) {
			t.Fatalf("wrong selection diagnostic %+v", p)
		}
		t.Logf("selection: %s Win32=%d exit=%d", p.DesktopStage, p.DesktopWin32, p.DesktopCode)
	}
	if p := transition(windows.WTS_SESSION_LOGON, 7, nil, 0); p.DesktopStage != "" || p.DesktopWin32 != 0 {
		t.Fatalf("stale diagnostic %+v", p)
	}
	first := <-listening
	transition(windows.WTS_SESSION_LOCK, 0, desktop.ErrLocked, 9)
	if first.Err() == nil {
		t.Fatal("old listener retained")
	}
	transition(windows.WTS_SESSION_UNLOCK, 8, nil, 0)
	second := <-listening
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	if next().State != svc.StopPending {
		t.Fatal("not stopping")
	}
	select {
	case code := <-finished:
		if code != 0 || second.Err() == nil {
			t.Fatal("listener not stopped")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("stop timeout")
	}
}

type serviceTestEndpoint struct {
	ready   atomic.Bool
	codex   atomic.Bool
	changes chan struct{}
}

func (*serviceTestEndpoint) Execute(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (runner.CompleteRequest, error) {
	return runner.CompleteRequest{}, runner.ErrLocalUnavailable
}

func (e *serviceTestEndpoint) CodexReady() bool         { return e.ready.Load() && e.codex.Load() }
func (e *serviceTestEndpoint) Ready() bool              { return e.ready.Load() }
func (e *serviceTestEndpoint) Changes() <-chan struct{} { return e.changes }
func (e *serviceTestEndpoint) Snapshot() (uint32, int64, bool) {
	if !e.Ready() {
		return 0, 0, false
	}
	return uint32(os.Getpid()), time.Now().UnixNano(), true
}

func TestServiceDesktopDaemonChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	type capabilities struct{ background, desktop, codex bool }
	beats := make(chan capabilities, 16)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runners/connect":
			w.WriteHeader(404)
			return
		case "/runners/heartbeat":
			var req runner.HeartbeatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			var caps capabilities
			for _, rt := range req.Runtimes {
				if rt.Status == domain.RuntimeStatusOnline {
					switch rt.Provider {
					case "terminal":
						caps.background = true
					case domain.WindowsDesktopProvider:
						caps.desktop = true
					case "codex":
						caps.codex = true
					}
				}
			}
			select {
			case beats <- caps:
			case <-ctx.Done():
				return
			}
			if caps.desktop {
				select {
				case <-release:
				case <-ctx.Done():
					return
				}
			}
		}
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	defer cancel()
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"runnerId":"win","sessionToken":"fixture","serverUrl":%q}`, server.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	worker := &serviceTestEndpoint{changes: make(chan struct{}, 1)}
	worker.ready.Store(true)
	host := new(serviceTestEndpoint)
	updates := make(chan desktopPresence)
	cfg, ok := parseService([]string{"-server", server.URL, "-state", path, "-workspace", t.TempDir(), "-desktop-user-sid", "S-1-5-21-1-2-3-1001"})
	if !ok {
		t.Fatal("loopback service configuration")
	}
	cfg.DesktopWorker, cfg.HeartbeatInterval = host, time.Hour
	done := make(chan error, 1)
	go func() {
		done <- runServiceDaemon(ctx, cfg.Config, presence{PID: pid, Started: started}, worker, updates)
	}()
	expect := func(want capabilities) {
		t.Helper()
		for {
			select {
			case got := <-beats:
				if got == want {
					return
				}
			case err := <-done:
				t.Fatalf("early exit: %v", err)
			case <-ctx.Done():
				t.Fatalf("missed capability change %+v", want)
			}
		}
	}
	change := func(ready bool) {
		t.Helper()
		host.ready.Store(ready)
		sample := desktopPresence{DesktopConfigured: true, DesktopCode: desktopWaiting}
		if ready {
			sample = desktopPresence{DesktopConfigured: true, DesktopSession: 7, DesktopConnected: true, DesktopAdapterReady: true, CodexReady: host.CodexReady()}
		}
		select {
		case updates <- sample:
		case <-ctx.Done():
			t.Fatal("blocked update")
		}
	}
	change(false)
	expect(capabilities{background: true})
	change(true)
	expect(capabilities{background: true, desktop: true})
	// Both sources change while the online heartbeat is in flight.
	worker.ready.Store(false)
	worker.changes <- struct{}{}
	change(false)
	close(release)
	expect(capabilities{})
	worker.ready.Store(true)
	select {
	case worker.changes <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("worker update stalled")
	}
	expect(capabilities{background: true})
	change(true)
	expect(capabilities{background: true, desktop: true})
	host.codex.Store(true)
	change(true)
	expect(capabilities{background: true, desktop: true, codex: true})
	host.codex.Store(false)
	change(true)
	expect(capabilities{background: true, desktop: true})
	s := &stopFixture{st: svc.Status{State: svc.Running, ProcessId: pid}}
	for {
		p := readPresence(path, pid)
		_, _, ready := workerStatus(p, []serviceControl{s})
		if readiness("ready", p, ready) == 0 && !p.CodexReady {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("missing desktop readiness")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func TestServiceDesktopListenerDiagnostic(t *testing.T) {
	for _, err := range []*desktop.Failure{
		{Stage: "target_lookup", Win32: 5},
		desktop.NewFailure("pipe_listen", &os.PathError{Op: "open", Path: "private fixture", Err: windows.ERROR_PIPE_BUSY}),
	} {
		ctx, cancel := context.WithCancel(t.Context())
		host := newDesktopHost(ctx, "private fixture")
		host.selectSession = func(string) (desktop.Session, error) { return desktop.Session{ID: 7}, nil }
		host.listen = func(context.Context, string, uint32, bool) (*runner.LocalEndpoint, error) { return nil, err }
		updates := make(chan desktopPresence, 1)
		go observeDesktop(ctx, host, nil, updates)
		var sample desktopPresence
		select {
		case sample = <-updates:
			cancel()
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("missing listener diagnostic")
		}
		p := presence{Online: true, WorkerReady: true, desktopPresence: sample}
		if readiness("ready", p, true) != 11 || p.DesktopSession != 0 || p.DesktopConnected {
			t.Fatalf("unexpected readiness %+v", p)
		}
		r, w, e := os.Pipe()
		if e != nil {
			t.Fatal(e)
		}
		old := os.Stdout
		os.Stdout = w
		printStatus("running", p, true, true, true)
		os.Stdout = old
		w.Close()
		raw, e := io.ReadAll(r)
		r.Close()
		var status struct {
			DesktopStage string
			DesktopWin32 uint32
			DesktopCode  int
		}
		if e != nil || json.Unmarshal(raw, &status) != nil || bytes.Contains(raw, []byte("private fixture")) ||
			status.DesktopStage != err.Stage || status.DesktopWin32 != err.Win32 || status.DesktopCode != 11 {
			t.Fatalf("wrong listener status for %s", err.Stage)
		}
		t.Logf("listener: %s Win32=%d exit=%d", status.DesktopStage, status.DesktopWin32, status.DesktopCode)
	}
}

func TestServiceDesktopStatusPublication(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	updates := make(chan desktopPresence, 1)
	worker := sampledWorker{make(chan struct{}, 1), make(chan uint32, 3)}
	worker.samples <- pid
	worker.samples <- pid
	updates <- desktopPresence{DesktopConfigured: true, DesktopCode: 11, DesktopStage: "session_query_5", DesktopWin32: 7045}
	done := make(chan error, 1)
	go func() {
		done <- publishPresence(ctx, path, presence{PID: pid, Started: started}, worker, func(ctx context.Context, report func(string, bool) error) error {
			if err := report("machine", true); err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		}, presenceSignals{desktop: updates})
	}()
	deadline := time.Now().Add(2 * time.Second)
	recovering := false
	for {
		p := readPresence(path, pid)
		if !recovering && p.Online && p.WorkerReady && p.DesktopStage == "session_query_5" && p.DesktopWin32 == 7045 && readiness("ready", p, true) == 11 {
			recovering = true
			worker.samples <- pid
			updates <- desktopPresence{DesktopConfigured: true, DesktopSession: 7}
		}
		if recovering && p.Online && p.WorkerReady && p.DesktopSession == 7 && p.DesktopStage == "" && p.DesktopWin32 == 0 && readiness("ready", p, true) == 11 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("wrong status %+v", p)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
