package desktop

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func IsWaiting(err error) bool {
	return errors.Is(err, ErrWaiting) || errors.Is(err, ErrLocked) || errors.Is(err, ErrAmbiguous) || errors.Is(err, ErrSession)
}

const (
	wmSessionChange = 0x02b1
	wmClientDone    = 0x8001
	wmLeave         = 0x8002
)

var (
	user32      = windows.NewLazySystemDLL("user32.dll")
	common      = windows.NewLazySystemDLL("comctl32.dll")
	wts         = windows.NewLazySystemDLL("wtsapi32.dll")
	post        = user32.NewProc("PostMessageW")
	defSubclass = common.NewProc("DefSubclassProc")
	sessionProc = windows.NewCallback(sessionChange)
)

// The callback runs only on our own hidden window's thread. A lock,
// disconnect or logoff ends this generation. Task Scheduler handles reentry.
func sessionChange(hwnd, msg, event, id, subclass, session uintptr) uintptr {
	if msg == wmSessionChange && id == session {
		switch event {
		case windows.WTS_SESSION_LOCK, windows.WTS_SESSION_LOGOFF, windows.WTS_CONSOLE_DISCONNECT, windows.WTS_REMOTE_DISCONNECT:
			post.Call(hwnd, wmLeave, 0, 0)
		}
	}
	r, _, _ := defSubclass.Call(hwnd, msg, event, id)
	return r
}

// WithSession checks the caller before creating any window and again after
// subscribing, closing the race between initial selection and notification.
func WithSession(parent context.Context, check func() (Session, error), client func(context.Context) error) error {
	s, err := check()
	if err != nil {
		return err
	}
	if s.ID == 0 {
		return ErrSession
	}
	return withNotificationWindow(s, func(hwnd uintptr) error {
		again, err := check()
		if err != nil {
			return err
		}
		if again != s {
			return ErrSession
		}
		if parent.Err() != nil {
			return nil
		}
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			err := client(ctx)
			post.Call(hwnd, wmClientDone, 0, 0)
			done <- err
		}()
		err = waitForLeave(hwnd)
		cancel()
		if clientErr := <-done; clientErr != nil && !errors.Is(clientErr, context.Canceled) {
			return clientErr
		}
		return err
	})
}

func withNotificationWindow(s Session, run func(uintptr) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := windows.UTF16PtrFromString("STATIC")
	// HWND_MESSAGE: no visible surface, focus, or desktop enumeration.
	hwnd, _, err := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	if hwnd == 0 {
		return fmt.Errorf("desktop event window: %w", err)
	}
	defer user32.NewProc("DestroyWindow").Call(hwnd)
	if ok, _, _ := common.NewProc("SetWindowSubclass").Call(hwnd, sessionProc, 1, uintptr(s.ID)); ok == 0 {
		return errors.New("desktop message handler unavailable")
	}
	defer common.NewProc("RemoveWindowSubclass").Call(hwnd, sessionProc, 1)
	if ok, _, err := wts.NewProc("WTSRegisterSessionNotification").Call(hwnd, 0); ok == 0 {
		return fmt.Errorf("desktop session notifications: %w", err)
	}
	defer wts.NewProc("WTSUnRegisterSessionNotification").Call(hwnd)
	return run(hwnd)
}

func waitForLeave(hwnd uintptr) error {
	var m struct {
		window         uintptr
		message        uint32
		wparam, lparam uintptr
		time           uint32
		x, y           int32
		private        uint32
	}
	get, dispatch := user32.NewProc("GetMessageW"), user32.NewProc("DispatchMessageW")
	for {
		r, _, err := get.Call(uintptr(unsafe.Pointer(&m)), hwnd, 0, 0)
		if int32(r) < 0 {
			return fmt.Errorf("desktop events: %w", err)
		}
		if r == 0 || m.message == wmClientDone {
			return nil
		}
		if m.message == wmLeave {
			return ErrWaiting
		}
		dispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
}
