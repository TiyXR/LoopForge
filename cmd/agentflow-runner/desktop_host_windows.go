package main

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
)

// One SCM event consumer owns Refresh and Stop. The daemon keeps the same
// host across logons and can read the published endpoint concurrently.
type desktopHost struct {
	ctx           context.Context
	sid           string
	selectSession func(string) (desktop.Session, error)
	listen        func(context.Context, string, uint32) (*runner.LocalEndpoint, error)
	changes       chan struct{}
	current       atomic.Pointer[runner.LocalEndpoint]
	session       desktop.Session
	cancel        context.CancelFunc
}

func newDesktopHost(ctx context.Context, sid string) *desktopHost {
	return &desktopHost{ctx: ctx, sid: sid, selectSession: desktop.Select, listen: runner.ListenDesktop, changes: make(chan struct{}, 1)}
}

func (h *desktopHost) notify() {
	select {
	case h.changes <- struct{}{}:
	default:
	}
}

func (h *desktopHost) Stop() {
	if h.cancel != nil {
		h.current.Store(nil)
		h.cancel()
		h.cancel = nil
		h.session = desktop.Session{}
		h.notify()
	}
}

// Refresh(0,0) selects the initial session. Windows triggers start the user
// process. Never schedule it again just because the service saw an event.
func (h *desktopHost) Refresh(event, id uint32) error {
	if err := h.ctx.Err(); err != nil {
		h.Stop()
		return err
	}
	switch event {
	case windows.WTS_SESSION_LOCK, windows.WTS_SESSION_LOGOFF, windows.WTS_CONSOLE_DISCONNECT, windows.WTS_REMOTE_DISCONNECT:
		if id != 0 && id == h.session.ID {
			h.Stop()
			return desktop.ErrWaiting
		}
	}
	s, err := h.selectSession(h.sid)
	if err != nil {
		h.Stop()
		return err
	}
	if s == h.session && h.cancel != nil {
		return nil
	}
	h.Stop()
	ctx, cancel := context.WithCancel(h.ctx)
	// Closing the previous go-winio listener is asynchronous. Bound the
	// handover when the old first pipe instance has not released the name.
	ep, err := h.listen(ctx, h.sid, s.ID)
	for delay := 20 * time.Millisecond; errors.Is(err, windows.ERROR_ACCESS_DENIED) && delay <= 160*time.Millisecond; delay *= 2 {
		select {
		case <-ctx.Done():
			cancel()
			return ctx.Err()
		case <-time.After(delay):
		}
		ep, err = h.listen(ctx, h.sid, s.ID)
	}
	if err != nil {
		cancel()
		return err
	}
	h.session, h.cancel = s, cancel
	h.current.Store(ep)
	h.notify()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ep.Changes():
				h.notify()
			}
		}
	}()
	return nil
}

func (h *desktopHost) Changes() <-chan struct{} { return h.changes }
func (h *desktopHost) Snapshot() (uint32, int64, bool) {
	if ep := h.current.Load(); ep != nil && h.ctx.Err() == nil {
		return ep.Snapshot()
	}
	return 0, 0, false
}
func (h *desktopHost) CodexReady() bool {
	ep := h.current.Load()
	return ep != nil && h.ctx.Err() == nil && ep.CodexReady()
}

func (h *desktopHost) Ready() bool {
	_, _, ready := h.Snapshot()
	return ready
}
func (h *desktopHost) Execute(ctx context.Context, t domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (runner.CompleteRequest, error) {
	ep := h.current.Load()
	if ep == nil || h.ctx.Err() != nil {
		return runner.CompleteRequest{}, runner.ErrLocalUnavailable
	}
	return ep.Execute(ctx, t, emit)
}
