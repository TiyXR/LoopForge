package desktop

import (
	"golang.org/x/sys/windows"
	"testing"
)

func TestDesktopPrivateNotifications(t *testing.T) {
	for _, event := range []uintptr{windows.WTS_SESSION_LOCK, windows.WTS_SESSION_LOGOFF, windows.WTS_REMOTE_DISCONNECT, windows.WTS_CONSOLE_DISCONNECT} {
		err := withNotificationWindow(Session{ID: 17}, func(hwnd uintptr) error {
			// Messages addressed solely to this test's own message-only window.
			send := user32.NewProc("SendMessageW")
			send.Call(hwnd, wmSessionChange, event, 18)
			send.Call(hwnd, wmSessionChange, windows.WTS_SESSION_UNLOCK, 17)
			post.Call(hwnd, wmClientDone, 0, 0)
			if err := waitForLeave(hwnd); err != nil {
				t.Fatal("unrelated session or unlock stopped client", err)
			}
			send.Call(hwnd, wmSessionChange, event, 17)
			post.Call(hwnd, wmClientDone, 0, 0)
			return waitForLeave(hwnd)
		})
		if err != ErrWaiting {
			t.Fatalf("event %d: %v", event, err)
		}
	}
}
