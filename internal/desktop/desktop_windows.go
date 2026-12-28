// Package desktop selects a single interactive Windows session for the runner.
// It does not connect to the platform or start any user tools.
package desktop

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

const UserSIDFlag = "desktop-user-sid"

var (
	ErrUser      = errors.New("desktop requires a designated user SID")
	ErrWaiting   = errors.New("waiting for the designated interactive desktop")
	ErrLocked    = errors.New("designated desktop is locked or lock state is unknown")
	ErrAmbiguous = errors.New("multiple active sessions for the designated user")
	ErrSession   = errors.New("desktop session changed or unsupported")
	ErrElevated  = errors.New("desktop cannot run elevated")
)

type Session struct {
	ID       uint32
	Protocol uint16 // 0 console, 2 RDP
}

const singleUserTS = 0x100 // VER_SUITE_SINGLEUSERTS

// SingleConsole returns a physical console candidate, never its owner or lock state.
func SingleConsole() uint32 {
	return singleConsole(windows.RtlGetVersion().SuiteMask, windows.WTSGetActiveConsoleSessionId())
}

func singleConsole(suite uint16, id uint32) uint32 {
	if suite&singleUserTS == 0 || id == ^uint32(0) {
		return 0
	}
	return id
}

// Failure exposes only a fixed operation and a numeric code to service status.
// The cause preserves the original classification for callers and retries.
type Failure struct {
	Stage string
	Win32 uint32
	cause error
}

func Win32Code(err error) uint32 {
	var code windows.Errno
	errors.As(err, &code)
	return uint32(code)
}

func NewFailure(stage string, err error) *Failure {
	return &Failure{Stage: stage, Win32: Win32Code(err), cause: err}
}

func (f *Failure) Error() string { return f.Stage }
func (f *Failure) Unwrap() error { return f.cause }

func parseUser(raw string) (*windows.SID, error) {
	sid, err := windows.StringToSid(raw)
	if err != nil || !sid.IsValid() || sid.String() != raw ||
		sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinLocalServiceSid) || sid.IsWellKnown(windows.WinNetworkServiceSid) {
		return nil, ErrUser
	}
	return sid, nil
}

// Select is a snapshot, never proof of a connecting client's identity.
// Recheck on session changes and bind the pipe peer to both SID and ID.
func Select(userSID string) (Session, error) {
	sid, err := parseUser(userSID)
	if err != nil {
		return Session{}, err
	}
	var list *windows.WTS_SESSION_INFO
	var count uint32
	if err = windows.WTSEnumerateSessions(0, 0, 1, &list, &count); err != nil {
		return Session{}, NewFailure("session_enumerate", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))
	return selectActive(unsafe.Slice(list, count), func(id uint32) (bool, error) {
		name, err := sessionString(id, 5) // WTSUserName
		if err != nil || name == "" {
			return false, err
		}
		domain, err := sessionString(id, 7) // WTSDomainName
		if err != nil {
			return false, err
		}
		if domain == "" {
			return false, ErrSession
		}
		owner, _, kind, err := windows.LookupSID("", domain+"\\"+name)
		if err != nil {
			return false, NewFailure("session_owner_lookup", err)
		}
		return kind == windows.SidTypeUser && sid.Equals(owner), nil
	}, inspect)
}

func selectActive(list []windows.WTS_SESSION_INFO, matches func(uint32) (bool, error), check func(uint32) (Session, error)) (Session, error) {
	var target uint32
	for _, s := range list {
		if s.SessionID == 0 || s.State != windows.WTSActive {
			continue
		}
		match, err := matches(s.SessionID)
		if err != nil {
			return Session{}, err
		}
		if !match {
			continue
		}
		if target != 0 {
			return Session{}, ErrAmbiguous
		}
		target = s.SessionID
	}
	if target == 0 {
		return Session{}, ErrWaiting
	}
	return check(target)
}

// CheckCurrent runs under the designated user's non-elevated token.
func CheckCurrent(userSID string) (Session, error) {
	sid, err := parseUser(userSID)
	if err != nil {
		return Session{}, err
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return Session{}, fmt.Errorf("desktop token user: %w", err)
	}
	if !sid.Equals(user.User.Sid) {
		return Session{}, ErrUser
	}
	var elevated, n, id uint32
	if err = windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &n); err != nil {
		return Session{}, fmt.Errorf("desktop elevation: %w", err)
	}
	if n != 4 || elevated != 0 {
		return Session{}, ErrElevated
	}
	if err = windows.ProcessIdToSessionId(uint32(os.Getpid()), &id); err != nil {
		return Session{}, err
	}
	if id == 0 {
		return Session{}, ErrSession
	}
	s, err := inspect(id)
	if err != nil || s.Protocol != 0 || windows.RtlGetVersion().SuiteMask&singleUserTS == 0 {
		return s, err
	}
	// The service may see only a physical console ID. Independently resolve
	// the unique unlocked owner before connecting and before executing.
	selected, err := Select(userSID)
	if err != nil {
		return Session{}, err
	}
	if selected != s || SingleConsole() != s.ID {
		return Session{}, ErrSession
	}
	return s, nil
}

var querySession = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

func query(id, class uint32) ([]byte, error) {
	var ptr *byte
	var size uint32
	ok, _, err := querySession.Call(0, uintptr(id), uintptr(class), uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return nil, NewFailure(fmt.Sprintf("session_query_%d", class), err)
	}
	if ptr == nil {
		return nil, ErrSession
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(ptr)))
	return append([]byte(nil), unsafe.Slice(ptr, size)...), nil
}

func sessionString(id, class uint32) (string, error) {
	b, err := query(id, class)
	if err != nil {
		return "", err
	}
	if len(b) < 2 || len(b)%2 != 0 {
		return "", ErrSession
	}
	return windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2)), nil
}

func protocol(id uint32) (uint16, error) {
	b, err := query(id, 16) // WTSClientProtocolType
	if err != nil {
		return 0, err
	}
	if len(b) < 2 {
		return 0, ErrSession
	}
	return *(*uint16)(unsafe.Pointer(&b[0])), nil
}

func inspect(id uint32) (Session, error) {
	proto, err := protocol(id)
	if err != nil {
		return Session{}, err
	}
	b, err := query(id, 25) // WTSSessionInfoEx
	if err != nil {
		return Session{}, err
	}
	return validate(id, proto, b)
}

// WTSINFOEXW starts with Level, alignment padding and the level 1 union
// (aligned to LARGE_INTEGER on Windows x64). Only use its fixed prefix.
func validate(id uint32, proto uint16, b []byte) (Session, error) {
	if id == 0 || (proto != 0 && proto != 2) || len(b) < 20 {
		return Session{}, ErrSession
	}
	info := (*struct{ Level, Padding, ID, State, Flags uint32 })(unsafe.Pointer(&b[0]))
	if info.Level != 1 || info.ID != id || info.State != windows.WTSActive {
		return Session{}, ErrSession
	}
	if info.Flags != 1 {
		return Session{}, ErrLocked
	}
	return Session{ID: id, Protocol: proto}, nil
}
