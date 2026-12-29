package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWindowsRunnerProcessTreeExit(t *testing.T) {
	for _, mode := range []string{"failed", "canceled", "unstarted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			workspace := t.TempDir()
			command := CommandSpec{Provider: "codex", Argv: []string{os.Args[0], "-test.run=^TestWindowsProcessExitHelper$", "--", mode}}
			if mode == "unstarted" {
				cancel()
			}
			_, dockerExit, exited, err := ExecRunnerCommandWithProcessTreeExit(ctx, &localSandbox{workspace: workspace}, command, func(event domain.TelemetryEvent) {
				if mode == "canceled" && event.Name == "process.stdout" && strings.TrimSpace(event.Message) == "ready" {
					cancel()
				}
			})
			if dockerExit != "" || exited != (mode != "unstarted") {
				t.Fatalf("Job exit=%v, Docker exit=%q, err=%v", exited, dockerExit, err)
			}
			if mode == "unstarted" {
				if !errors.Is(err, errProcessNotStarted) {
					t.Fatalf("expected unstarted process, got %v", err)
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("original process exit error missing: %v", err)
			}
			if mode == "failed" && exit.ExitCode() != 7 {
				t.Fatalf("expected exit code 7, got %d", exit.ExitCode())
			}
			if mode == "canceled" && (!errors.Is(ctx.Err(), context.Canceled) || exit.ExitCode() != 1) {
				t.Fatalf("planned cancellation was not observed: context=%v, exit=%d", ctx.Err(), exit.ExitCode())
			}
		})
	}
}

func TestWindowsProcessExitHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "failed":
		os.Exit(7)
	case "canceled":
		fmt.Println("ready")
		time.Sleep(12 * time.Second)
		os.Exit(8)
	}
}
