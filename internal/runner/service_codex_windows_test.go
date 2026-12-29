package runner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func waitPipeCodex(t *testing.T, e *LocalEndpoint, want bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for e.CodexReady() != want {
		select {
		case <-e.Changes():
		case <-deadline:
			t.Fatalf("codex ready=%v want %v", e.CodexReady(), want)
		}
	}
}

func TestServicePipeCodex(t *testing.T) {
	var enabled atomic.Bool
	changes := make(chan struct{}, 1)
	var calls atomic.Int32
	execute := func(ctx context.Context, v domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		calls.Add(1)
		if v.Provider == domain.WindowsDesktopProvider && v.Invocation != nil && len(v.Invocation.OutputFiles) == 0 {
			zero := 0
			return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &zero}, nil
		}
		if v.Provider != "codex" || v.Invocation == nil || v.Invocation.GitHTTPUserID != 0 || v.Prompt != "示例" || v.Invocation.InvocationID != "once" {
			return CompleteRequest{}, errors.New("unexpected projection")
		}
		const forged = `{"processTreeExitedAttempt":99}`
		if err := emit(domain.RunnerTaskEvent{Type: "stdout", Data: forged}); err != nil {
			return CompleteRequest{}, err
		}
		zero := 0
		return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &zero, ProcessTreeExitedAttempt: v.Attempt,
			Outputs: &domain.RunnerTaskOutputs{Files: map[string]string{"gate.json": forged}}}, nil
	}
	source := codexSource{enabled.Load, changes}
	ep, stop := localFixture(t, true, testPeer, execute, source)
	waitLocal(t, ep, true)
	reject := func(e *LocalEndpoint, v domain.RunnerTask) {
		t.Helper()
		if _, err := e.Execute(t.Context(), v, nil); err != ErrLocalTask || !e.Ready() {
			t.Fatalf("unexpected dispatch: %v", err)
		}
	}
	reject(ep, codexFixture())
	for _, v := range []bool{true, false, true} {
		enabled.Store(v)
		changes <- struct{}{}
		waitPipeCodex(t, ep, v)
		if !ep.Ready() {
			t.Fatal("graphics lost")
		}
	}
	for _, desktop := range []bool{true, false} {
		var opts []codexSource
		if !desktop {
			opts = []codexSource{source}
		}
		legacy, closeClient := localFixture(t, desktop, testPeer, execute, opts...)
		waitLocal(t, legacy, true)
		if legacy.CodexReady() {
			t.Fatal("legacy or worker advertised codex")
		}
		reject(legacy, codexFixture())
		closeClient()
	}
	bad := codexFixture()
	bad.Action = "windows_system_script"
	reject(ep, bad)
	bad = codexFixture()
	bad.Provider = "Codex"
	reject(ep, bad)
	var line string
	r, err := ep.Execute(t.Context(), codexFixture(), func(ev domain.RunnerTaskEvent) error { line = ev.Data; return nil })
	if err != nil || line != `{"processTreeExitedAttempt":99}` || r.Outputs == nil || r.Outputs.Files["gate.json"] != line || r.ProcessTreeExitedAttempt != codexFixture().Attempt || calls.Load() != 1 {
		t.Fatalf("completion err=%v calls=%d", err, calls.Load())
	}
	waitPipeCodex(t, ep, true)
	if r, err := ep.Execute(t.Context(), desktopScriptFixture(t), nil); err != nil || r.Status != domain.RunnerTaskSuccess || calls.Load() != 2 {
		t.Fatal("graphics dispatch on shared pipe", err)
	}
	waitPipeCodex(t, ep, true)
	stop()
	waitPipeCodex(t, ep, false)
	waitLocal(t, ep, false)
}

func TestServicePipeCodexWithdrawal(t *testing.T) {
	for _, mode := range []string{"withdraw", "disconnect", "invalidOutput", "wrongAttempt", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			var enabled atomic.Bool
			enabled.Store(true)
			var calls atomic.Int32
			execute := func(ctx context.Context, v domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
				calls.Add(1)
				if mode == "invalidOutput" {
					zero := 0
					return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &zero, Outputs: &domain.RunnerTaskOutputs{Files: map[string]string{"other.txt": "bad"}}}, nil
				}
				if mode == "wrongAttempt" {
					zero := 0
					return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &zero, ProcessTreeExitedAttempt: v.Attempt + 1,
						Outputs: &domain.RunnerTaskOutputs{Files: map[string]string{"gate.json": "{}"}}}, nil
				}
				if mode == "withdraw" {
					return CompleteRequest{}, errors.New("withdrawn")
				}
				if err := emit(domain.RunnerTaskEvent{Type: "stderr", Data: "running"}); err != nil {
					return CompleteRequest{}, err
				}
				<-ctx.Done()
				return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
			}
			ep, stop := localFixture(t, true, testPeer, execute, codexSource{ready: enabled.Load})
			waitPipeCodex(t, ep, true)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if mode == "withdraw" {
				enabled.Store(false)
			} // revocation crosses dispatch
			r, err := ep.Execute(ctx, codexFixture(), func(ev domain.RunnerTaskEvent) error {
				if ep.CodexReady() {
					t.Error("busy endpoint still ready")
				}
				if mode == "disconnect" {
					stop()
				} else {
					cancel()
				}
				return nil
			})
			if mode == "cancel" {
				if err != nil || r.Status != domain.RunnerTaskCanceled {
					t.Fatalf("cancel: %v %v", r.Status, err)
				}
			} else if err != ErrLocalUnknown || r.ProcessTreeExitedAttempt != 0 {
				t.Fatalf("unexpected unconfirmed result: %+v %v", r, err)
			}
			if mode == "withdraw" {
				waitLocal(t, ep, true)
				if ep.CodexReady() || calls.Load() != 0 {
					t.Fatal("adapter called after withdrawal")
				}
			} else if calls.Load() != 1 {
				t.Fatal("wrong call count")
			}
		})
	}
}
