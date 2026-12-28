package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"

	"agentflow/internal/desktop"
	"agentflow/internal/runner"
	"agentflow/internal/runtime"
)

// desktopCLI is the scheduled task entry, independent of the platform daemon.
func desktopCLI(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runDesktop(ctx, args, desktop.CheckCurrent, desktopClient{
		graphics:    runner.RunDesktopClient,
		development: runner.RunDesktopClientWithCodex,
		probe:       desktopCodexAvailable,
	})
}

type desktopClient struct {
	graphics    func(context.Context, runner.LocalExecute, func() error) error
	development func(context.Context, runner.LocalExecute, func() error, func() bool, <-chan struct{}) error
	probe       func(context.Context, *runtime.DesktopCodex) bool
}

func desktopCodexAvailable(ctx context.Context, cli *runtime.DesktopCodex) bool {
	// Only the installed pair and the user's Git are needed alongside Codex.
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "desktop Codex: runner path unavailable")
		return false
	}
	for _, tool := range []struct{ label, path string }{
		{"CLI", cli.Binary()}, {"Git", "git.exe"}, {"Gate", filepath.Join(filepath.Dir(self), "agentflow-gate-mcp.exe")},
	} {
		if _, err := exec.LookPath(tool.path); err != nil {
			fmt.Fprintln(os.Stderr, "desktop Codex:", tool.label, "unavailable")
			return false
		}
	}
	if err := cli.Probe(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "desktop Codex:", err)
		return false
	}
	return true
}

func (c desktopClient) run(ctx context.Context, check func() error, binary string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	checkSession := func() error {
		err := check()
		if err != nil {
			cancel()
		}
		return err
	}
	if binary == "" {
		return c.graphics(ctx, runner.NewDesktopExecutor(checkSession, nil, nil), checkSession)
	}
	// One query per verified session. Reconnects and task checks only sample
	// its result. Keep graphics available while discovery runs or if it fails.
	cli, envErr := runtime.NewDesktopCodex(binary)
	var available atomic.Bool
	ready := func() bool { return ctx.Err() == nil && available.Load() }
	changes := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if ctx.Err() != nil || checkSession() != nil {
			return
		}
		ok := false
		if envErr != nil {
			fmt.Fprintln(os.Stderr, envErr)
		} else {
			ok = c.probe(ctx, cli)
		}
		if ctx.Err() == nil && checkSession() == nil {
			available.Store(ok)
			changes <- struct{}{}
		}
	}()
	err := c.development(ctx, runner.NewDesktopExecutor(checkSession, cli, ready), checkSession, ready, changes)
	cancel()
	<-done
	return err
}

func runDesktop(ctx context.Context, args []string, check func(string) (desktop.Session, error), client desktopClient) int {
	if (len(args) != 2 && len(args) != 4) || args[0] != "-"+desktop.UserSIDFlag || !strings.HasPrefix(args[1], "S-1-") ||
		len(args) == 4 && (args[2] != "-"+desktop.CodexExeFlag || !desktop.ValidCodexExe(args[3])) {
		fmt.Fprintln(os.Stderr, "usage: desktop -desktop-user-sid <SID> [-desktop-codex-exe <absolute path>]")
		return 2
	}
	var binary string
	if len(args) == 4 {
		binary = args[3]
	}
	current := func() (desktop.Session, error) { return check(args[1]) }
	err := desktop.WithSession(ctx, current, func(ctx context.Context) error {
		return client.run(ctx, func() error { _, err := current(); return err }, binary)
	})
	if desktop.IsWaiting(err) {
		fmt.Fprintln(os.Stderr, "waiting for desktop:", err)
		return 3
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
