package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const CodexExeFlag = "desktop-codex-exe"

// ValidCodexExe checks the local path syntax only. The interactive user
// checks the installed tool after entering the designated session.
func ValidCodexExe(path string) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return false
	}
	drive := volume[0]
	if !(drive >= 'A' && drive <= 'Z' || drive >= 'a' && drive <= 'z') {
		return false
	}
	return filepath.IsAbs(path) && strings.EqualFold(filepath.Ext(path), ".exe") &&
		!strings.ContainsAny(path, "\"\x00\r\n")
}

// TaskArgs is shared by the service command line and the scheduled action.
func TaskArgs(sid, codexExe string) []string {
	args := []string{"-" + UserSIDFlag, sid}
	if codexExe != "" {
		args = append(args, "-"+CodexExeFlag, codexExe)
	}
	return args
}

// Install registers only a new task. A name collision must be reconciled by
// the installer, never silently overwritten. Call StartCurrent after the
// controller is listening. The executable must already be at its final path.
func Install(ctx context.Context, userSID, codexExe string) error {
	sid, err := parseUser(userSID)
	if err != nil {
		return err
	}
	_, _, kind, err := sid.LookupAccount("")
	if err != nil {
		return fmt.Errorf("resolve desktop user: %w", err)
	}
	if kind != windows.SidTypeUser {
		return ErrUser
	}
	return schedule(ctx, userSID, codexExe, 0, registerTask)
}

// StartCurrent requests activation, not readiness. ErrWaiting or ErrLocked
// leaves the logon/unlock triggers installed. Only the pipe can prove readiness.
func StartCurrent(ctx context.Context, userSID, codexExe string, console uint32) (Session, error) {
	s, err := Select(userSID)
	if err != nil {
		return Session{}, err
	}
	if console != 0 && (s != (Session{ID: console}) || SingleConsole() != console) {
		return Session{}, ErrSession
	}
	if err = schedule(ctx, userSID, codexExe, s.ID, startTask); err != nil {
		return Session{}, err
	}
	return s, nil
}

// StopCurrent is an installer operation after the controller has drained.
// Keep the logon task installed and never stop a conflicting definition.
func StopCurrent(ctx context.Context, userSID, codexExe string) error {
	if _, err := parseUser(userSID); err != nil {
		return err
	}
	return schedule(ctx, userSID, codexExe, 0, stopTask)
}

func taskEnvironment(exe, sid, codexExe string, id uint32) []string {
	args := windows.ComposeCommandLine(append([]string{"desktop"}, TaskArgs(sid, codexExe)...))
	return append(os.Environ(), "AF_DESKTOP_SID="+sid, "AF_DESKTOP_EXE="+exe,
		"AF_DESKTOP_ARGS="+args, "AF_DESKTOP_SESSION="+strconv.FormatUint(uint64(id), 10))
}

func schedulerCommand(ctx context.Context, system, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Dir = system
	return cmd
}

func schedule(ctx context.Context, sid, codexExe string, id uint32, action string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := schedulerCommand(ctx, system, connectScheduler+action)
	cmd.Env = taskEnvironment(exe, sid, codexExe, id)
	err = cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("desktop scheduler outcome unknown: %w", ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 5:
			return fmt.Errorf("desktop scheduler: %w", windows.ERROR_ACCESS_DENIED)
		case 80:
			return fmt.Errorf("desktop task already exists: %w", windows.ERROR_FILE_EXISTS)
		case 87:
			return errors.New("desktop task configuration mismatch")
		}
	}
	if err != nil {
		return fmt.Errorf("desktop scheduler session %d: %w", id, err)
	}
	return nil
}

// Fixed COM calls only. Installation data is never parsed as PowerShell code.
// The action receives no platform state or credentials.
const connectScheduler = `
$ErrorActionPreference = 'Stop'
trap {
    $code = $_.Exception.GetBaseException().HResult -band 65535
    if (!$code) { exit 1 }
    exit $code
}
$scheduler = New-Object -ComObject Schedule.Service
$scheduler.Connect()
$folder = $scheduler.GetFolder('\')
$name = 'AgentFlowRunnerDesktop'
$sid = $env:AF_DESKTOP_SID
$exe = $env:AF_DESKTOP_EXE
$argsDesktop = $env:AF_DESKTOP_ARGS
`

const taskDefinition = `
$d = $scheduler.NewTask(0)
$d.Principal.UserId = $sid
$d.Principal.LogonType = 3
$d.Principal.RunLevel = 0
$d.Settings.MultipleInstances = 2
$d.Settings.ExecutionTimeLimit = 'PT0S'
$d.Settings.DisallowStartIfOnBatteries = $false
$d.Settings.StopIfGoingOnBatteries = $false
$d.Settings.AllowDemandStart = $true
$d.Triggers.Create(9).UserId = $sid
foreach ($change in 1,3,8) {
    $t = $d.Triggers.Create(11)
    $t.UserId = $sid
    $t.StateChange = $change
}
$a = $d.Actions.Create(0)
$a.Path = $exe
$a.Arguments = $argsDesktop
$a.WorkingDirectory = [IO.Path]::GetDirectoryName($exe)
`

const registerTask = taskDefinition + `
$null = $folder.RegisterTaskDefinition($name,$d,2,$sid,$null,3,$null)
`

const checkedTask = `
$task = $folder.GetTask($name)
$d = $task.Definition
$p = $d.Principal
$user = $p.UserId
if ($user -ne $sid) {
    $user = ([Security.Principal.NTAccount]::new($user)).Translate([Security.Principal.SecurityIdentifier]).Value
}
if ($user -ne $sid -or $p.LogonType -ne 3 -or $p.RunLevel -ne 0 -or $d.Actions.Count -ne 1) { exit 87 }
$a = $d.Actions.Item(1)
if ($a.Type -ne 0 -or $a.Path -ne $exe -or $a.Arguments -cne $argsDesktop -or $a.WorkingDirectory -ne [IO.Path]::GetDirectoryName($exe)) { exit 87 }
`

const startTask = checkedTask + `
$id = [int]$env:AF_DESKTOP_SESSION
if ($id -le 0) { exit 87 }
if ($task.State -notin 2,3,4) { throw 'desktop task is disabled or unavailable' }
if ($task.State -eq 3) { $null = $task.RunEx($null,12,$id,$sid) }
`

const stopTask = checkedTask + `
if ($task.State -in 2,4) {
    $task.Stop(0)
    for ($i=0; $i -lt 20 -and $task.State -in 2,4; $i++) {
        Start-Sleep -Milliseconds 100
        $task = $folder.GetTask($name)
    }
}
if ($task.State -notin 1,3) { throw 'desktop task stop unconfirmed' }
`
