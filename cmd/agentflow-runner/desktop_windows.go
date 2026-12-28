package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/runner"
)

// desktopCLI is the scheduled task entry, independent of the platform daemon.
func desktopCLI(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runDesktop(ctx, args, desktop.CheckCurrent, func(ctx context.Context) error {
		return runner.RunDesktopClient(ctx, desktopExecutor(args[1], desktop.CheckCurrent))
	})
}

// A client may reconnect within one process. Recheck immediately before
// starting the script as well as when subscribing to session changes.
func desktopExecutor(sid string, check func(string) (desktop.Session, error)) runner.LocalExecute {
	return func(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (runner.CompleteRequest, error) {
		if _, err := check(sid); err != nil {
			return runner.CompleteRequest{}, err
		}
		return runner.RunDesktopTask(ctx, task, emit)
	}
}

func runDesktop(ctx context.Context, args []string, check func(string) (desktop.Session, error), connect func(context.Context) error) int {
	if len(args) != 2 || args[0] != "-"+desktop.UserSIDFlag || !strings.HasPrefix(args[1], "S-1-") {
		fmt.Fprintln(os.Stderr, "usage: desktop -desktop-user-sid <SID>")
		return 2
	}
	err := desktop.WithSession(ctx, func() (desktop.Session, error) { return check(args[1]) }, connect)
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
