package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
)

func TestServiceConsoleCandidate(t *testing.T) {
	h := newDesktopHost(t.Context(), "fixture")
	defer h.Stop()
	var fail error
	h.selectSession = func(string) (desktop.Session, error) { return desktop.Session{}, fail }
	id := uint32(0)
	h.console = func() uint32 { return id }
	var listener context.Context
	h.listen = func(ctx context.Context, _ string, target uint32, console bool) (*runner.LocalEndpoint, error) {
		if target != 7 || !console || listener != nil && listener.Err() == nil {
			panic("wrong console or duplicate listener")
		}
		listener = ctx
		return new(runner.LocalEndpoint), nil
	}
	for _, fail = range []error{desktop.NewFailure("session_enumerate", windows.ERROR_NO_MORE_ITEMS),
		desktop.NewFailure("session_query_5", windows.ERROR_NO_MORE_ITEMS),
		desktop.NewFailure("session_enumerate", windows.ERROR_ACCESS_DENIED), desktop.ErrAmbiguous, desktop.ErrLocked} {
		if h.Refresh(0, 0) != fail || listener != nil {
			t.Fatal("unexpected fallback", fail)
		}
		id = 7
	}
	fail = desktop.NewFailure("session_enumerate", windows.ERROR_NO_MORE_ITEMS)
	for _, event := range []uint32{windows.WTS_SESSION_LOCK, windows.WTS_SESSION_LOGOFF, windows.WTS_CONSOLE_DISCONNECT, windows.WTS_REMOTE_DISCONNECT} {
		if h.Refresh(0, 0) != fail || h.candidate != 7 || h.session.ID != 0 || h.Ready() {
			t.Fatal("unverified candidate")
		}
		if _, err := h.Execute(t.Context(), domain.RunnerTask{}, nil); err != runner.ErrLocalUnavailable {
			t.Fatal("accepted before handshake", err)
		}
		if h.Refresh(event, 0) != desktop.ErrWaiting || listener.Err() == nil || h.current.Load() != nil || h.candidate != 0 {
			t.Fatal("retained console", event)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	updates := make(chan desktopPresence, 1)
	done := make(chan struct{})
	go func() { defer close(done); observeDesktop(ctx, h, nil, updates) }()
	select {
	case p := <-updates:
		cancel()
		<-done
		if p.DesktopSession != 0 || p.ConsoleCandidate != 7 || p.DesktopCode != 11 || p.DesktopWin32 != 259 || p.DesktopAdapterReady || p.DesktopConnected {
			t.Fatalf("wrong pending state %+v", p)
		}
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatal("no pending state")
	}
}

func TestDesktopHostSessions(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	host := newDesktopHost(ctx, "fixture")
	defer host.Stop()
	var _ runner.BackgroundWorker = host
	var session desktop.Session
	var selectionErr error = desktop.ErrWaiting
	host.selectSession = func(sid string) (desktop.Session, error) {
		if sid != "fixture" {
			t.Fatal("wrong user")
		}
		return session, selectionErr
	}
	var listeners []context.Context
	host.listen = func(c context.Context, sid string, id uint32, console bool) (*runner.LocalEndpoint, error) {
		if id != session.ID || sid != "fixture" || console {
			t.Fatal("wrong listener")
		}
		if len(listeners) > 0 && listeners[len(listeners)-1].Err() == nil {
			t.Fatal("overlapping listeners")
		}
		listeners = append(listeners, c)
		return new(runner.LocalEndpoint), nil
	}
	refresh := func(event, id uint32, want error) {
		t.Helper()
		if err := host.Refresh(event, id); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	refresh(0, 0, desktop.ErrWaiting)
	if _, err := host.Execute(ctx, domain.RunnerTask{}, nil); err != runner.ErrLocalUnavailable {
		t.Fatal(err)
	}
	session, selectionErr = desktop.Session{ID: 1}, nil
	refresh(windows.WTS_SESSION_LOGON, 1, nil)
	refresh(windows.WTS_CONSOLE_CONNECT, 1, nil)
	refresh(windows.WTS_SESSION_LOCK, 2, nil)
	if len(listeners) != 1 || host.Ready() {
		t.Fatal("duplicate or premature readiness")
	}
	select {
	case <-host.Changes():
	default:
		t.Fatal("missing publication")
	}
	refresh(windows.WTS_SESSION_LOCK, 1, desktop.ErrWaiting)
	if listeners[0].Err() == nil || host.current.Load() != nil {
		t.Fatal("retained locked session")
	}
	select {
	case <-host.Changes():
	default:
		t.Fatal("missing withdrawal")
	}
	refresh(windows.WTS_SESSION_UNLOCK, 1, nil)
	session = desktop.Session{ID: 2, Protocol: 2}
	refresh(windows.WTS_REMOTE_CONNECT, 2, nil)
	selectionErr = windows.ERROR_ACCESS_DENIED
	refresh(windows.WTS_SESSION_LOGON, 3, selectionErr)
	if len(listeners) != 3 || listeners[2].Err() == nil || host.current.Load() != nil {
		t.Fatal("failed to revoke on query failure")
	}
	selectionErr = nil
	refresh(windows.WTS_REMOTE_CONNECT, 2, nil)
	refresh(windows.WTS_SESSION_LOGOFF, 2, desktop.ErrWaiting)
	if listeners[3].Err() == nil {
		t.Fatal("logoff did not stop listener")
	}
	refresh(0, 0, nil)
	host.Stop()
	host.Stop()
	if listeners[4].Err() == nil {
		t.Fatal("listener still running")
	}
	stop()
	refresh(0, 0, context.Canceled)
}

func TestDesktopHostPipeHandover(t *testing.T) {
	host := newDesktopHost(t.Context(), "fixture")
	defer host.Stop()
	host.selectSession = func(string) (desktop.Session, error) { return desktop.Session{ID: 1}, nil }
	attempts := 0
	host.listen = func(context.Context, string, uint32, bool) (*runner.LocalEndpoint, error) {
		attempts++
		if attempts == 1 {
			return nil, desktop.NewFailure("pipe_listen", windows.ERROR_ACCESS_DENIED)
		}
		return new(runner.LocalEndpoint), nil
	}
	if err := host.Refresh(0, 0); err != nil || attempts != 2 {
		t.Fatal(err, attempts)
	}
}
