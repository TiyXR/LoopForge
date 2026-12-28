package main

import (
	"context"
	"errors"

	"agentflow/internal/desktop"
	"golang.org/x/sys/windows"
)

const (
	desktopWaiting     = 9
	desktopConflict    = 10
	desktopUnconfirmed = 11
	desktopDenied      = 12
)

type desktopPresence struct {
	DesktopConfigured   bool
	DesktopSession      uint32
	ConsoleCandidate    uint32 // private activation hint, never a verified session
	DesktopConnected    bool
	DesktopAdapterReady bool
	CodexReady          bool
	DesktopCode         int
	DesktopStage        string
	DesktopWin32        uint32
}

func (p presence) desktopReady(workerReady bool) bool {
	return p.Online && workerReady && p.DesktopConfigured && p.DesktopCode == 0 &&
		p.DesktopSession != 0 && p.DesktopConnected && p.DesktopAdapterReady
}

func desktopResult(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, desktop.ErrAmbiguous):
		return desktopConflict
	case desktop.IsWaiting(err):
		return desktopWaiting
	case errors.Is(err, windows.ERROR_ACCESS_DENIED), errors.Is(err, desktop.ErrElevated):
		return desktopDenied
	case errors.Is(err, desktop.ErrUser), errors.Is(err, windows.ERROR_FILE_EXISTS):
		return badConfig
	default:
		return desktopUnconfirmed
	}
}

func installServices(cfg serviceConfig, create func() int, register func(context.Context, string, string) error) int {
	sid := cfg.desktopSID
	// Match desktop.Install's Windows account type before persisting the SID
	// in SCM. System identities and groups are not SidTypeUser accounts.
	if sid != "" {
		target, err := windows.StringToSid(sid)
		if err != nil {
			return badConfig
		}
		_, _, kind, err := target.LookupAccount("")
		if err != nil {
			return desktopInstallResult(err)
		}
		if kind != windows.SidTypeUser {
			return badConfig
		}
	}
	if code := create(); code != 0 || sid == "" {
		return code
	}
	return desktopInstallResult(register(context.Background(), sid, cfg.desktopCodexExe))
}

func desktopInstallResult(err error) int {
	code := desktopResult(err)
	if code == desktopUnconfirmed {
		return scmFailure
	}
	return code
}

// Installer only. A scheduling request does not prove that the pipe is ready.
func activateDesktop(ctx context.Context, cfg serviceConfig, p desktopPresence, start func(context.Context, string, string, uint32) (desktop.Session, error)) int {
	if p.ConsoleCandidate != 0 && !p.DesktopConnected && p.DesktopSession == 0 &&
		p.DesktopCode == desktopUnconfirmed && p.DesktopStage == "session_enumerate" && p.DesktopWin32 == uint32(windows.ERROR_NO_MORE_ITEMS) {
		session, err := start(ctx, cfg.desktopSID, cfg.desktopCodexExe, p.ConsoleCandidate)
		if err == nil && (session.ID != p.ConsoleCandidate || session.Protocol != 0) {
			return desktopUnconfirmed
		}
		return desktopResult(err)
	}
	if p.DesktopCode == desktopWaiting || p.DesktopCode == desktopConflict {
		return 0
	} // preserve the trigger, status reports the reason
	if p.DesktopCode != 0 {
		return p.DesktopCode
	}
	if p.DesktopSession == 0 {
		return desktopUnconfirmed
	}
	if p.DesktopConnected {
		return 0
	}
	session, err := start(ctx, cfg.desktopSID, cfg.desktopCodexExe, 0)
	if desktop.IsWaiting(err) {
		return 0
	}
	if err != nil {
		return desktopResult(err)
	}
	if session.ID != p.DesktopSession {
		return desktopUnconfirmed
	}
	return 0
}

type presenceSignals struct {
	wake    chan<- struct{}
	desktop <-chan desktopPresence
}

// A single goroutine owns the host. SCM notifications are hints to reselect
// the designated session. Never retain the native callback's EventData pointer.
func observeDesktop(ctx context.Context, host *desktopHost, events <-chan uint32, updates chan<- desktopPresence) {
	defer host.Stop()
	err := host.Refresh(0, 0)
	for ctx.Err() == nil {
		pid, _, ready := host.Snapshot()
		p := desktopPresence{DesktopConfigured: true, DesktopSession: host.session.ID, DesktopConnected: pid != 0, DesktopAdapterReady: ready, DesktopCode: desktopResult(err)}
		var failure *desktop.Failure
		if errors.As(err, &failure) {
			p.DesktopStage, p.DesktopWin32 = failure.Stage, failure.Win32
		}
		if host.candidate != 0 {
			if p.DesktopConnected {
				p.DesktopSession = host.candidate
				p.DesktopCode, p.DesktopStage, p.DesktopWin32 = 0, "", 0
			} else if rejected := host.current.Load().ConsoleFailure(); rejected != nil {
				p.DesktopStage, p.DesktopWin32 = rejected.Stage, rejected.Win32
			} else {
				p.ConsoleCandidate = host.candidate
			}
		}
		p.CodexReady = ready && host.CodexReady()
		select {
		case <-ctx.Done():
			return
		case updates <- p:
		}
		select {
		case <-ctx.Done():
			return
		case event := <-events:
			err = host.Refresh(event, 0)
		case <-host.Changes():
		}
	}
}
