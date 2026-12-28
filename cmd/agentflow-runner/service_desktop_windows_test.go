package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

func TestServiceDesktopInstallOrder(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	valid := user.User.Sid.String()
	var creates, registrations int
	create := func() int {
		creates++
		return 0
	}
	register := func(_ context.Context, sid string) error {
		registrations++
		if sid != valid || creates != 1 {
			return desktop.ErrUser
		}
		return nil
	}
	for _, sid := range []string{"S-1-5-18", "S-1-5-19", "S-1-5-20", "S-1-5-32-545"} {
		if code := installServices(sid, create, register); code != badConfig || creates != 0 || registrations != 0 {
			t.Errorf("%s code=%d SCM writes=%d registrations=%d", sid, code, creates, registrations)
		}
	}
	if code := installServices(valid, create, register); code != 0 || creates != 1 || registrations != 1 {
		t.Fatalf("corrected installation code=%d writes=%d registrations=%d", code, creates, registrations)
	}
	if code := installServices("", create, register); code != 0 || creates != 2 || registrations != 1 {
		t.Fatal("background-only install")
	}
	if code := installServices(valid, func() int { return scmFailure }, register); code != scmFailure || registrations != 1 {
		t.Fatal("scheduled after service creation failure")
	}
}

func TestServiceDesktopConfig(t *testing.T) {
	const sid = "S-1-5-21-1-2-3-1001"
	args := []string{"-server", "https://example.invalid", "-state", `C:\Control dir\state.json`, "-workspace", `C:\work`, "-desktop-user-sid", sid}
	c, ok := parseService(args)
	if !ok || c.desktopSID != sid {
		t.Fatal("user SID lost")
	}
	round, ok := parseService(serviceArgs(c)[2:])
	if !ok || round.desktopSID != sid {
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
	start := func(ctx context.Context, sid string) (desktop.Session, error) {
		calls++
		if sid != "fixture" {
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
		activateDesktop(t.Context(), "fixture", p.desktopPresence, start)
	}
	if calls != 0 {
		t.Fatal("scheduled before listener")
	}
	p.DesktopCode = 0
	p.DesktopSession = 7
	if activateDesktop(t.Context(), "fixture", p.desktopPresence, start) != 0 || calls != 1 {
		t.Fatal("activation failed")
	}
	p.DesktopConnected, p.DesktopAdapterReady = true, true
	if activateDesktop(t.Context(), "fixture", p.desktopPresence, start) != 0 || calls != 1 || readiness("ready", p, true) != 11 {
		t.Fatal("duplicate start or premature readiness")
	}
	p.DesktopConnected = false
	p.DesktopSession = 8
	if activateDesktop(t.Context(), "fixture", p.desktopPresence, start) != 11 {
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
	p.DesktopConnected, p.DesktopAdapterReady = true, true
	check("status", 0)
	check("ready", 11)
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
			host.listen = func(c context.Context, sid string, id uint32) (*runner.LocalEndpoint, error) {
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
	transition := func(event, id uint32, err error, want int) {
		t.Helper()
		if event != 0 {
			requests <- svc.ChangeRequest{Cmd: svc.SessionChange, EventType: event}
		}
		selection <- selected{id, err}
		deadline := time.After(2 * time.Second)
		for {
			select {
			case p := <-updates:
				if p.DesktopReady || p.DesktopConnected {
					t.Fatal("false ready")
				}
				if p.DesktopSession == id && p.DesktopCode == want {
					return
				}
			case <-deadline:
				t.Fatalf("missing event %d", event)
			}
		}
	}
	transition(0, 0, desktop.ErrWaiting, 9)
	transition(windows.WTS_SESSION_LOGON, 7, nil, 0)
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
	updates <- desktopPresence{DesktopConfigured: true, DesktopSession: 7}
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
	for {
		p := readPresence(path, pid)
		if p.Online && p.WorkerReady && p.DesktopSession == 7 && readiness("ready", p, true) == 11 {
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
