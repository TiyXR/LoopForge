package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"golang.org/x/sys/windows"
)

var testPipeSequence atomic.Uint64

func localFixture(t *testing.T, desktop bool, check peerCheck, execute LocalExecute) (*LocalEndpoint, context.CancelFunc) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf(`\\.\pipe\AgentFlowRunner.Test.%d.%d`, os.Getpid(), testPipeSequence.Add(1))
	ctx, closeServer := context.WithCancel(t.Context())
	t.Cleanup(closeServer)
	ep, err := listenLocal(ctx, path, user.User.Sid, check, desktop)
	if err != nil {
		t.Fatal(err)
	}
	client, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- runLocalClient(client, path, func(pid uint32) bool { return pid == uint32(os.Getpid()) }, desktop, execute)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("client did not stop")
		}
	})
	return ep, stop
}

func testPeer(pid uint32) bool { return pid == uint32(os.Getpid()) }

func waitLocal(t *testing.T, e *LocalEndpoint, want bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for e.Ready() != want {
		if time.Now().After(deadline) {
			t.Fatalf("ready=%t want %t", e.Ready(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func fixtureTask() domain.RunnerTask {
	return domain.RunnerTask{ID: "task", RunID: "run", NodeID: "node", Attempt: 1, Provider: "terminal", Workspace: `C:\test dir\runs\run\workspace`, Command: "fixture", RunnerID: "target",
		Sandbox:    &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: "windows-direct-p-target", ProjectID: "p", DirectRunnerID: "target", Driver: domain.SandboxDriverWindowsDirect}},
		Invocation: &domain.RunnerInvocation{RunID: "run", NodeID: "node", DirectScriptLanguage: "powershell", ResumeSessionID: "omit"}}
}

func TestServicePipeTaskAndReconnect(t *testing.T) {
	var calls atomic.Int32
	e, stop := localFixture(t, false, testPeer, func(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		calls.Add(1)
		if task.ProjectCredentialEnv != nil || task.Invocation == nil || task.Invocation.ResumeSessionID != "" || task.RunnerID != "target" || task.Command != "fixture" || task.ID != "task" || task.RunID != "run" || task.NodeID != "node" || task.Attempt != 1 {
			t.Error("projection")
		}
		if err := emit(domain.RunnerTaskEvent{Type: "stdout", Data: "sample"}); err != nil {
			return CompleteRequest{}, err
		}
		code := 17
		return CompleteRequest{Status: domain.RunnerTaskFailed, ExitCode: &code}, nil
	})
	waitLocal(t, e, true)
	bad := fixtureTask()
	bad.Action = "windows_system_script"
	if _, err := e.Execute(t.Context(), bad, nil); !errors.Is(err, ErrLocalTask) {
		t.Fatal("system action reached worker")
	}
	var line string
	result, err := e.Execute(t.Context(), fixtureTask(), func(ev domain.RunnerTaskEvent) error { line = ev.Data; return nil })
	if err != nil || line != "sample" || result.ExitCode == nil || *result.ExitCode != 17 || result.Status != "failed" {
		t.Fatalf("result=%+v line=%q err=%v", result, line, err)
	}
	waitLocal(t, e, true)
	stop()
	waitLocal(t, e, false)
	if _, err := e.Execute(t.Context(), fixtureTask(), nil); err != ErrLocalUnavailable {
		t.Fatal("fallback to control")
	}
	if calls.Load() != 1 {
		t.Fatal("task replayed")
	}
}

func TestServicePipeCancellationAndLoss(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprint(lost), func(t *testing.T) {
			ended := make(chan struct{})
			e, stop := localFixture(t, false, testPeer, func(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
				defer close(ended)
				if err := emit(domain.RunnerTaskEvent{Type: "stdout"}); err != nil {
					return CompleteRequest{}, err
				}
				<-ctx.Done()
				return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
			})
			waitLocal(t, e, true)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			result, err := e.Execute(ctx, fixtureTask(), func(domain.RunnerTaskEvent) error {
				if lost {
					stop()
				} else {
					cancel()
				}
				return nil
			})
			if lost && err != ErrLocalUnknown {
				t.Fatalf("loss: %v %+v", err, result)
			}
			if !lost && (err != nil || result.Status != "canceled") {
				t.Fatalf("cancel: %v %+v", err, result)
			}
			select {
			case <-ended:
			case <-time.After(time.Second):
				t.Fatal("executor still active")
			}
		})
	}
}

func TestServicePipeWrongPeerOrMissingAdapter(t *testing.T) {
	var checked atomic.Bool
	wrong, _ := localFixture(t, false, func(pid uint32) bool { checked.Store(testPeer(pid)); return false }, func(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		panic("wrong peer")
	})
	idle, _ := localFixture(t, false, testPeer, nil)
	time.Sleep(300 * time.Millisecond)
	if !checked.Load() || wrong.Connected() || !idle.Connected() || idle.Ready() {
		t.Fatal("unexpected readiness")
	}
	if _, err := ListenDesktop(t.Context(), "S-1-1-0", 1); err == nil {
		t.Fatal("allowed broad desktop SID")
	}
}

func TestServicePipeDesktop(t *testing.T) {
	var session uint32
	pid := uint32(os.Getpid())
	if err := windows.ProcessIdToSessionId(pid, &session); err != nil {
		t.Fatal(err)
	}
	if desktopPeer(0)(pid) || desktopPeer(session+1)(pid) || session != 0 && !desktopPeer(session)(pid) {
		t.Fatal("wrong desktop session")
	}
	e, _ := localFixture(t, true, testPeer, func(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		if task.Prompt != "fixture" || task.Invocation != nil {
			t.Error("desktop projection")
		}
		return CompleteRequest{Status: domain.RunnerTaskSuccess}, nil
	})
	waitLocal(t, e, true)
	task := fixtureTask()
	if _, err := e.Execute(t.Context(), task, nil); err != ErrLocalTask {
		t.Fatal("background reached desktop")
	}
	task.Provider = "codex"
	task.Sandbox = nil
	task.Prompt, task.Command = "fixture", ""
	if r, err := e.Execute(t.Context(), task, nil); err != nil || r.Status != "success" {
		t.Fatal(err)
	}
}

func TestServicePipeBlockedEmitter(t *testing.T) {
	if testing.Short() {
		t.Skip("real cancellation timeout")
	}
	release := make(chan struct{})
	defer close(release)
	canceled := make(chan struct{})
	var calls atomic.Int32
	e, _ := localFixture(t, false, testPeer, func(ctx context.Context, _ domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		calls.Add(1)
		if err := emit(domain.RunnerTaskEvent{Type: "stdout"}); err != nil {
			return CompleteRequest{}, err
		}
		<-ctx.Done()
		close(canceled)
		<-release
		return CompleteRequest{}, ErrLocalUnknown
	})
	waitLocal(t, e, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := e.Execute(ctx, fixtureTask(), func(domain.RunnerTaskEvent) error { close(entered); <-release; return nil })
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("missing output")
	}
	start := time.Now()
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Error("worker did not receive cancellation while output blocked")
	}
	select {
	case err := <-done:
		if err != ErrLocalUnknown || time.Since(start) < 10*time.Second {
			t.Fatalf("unexpected confirmation %v after %v", err, time.Since(start))
		}
	case <-time.After(time.Until(start.Add(12 * time.Second))):
		t.Error("unconfirmed execution still blocked after 12 seconds")
	}
	if calls.Load() != 1 || e.Ready() {
		t.Fatal("unexpected replay or readiness")
	}
}

