package runtime

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"agentflow/internal/processgroup"
)

// prepareCommandProcess makes local sandbox cancellation include shell and MCP descendants.
func prepareCommandProcess(cmd *exec.Cmd) {
	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return os.ErrProcessDone
			}
			err := processgroup.Kill(cmd.Process.Pid)
			if errors.Is(err, os.ErrProcessDone) {
				// Cancellation can arrive before Start assigns the job.
				return cmd.Process.Kill()
			}
			return err
		}
	}
}

// The Job setup adds its flags later. Keep the normal token and stdio.
func configureConsolelessCLI(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// Every Windows command gets a Job regardless of OwnProcessGroup.
func configureOwnedProcessGroup(cmd *exec.Cmd, newConsole bool) {
	if newConsole {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}
	}
}

func startCommandProcess(cmd *exec.Cmd, exited *bool) (func(), error) {
	return processgroup.StartWithExitObservation(cmd, exited)
}
