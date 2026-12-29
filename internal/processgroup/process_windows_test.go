package processgroup

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestWindowsProcessTreeCancellation verifies cancellation reaches a real child process.
func TestWindowsProcessTreeCancellation(t *testing.T) {
	for _, mode := range []string{"parent", "parent-exit"} {
		t.Run(mode, func(t *testing.T) { testWindowsProcessTreeCancellation(t, mode) })
	}
}

func testWindowsProcessTreeCancellation(t *testing.T, mode string) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsProcessTreeHelper$")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Env = []string{"LOOPFORGE_PROCESS_TREE_TEST=" + mode}
	var releaseRoot io.WriteCloser
	if mode == "parent-exit" {
		var err error
		releaseRoot, err = cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer releaseRoot.Close()
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var exited bool
	cleanup, err := StartWithExitObservation(cmd, &exited)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	waited := false
	defer func() {
		if !waited {
			_ = Kill(cmd.Process.Pid)
			_ = cmd.Wait()
		}
	}()
	childReady := make(chan string, 1)
	drained := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		if scanner.Scan() {
			childReady <- scanner.Text()
		} else {
			childReady <- ""
		}
		for scanner.Scan() {
		}
		drained <- scanner.Err()
	}()
	var childPID int
	select {
	case line := <-childReady:
		childPID, err = strconv.Atoi(strings.TrimSpace(line))
		if err != nil || childPID <= 0 {
			t.Fatalf("invalid child process id %q: %v", line, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("helper did not start its child")
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(childPID))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	if status, err := windows.WaitForSingleObject(child, 0); err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("child was not live before releasing the Job: %d, %v", status, err)
	}
	if mode == "parent" {
		processJobs.Lock()
		job := processJobs.items[cmd.Process.Pid]
		processJobs.Unlock()
		if job == 0 || waitForJobExit(job, time.Millisecond) {
			t.Fatal("an active Job must time out without confirming exit")
		}
		if err := Kill(cmd.Process.Pid); err != nil {
			t.Fatal(err)
		}
	} else if err := releaseRoot.Close(); err != nil {
		t.Fatal(err)
	}
	// The child inherits stdout, so this reaches EOF only after the job is reaped.
	select {
	case err := <-drained:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a descendant kept the stdout pipe open")
	}
	err = cmd.Wait()
	waited = true
	if (err == nil) != (mode == "parent-exit") {
		t.Fatalf("unexpected parent exit for %s: %v", mode, err)
	}
	cleanup()
	if !exited {
		t.Fatal("the original Job did not confirm all process exits")
	}
	if status, err := windows.WaitForSingleObject(child, 0); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Logf("child handle not yet signaled just after Job became empty: %d, %v", status, err)
		if status, err := windows.WaitForSingleObject(child, 5000); err != nil || status != windows.WAIT_OBJECT_0 {
			t.Fatalf("Job left the child alive: %d, %v", status, err)
		}
	}
}

func TestWindowsProcessTreeExitUnknownOnInvalidJob(t *testing.T) {
	if waitForJobExit(windows.InvalidHandle, time.Second) {
		t.Fatal("an unavailable Job must not confirm exit")
	}
}

func TestWindowsProcessKillLeavesUnownedProcessAlive(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsProcessTreeHelper$")
	cmd.Env = []string{"LOOPFORGE_PROCESS_TREE_TEST=child"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	if err := Kill(cmd.Process.Pid); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("unowned process must be rejected: %v", err)
	}
	if !testProcessAlive(cmd.Process.Pid) {
		t.Fatal("unowned process was terminated")
	}
}

// TestWindowsProcessTreeHelper creates a deterministic parent and child without external tools.
func TestWindowsProcessTreeHelper(t *testing.T) {
	switch os.Getenv("LOOPFORGE_PROCESS_TREE_TEST") {
	case "parent", "parent-exit":
		child := exec.Command(os.Args[0], "-test.run=^TestWindowsProcessTreeHelper$")
		child.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		child.Env = []string{"LOOPFORGE_PROCESS_TREE_TEST=child"}
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			fmt.Println("failed")
			os.Exit(2)
		}
		fmt.Println(child.Process.Pid)
		if os.Getenv("LOOPFORGE_PROCESS_TREE_TEST") == "parent-exit" {
			_, _ = io.Copy(io.Discard, os.Stdin)
			return
		}
		_ = child.Wait()
		os.Exit(3)
	case "child":
		time.Sleep(30 * time.Second)
		os.Exit(4)
	}
}

// testProcessAlive checks the native process handle instead of Unix signal zero.
func testProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 0)
	return err == nil && status == uint32(windows.WAIT_TIMEOUT)
}