func TestServicePipeChild(t *testing.T) {
	if os.Getenv("RUNNER_TEST_CHILD_PIPE") != "1" {
		return
	}
	parent := os.Getppid()
	path := fmt.Sprintf(`\\.\pipe\AgentFlowRunner.ChildTest.%d`, parent)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	go func() {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		cancel()
	}()
	if err := runLocalClient(ctx, path, func(pid uint32) bool { return int(pid) == parent }, false, nil); err != nil {
		t.Fatal(err)
	}
}

func TestServicePipeProcessReplacement(t *testing.T) {
	if os.Getenv("RUNNER_TEST_CHILD_PIPE") == "1" {
		return
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf(`\\.\pipe\AgentFlowRunner.ChildTest.%d`, os.Getpid())
	e, err := listenLocal(t.Context(), path, user.User.Sid, func(pid uint32) bool { return pid != uint32(os.Getpid()) }, false)
	if err != nil {
		t.Fatal(err)
	}
	waitPeer := func(want uint32) {
		t.Helper()
		select {
		case <-e.Changes():
			got, seen, ready := e.Snapshot()
			if got != want || ready || (seen == 0) != (want == 0) {
				t.Fatalf("pid=%d want=%d seen=%d ready=%v", got, want, seen, ready)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no pipe transition")
		}
	}
	for range 2 {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestServicePipeChild$")
		cmd.Env = append(os.Environ(), "RUNNER_TEST_CHILD_PIPE=1")
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Logf("test worker pid=%d", cmd.Process.Pid)
		waitPeer(uint32(cmd.Process.Pid))
		in.Close()
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		waitPeer(0)
	}
}

func TestServicePipeConfirmedWhileBlocked(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	e, _ := localFixture(t, false, testPeer, func(ctx context.Context, _ domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		if err := emit(domain.RunnerTaskEvent{Type: "stdout"}); err != nil {
			return CompleteRequest{}, err
		}
		<-ctx.Done()
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	})
	waitLocal(t, e, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		result, err := e.Execute(ctx, fixtureTask(), func(domain.RunnerTaskEvent) error { cancel(); <-release; return nil })
		done <- err == nil && result.Status == domain.RunnerTaskCanceled
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("lost confirmation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked confirmation")
	}
}
