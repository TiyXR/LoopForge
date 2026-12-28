package main

import (
	"context"
	"testing"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"golang.org/x/sys/windows"
)

func TestDesktopRechecksBeforeScript(t *testing.T) {
	const sid = "S-1-5-21-111-222-333-1001"
	for _, want := range []error{desktop.ErrLocked, desktop.ErrElevated, desktop.ErrSession, desktop.ErrUser, nil} {
		exec := desktopExecutor(sid, func(target string) (desktop.Session, error) {
			if target != sid {
				t.Fatal("wrong desktop target")
			}
			return desktop.Session{ID: 1}, want
		})
		got, err := exec(t.Context(), domain.RunnerTask{Provider: "terminal"}, nil)
		if err != want || got.ExitCode != nil || (want == nil && got.Status != domain.RunnerTaskFailed) {
			t.Fatal(got, err)
		}
	}
}

func TestDesktopEntry(t *testing.T) {
	const sid = "S-1-5-21-111-222-333-1001"
	args := []string{"-desktop-user-sid", sid}
	for _, bad := range [][]string{nil, {"-server", "invalid"}, {args[0], sid, "-token", "synthetic"}} {
		if code := desktopCLI(bad); code != 2 {
			t.Fatal(code)
		}
	}
	for _, tc := range []struct {
		err  error
		want int
	}{
		{desktop.ErrLocked, 3}, {desktop.ErrWaiting, 3}, {desktop.ErrAmbiguous, 3}, {desktop.ErrSession, 3},
		{desktop.ErrUser, 1}, {desktop.ErrElevated, 1}, {windows.ERROR_ACCESS_DENIED, 1},
	} {
		got := runDesktop(t.Context(), args, func(got string) (desktop.Session, error) {
			if got != sid {
				t.Fatal("wrong target")
			}
			return desktop.Session{}, tc.err
		}, nil)
		if got != tc.want {
			t.Fatal(tc.err, got)
		}
	}
}

func TestDesktopLifecycle(t *testing.T) {
	args := []string{"-desktop-user-sid", "S-1-5-21-111-222-333-1001"}
	for _, changed := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		count := 0
		called := make(chan bool, 1)
		got := runDesktop(ctx, args, func(string) (desktop.Session, error) {
			count++
			if changed && count == 2 {
				return desktop.Session{ID: 2}, nil
			}
			return desktop.Session{ID: 1}, nil
		}, func(ctx context.Context) error {
			called <- true
			cancel()
			<-ctx.Done()
			return ctx.Err()
		})
		cancel()
		if count != 2 || (changed && (got != 3 || len(called) != 0)) || (!changed && (got != 0 || len(called) != 1)) {
			t.Fatal(count, changed, got, len(called))
		}
	}
}
