package runner

import (
	"context"
	"errors"

	"agentflow/internal/domain"
)

const desktopScriptProvider = "windows-desktop"

// ProjectDesktopTask preserves the explicit desktop route on the wire.
// A script or a terminal capability alone never selects an interactive user.
func ProjectDesktopTask(t domain.RunnerTask) (domain.RunnerTask, error) {
	if t.Provider != desktopScriptProvider || t.Action != "" {
		return domain.RunnerTask{}, errors.New("expected an explicit Windows desktop script")
	}
	// The controller retains output declarations and collects workspace files.
	// Keep the claimed invocation intact for its completion and upload paths.
	if t.Invocation != nil {
		inv := *t.Invocation
		inv.OutputFiles, inv.FreshOutputFiles, inv.Artifacts, inv.ArtifactDirectory = nil, nil, nil, ""
		t.Invocation = &inv
	}
	t.Provider = terminalProviderKind
	projected, err := ProjectBackgroundTask(t)
	if err != nil {
		return domain.RunnerTask{}, err
	}
	projected.Provider = desktopScriptProvider
	return projected, nil
}

// RunDesktopTask reuses the local script executor in the current desktop
// process. No worker connection or second platform client is involved.
func RunDesktopTask(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	t, err := ProjectDesktopTask(task)
	if err != nil {
		return backgroundFailure(err.Error()), nil
	}
	t.Provider = terminalProviderKind
	return RunBackgroundScript(ctx, t, emit)
}
