package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/runner"
	"agentflow/internal/runtime"
	"golang.org/x/sys/windows"
)

func TestDesktopRechecksBeforeScript(t *testing.T) {
	for _, want := range []error{desktop.ErrLocked, desktop.ErrElevated, desktop.ErrSession, desktop.ErrUser, nil} {
		exec := runner.NewDesktopExecutor(func() error { return want }, nil, nil)
		got, err := exec(t.Context(), domain.RunnerTask{Provider: "terminal"}, nil)
		if err != want || got.ExitCode != nil || (want == nil && got.Status != domain.RunnerTaskFailed) {
			t.Fatal(got, err)
		}
	}
}

func TestDesktopEntry(t *testing.T) {
	const sid = "S-1-5-21-111-222-333-1001"
	args := []string{"-desktop-user-sid", sid}
	for _, bad := range [][]string{
		nil, {"-server", "invalid"}, {args[0], sid, "-desktop-codex-exe"},
		{args[0], sid, "-desktop-codex-exe", "codex.exe"}, {args[0], sid, "-desktop-codex-exe", ""},
		{args[0], sid, "-token", "synthetic"},
	} {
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
		got := runDesktop(t.Context(), desktop.TaskArgs(sid, `C:\工具 目录\codex.exe`), func(got string) (desktop.Session, error) {
			if got != sid {
				t.Fatal("wrong target")
			}
			return desktop.Session{}, tc.err
		}, desktopClient{})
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
		}, desktopClient{graphics: func(ctx context.Context, _ runner.LocalExecute, _ func() error) error {
			called <- true
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}})
		cancel()
		if count != 2 || (changed && (got != 3 || len(called) != 0)) || (!changed && (got != 0 || len(called) != 1)) {
			t.Fatal(count, changed, got, len(called))
		}
	}
}

func TestDesktopCodexEntry(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	const sid = "S-1-5-21-111-222-333-1001"
	const exe = `C:\工具 目录\codex.exe`
	for _, mode := range []string{"field", "ready", "unavailable", "locked", "stop", "invalidHome"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var probes, connections atomic.Int32
			var locked atomic.Bool
			check := func(target string) (desktop.Session, error) {
				if target != sid {
					return desktop.Session{}, desktop.ErrUser
				}
				if locked.Load() {
					return desktop.Session{}, desktop.ErrLocked
				}
				return desktop.Session{ID: 1}, nil
			}
			binary := exe
			if mode == "field" {
				binary = ""
			}
			if mode == "invalidHome" {
				t.Setenv("CODEX_HOME", "relative")
			}
			started, release := make(chan struct{}), make(chan struct{})
			var snapshot func() bool
			client := desktopClient{
				graphics: func(ctx context.Context, execute runner.LocalExecute, recheck func() error) error {
					connections.Add(1)
					if mode != "field" || recheck() != nil {
						return errors.New("missing development path")
					}
					locked.Store(true)
					_, err := execute(ctx, domain.RunnerTask{Provider: domain.WindowsDesktopProvider}, nil)
					if !errors.Is(err, desktop.ErrLocked) || ctx.Err() == nil {
						return errors.New("script did not recheck session")
					}
					return nil
				},
				probe: func(ctx context.Context, cli *runtime.DesktopCodex) bool {
					if probes.Add(1) != 1 || cli.Binary() != exe {
						t.Error("unexpected probe")
						return false
					}
					close(started)
					select {
					case <-ctx.Done():
						return false
					case <-release:
					}
					if mode == "locked" {
						locked.Store(true)
					}
					return mode != "unavailable"
				},
				development: func(ctx context.Context, execute runner.LocalExecute, recheck func() error, ready func() bool, changes <-chan struct{}) error {
					connections.Add(1)
					if mode == "field" {
						return errors.New("development on field machine")
					}
					snapshot = ready
					if mode == "invalidHome" {
						select {
						case <-changes:
							if ready() || probes.Load() != 0 {
								return errors.New("invalid environment probed")
							}
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-started:
					}
					if ready() {
						return errors.New("announced before probe")
					}
					r, err := execute(ctx, domain.RunnerTask{Provider: "codex"}, nil)
					if err != nil || r.Status != domain.RunnerTaskFailed {
						return errors.New("accepted before probe")
					}
					if mode == "stop" {
						return nil
					}
					close(release)
					if mode == "locked" {
						<-ctx.Done()
						if ready() {
							return errors.New("announced for locked session")
						}
						return nil
					}
					select {
					case <-changes:
					case <-ctx.Done():
						return errors.New("no readiness event")
					}
					if mode == "unavailable" {
						if ready() {
							return errors.New("failed probe advertised")
						}
						return nil
					}
					if !ready() || !ready() {
						return errors.New("missing readiness")
					}
					locked.Store(true)
					if _, err := execute(ctx, domain.RunnerTask{Provider: "codex"}, nil); !errors.Is(err, desktop.ErrLocked) || ready() {
						return errors.New("session not rechecked")
					}
					return nil
				},
			}
			code := runDesktop(ctx, desktop.TaskArgs(sid, binary), check, client)
			if code != 0 || ctx.Err() != nil || connections.Load() != 1 || probes.Load() > 1 || (mode == "field" || mode == "invalidHome") != (probes.Load() == 0) || (snapshot != nil && snapshot()) {
				t.Fatalf("mode=%s code=%d connections=%d probes=%d", mode, code, connections.Load(), probes.Load())
			}
		})
	}
}
