package runner

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
	"unsafe"

	"agentflow/internal/desktop"
	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	controlService = "AgentFlowRunner"
	workerService  = "AgentFlowRunnerWorker"
	workerPipe     = `\\.\pipe\AgentFlowRunner.Worker`
	desktopPipe    = `\\.\pipe\AgentFlowRunner.Desktop`
	// FILE_GENERIC_READ | FILE_WRITE_DATA. Generic write also grants
	// FILE_CREATE_PIPE_INSTANCE and is intentionally excluded.
	pipeAccess = 0x12008b
)

type peerCheck func(uint32) bool

// Use query-only handles. mgr.Connect and OpenService request all access.
func servicePeer(name, account string) peerCheck {
	return func(pid uint32) bool {
		m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
		if err != nil {
			return false
		}
		defer windows.CloseServiceHandle(m)
		h, err := windows.OpenService(m, windows.StringToUTF16Ptr(name), windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
		if err != nil {
			return false
		}
		s := mgr.Service{Name: name, Handle: h}
		defer s.Close()
		cfg, err := s.Config()
		if err != nil || !strings.EqualFold(cfg.ServiceStartName, account) || cfg.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS || cfg.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED {
			return false
		}
		st, err := s.Query()
		return err == nil && st.State == svc.Running && st.ProcessId == pid
	}
}

func pipePeer(c net.Conn, client bool) (windows.Handle, uint32, error) {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, 0, windows.ERROR_INVALID_HANDLE
	}
	query := windows.GetNamedPipeServerProcessId
	if client {
		query = windows.GetNamedPipeClientProcessId
	}
	var pid uint32
	h := windows.Handle(f.Fd())
	err := query(h, &pid)
	if err == nil && pid == 0 {
		err = windows.ERROR_INVALID_DATA
	}
	return h, pid, err
}

var pipeClientSession = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetNamedPipeClientSessionId")

// Query the same pipe handle as the client PID. The service need not open
// another account's process. Never accept a session supplied by the caller.
func checkConsolePeer(h windows.Handle, expected uint32) error {
	if err := pipeClientSession.Find(); err != nil {
		return err
	}
	var session uint32
	if ok, _, err := pipeClientSession.Call(uintptr(h), uintptr(unsafe.Pointer(&session))); ok == 0 {
		return err
	}
	if expected == 0 || session != expected || desktop.SingleConsole() != expected {
		return desktop.ErrSession
	}
	return nil
}

func ListenWorker(ctx context.Context) (*LocalEndpoint, error) {
	sid, _, _, err := windows.LookupSID("", `NT SERVICE\`+workerService)
	if err != nil {
		return nil, err
	}
	return listenLocal(ctx, workerPipe, sid, servicePeer(workerService, `NT AUTHORITY\LocalService`), false, 0)
}

func ListenDesktop(ctx context.Context, userSID string, sessionID uint32, console bool) (*LocalEndpoint, error) {
	sid, err := windows.StringToSid(userSID)
	if err != nil || sessionID == 0 || sessionID == ^uint32(0) {
		return nil, desktopTargetFailure("target_invalid", err)
	}
	_, _, kind, err := sid.LookupAccount("")
	if err != nil {
		return nil, desktopTargetFailure("target_lookup", err)
	}
	if kind != windows.SidTypeUser {
		return nil, desktopTargetFailure("target_type", nil)
	}
	if console {
		return listenLocal(ctx, desktopPipe, sid, nil, true, sessionID)
	}
	return listenLocal(ctx, desktopPipe, sid, desktopPeer(sessionID), true, 0)
}

func desktopTargetFailure(stage string, err error) error {
	// These checks have always returned a generic error. A failed lookup
	// must not trigger the listener's access-denied handover retries.
	return &desktop.Failure{Stage: stage, Win32: desktop.Win32Code(err)}
}

func desktopPeer(sessionID uint32) peerCheck {
	return func(pid uint32) bool {
		var id uint32
		return sessionID != 0 && windows.ProcessIdToSessionId(pid, &id) == nil && id == sessionID
	}
}

func listenLocal(ctx context.Context, path string, peer *windows.SID, check peerCheck, isDesktop bool, console uint32) (*LocalEndpoint, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		if isDesktop {
			return nil, desktop.NewFailure("pipe_token", err)
		}
		return nil, err
	}
	// go-winio also sets FILE_PIPE_REJECT_REMOTE_CLIENTS.
	acl := fmt.Sprintf("D:P(A;;GA;;;%s)(A;;0x%x;;;%s)", user.User.Sid.String(), pipeAccess, peer.String())
	l, err := winio.ListenPipe(path, &winio.PipeConfig{SecurityDescriptor: acl})
	if err != nil {
		if isDesktop {
			return nil, desktop.NewFailure("pipe_listen", err)
		}
		return nil, err
	}
	e := &LocalEndpoint{desktop: isDesktop, changes: make(chan struct{}, 1)}
	go func() {
		defer l.Close()
		stop := context.AfterFunc(ctx, func() { l.Close() })
		defer stop()
		for ctx.Err() == nil {
			c, err := l.Accept()
			if err != nil {
				return
			}
			seen := time.Now().UnixNano()
			handle, pid, err := pipePeer(c, true)
			if isDesktop && console != 0 {
				if err == nil {
					err = checkConsolePeer(handle, console)
				}
				if err != nil {
					e.mu.Lock()
					e.consoleFailure = desktop.NewFailure("pipe_console_peer", err)
					e.changedLocked()
					e.mu.Unlock()
				}
			} else if err == nil && !check(pid) {
				c.Close()
				continue
			}
			if err == nil {
				e.accept(ctx, c, pid, seen)
			}
			c.Close()
		}
	}()
	return e, nil
}

func RunDesktopClient(ctx context.Context, execute LocalExecute, checkSession func() error) error {
	return RunDesktopClientWithCodex(ctx, execute, checkSession, nil, nil)
}

// RunDesktopClientWithCodex reads existing adapter state. It never discovers
// tools or credentials. Changes coalesce and are owned by this client.
func RunDesktopClientWithCodex(ctx context.Context, execute LocalExecute, checkSession func() error, codexReady func() bool, changes <-chan struct{}) error {
	controller := servicePeer(controlService, `NT SERVICE\`+controlService)
	// Each task uses a fresh connection. Revalidate before every handshake.
	check := func(pid uint32) bool {
		return controller(pid) && checkSession != nil && checkSession() == nil
	}
	return runLocalClient(ctx, desktopPipe, check, true, execute, codexSource{codexReady, changes})
}

func RunWorkerClient(ctx context.Context, execute LocalExecute) error {
	return runLocalClient(ctx, workerPipe, servicePeer(controlService, `NT SERVICE\`+controlService), false, execute)
}

func runLocalClient(ctx context.Context, path string, check peerCheck, desktop bool, execute LocalExecute, sources ...codexSource) error {
	var source codexSource
	if desktop && len(sources) != 0 {
		source = sources[0]
	}
	delay := 100 * time.Millisecond
	for ctx.Err() == nil {
		dial, cancel := context.WithTimeout(ctx, 3*time.Second)
		c, err := winio.DialPipeAccess(dial, path, pipeAccess)
		cancel()
		if err == nil {
			if _, pid, err := pipePeer(c, false); err == nil && check(pid) {
				serveLocal(ctx, c, desktop, execute, source)
				delay = 100 * time.Millisecond
			}
			c.Close()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
			delay = min(3*time.Second, 2*delay)
		}
	}
	return nil
}
