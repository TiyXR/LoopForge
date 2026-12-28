package main

import (
	"context"
	"errors"
	"testing"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
)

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
	host.listen = func(c context.Context, sid string, id uint32) (*runner.LocalEndpoint, error) {
		if id != session.ID || sid != "fixture" {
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
	host.listen = func(context.Context, string, uint32) (*runner.LocalEndpoint, error) {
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
