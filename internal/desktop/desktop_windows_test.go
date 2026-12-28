package desktop

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestSingleConsole(t *testing.T) {
	if singleConsole(0, 7) != 0 || singleConsole(0x100, 0) != 0 || singleConsole(0x100, ^uint32(0)) != 0 ||
		singleConsole(0x110, 7) != 7 {
		t.Fatal("invalid physical console selection")
	}
}

func TestSelectActive(t *testing.T) {
	list := []windows.WTS_SESSION_INFO{{SessionID: 0}, {SessionID: 1}, {SessionID: 2, State: windows.WTSDisconnected}, {SessionID: 3}, {SessionID: 4}}
	for _, tc := range []struct {
		name string
		ids  map[uint32]bool
		err  error
	}{
		{"other user", nil, ErrWaiting}, {"only disconnected", map[uint32]bool{0: true, 2: true}, ErrWaiting},
		{"target remote", map[uint32]bool{3: true}, nil}, {"ambiguous", map[uint32]bool{1: true, 4: true}, ErrAmbiguous},
		{"access denied", nil, windows.ERROR_ACCESS_DENIED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectActive(list, func(id uint32) (bool, error) {
				if tc.err == windows.ERROR_ACCESS_DENIED {
					return false, tc.err
				}
				return tc.ids[id], nil
			}, func(id uint32) (Session, error) { return Session{id, 2}, nil })
			if !errors.Is(err, tc.err) || (err == nil && got != (Session{3, 2})) || (err != nil && got.ID != 0) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestSessionState(t *testing.T) {
	for _, tc := range []struct {
		proto            uint16
		id, state, flags uint32
		err              error
	}{
		{0, 3, 0, 1, nil}, {2, 3, 0, 1, nil}, {1, 3, 0, 1, ErrSession}, {0, 1, 0, 1, ErrSession}, {0, 3, 4, 1, ErrSession}, {0, 3, 0, 0, ErrLocked}, {0, 3, 0, ^uint32(0), ErrLocked},
	} {
		var b []byte
		for _, v := range []uint32{1, 0, tc.id, tc.state, tc.flags} {
			b = binary.LittleEndian.AppendUint32(b, v)
		}
		if _, err := validate(3, tc.proto, b); !errors.Is(err, tc.err) {
			t.Fatal(tc, err)
		}
	}
	if _, err := validate(3, 0, nil); err != ErrSession {
		t.Fatal(err)
	}
}

const fakeSID = "S-1-5-21-111-222-333-1001"

func TestSID(t *testing.T) {
	for _, s := range []string{"", "invalid", "S-1-5-18", "S-1-5-19", "S-1-5-20", fakeSID + "\x00"} {
		if _, err := parseUser(s); err != ErrUser {
			t.Fatal("unexpected SID accepted")
		}
	}
	if _, err := parseUser(fakeSID); err != nil {
		t.Fatal(err)
	}
}

// Create a real definition in memory only. Never register or run a task.
// The activation branch sees only the synthetic object below.
func TestSchedulerDefinition(t *testing.T) {
	t.Run("graphics", func(t *testing.T) {
		checkSchedulerDefinition(t, "", "desktop -desktop-user-sid "+fakeSID, "")
	})
	t.Run("development", func(t *testing.T) {
		checkSchedulerDefinition(t, `C:\合成 & test\Codex CLI\codex.exe`,
			"desktop -desktop-user-sid "+fakeSID+` -desktop-codex-exe "C:\合成 & test\Codex CLI\codex.exe"`, "")
	})
	t.Run("changedPath", func(t *testing.T) {
		checkSchedulerDefinition(t, `C:\Tools\codex.exe`,
			"desktop -desktop-user-sid "+fakeSID+` -desktop-codex-exe C:\Tools\codex.exe`, `C:\Other\codex.exe`)
	})
}

func checkSchedulerDefinition(t *testing.T, codexExe, expected, changed string) {
	t.Helper()
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	script := connectScheduler + taskDefinition + `
if ($d.Triggers.Count -ne 4 -or $d.Triggers.Item(1).Type -ne 9 -or $d.Principal.UserId -ne $sid -or $d.Settings.ExecutionTimeLimit -ne 'PT0S') { exit 41 }
foreach ($t in $d.Triggers) { if ($t.UserId -ne $sid) { exit 42 } }
if ($a.Arguments -cne $env:EXPECTED_TASK_ARGS) { exit 43 }
$task = [pscustomobject]@{Definition=$d; State=3; Starts=0; Stops=0}
$task | Add-Member ScriptMethod RunEx {
 param($data,$flags,$session,$target)
 if ($flags -ne 12 -or $session -ne 17 -or $target -ne $sid) { throw 'wrong session' }
 $this.Starts++
 $this.State=4
}
$task | Add-Member ScriptMethod Stop {
 param($flags)
 if ($flags -ne 0) { throw 'invalid stop flags' }
 $this.Stops++
 $this.State=3
}
$folder = [pscustomobject]@{}
$folder | Add-Member ScriptMethod GetTask { param($name) return $task }
` + startTask + startTask + stopTask + stopTask + `
if ($task.Starts -ne 1 -or $task.Stops -ne 1) { exit 44 }
`
	if changed != "" {
		script += `$argsDesktop = $env:CHANGED_TASK_ARGS` + startTask
	}
	cmd := schedulerCommand(ctx, system, script)
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags != windows.CREATE_NO_WINDOW {
		t.Fatal("scheduler command must start without a console")
	}
	cmd.Env = append(taskEnvironment(`C:\Synthetic & test\runner.exe`, fakeSID, codexExe, 17),
		"EXPECTED_TASK_ARGS="+expected, "CHANGED_TASK_ARGS=desktop -desktop-user-sid "+fakeSID+" -desktop-codex-exe "+changed)
	if out, err := cmd.CombinedOutput(); err != nil {
		if changed != "" && ctx.Err() == nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 87 {
			return
		}
		t.Fatalf("definition: %v %s", err, out)
	}
	if changed != "" {
		t.Fatal("accepted different Codex path")
	}
}

// A private, invisible STATIC popup. No enumeration or pixel capture.
func TestOwnHiddenWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var id uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &id); err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Skip("no interactive session")
	}
	p, err := protocol(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("session %d protocol %d", id, p)
	user := windows.NewLazySystemDLL("user32.dll")
	class, _ := windows.UTF16PtrFromString("STATIC")
	hwnd, _, err := user.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), 0, 0x80000000, 0, 0, 96, 48, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer user.NewProc("DestroyWindow").Call(hwnd)
	var pid uint32
	var rect [4]int32
	user.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	ok, _, err := user.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	if ok == 0 || pid != uint32(os.Getpid()) || rect != [4]int32{0, 0, 96, 48} {
		t.Fatal(rect, err)
	}
}
