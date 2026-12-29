package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// BackgroundWorker is the single local, low-privilege endpoint. Only the
// controller talks to the platform and owns task leases and completion.
type BackgroundWorker interface {
	Ready() bool
	Execute(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error)
}

func (d *Daemon) backgroundReady() bool {
	return d.cfg.Direct && d.cfg.BackgroundWorker != nil && d.cfg.BackgroundWorker.Ready()
}

// ProjectBackgroundTask is shared by both ends of the local transport. Never
// marshal the original claim: it can include repository credentials even for
// workflows without a checkout.
func ProjectBackgroundTask(t domain.RunnerTask) (domain.RunnerTask, error) {
	return projectServiceScript(t, "")
}

func validServiceWorkspace(t domain.RunnerTask) bool {
	return filepath.IsAbs(t.Workspace) && filepath.Clean(t.Workspace) == t.Workspace && filepath.Base(t.Workspace) == "workspace" &&
		filepath.Base(filepath.Dir(t.Workspace)) == t.RunID && filepath.Base(filepath.Dir(filepath.Dir(t.Workspace))) == "runs"
}

func projectServiceScript(t domain.RunnerTask, action string) (domain.RunnerTask, error) {
	inv := t.Invocation
	if goruntime.GOOS != "windows" || t.ID == "" || t.Attempt < 1 || !validWorkspaceOwner(t.RunID) || t.NodeID == "" ||
		t.Action != action || t.DesiredState != "" || t.Provider != terminalProviderKind || strings.TrimSpace(t.Command) == "" || t.Prompt != "" ||
		t.Sandbox == nil || t.Sandbox.Dockerfile != nil || inv == nil || inv.RunID != t.RunID || inv.NodeID != t.NodeID ||
		!validServiceWorkspace(t) {
		return domain.RunnerTask{}, errors.New("invalid background script or workspace")
	}
	if r := t.Sandbox.Requirements; r != nil && (r.PrivateHome || r.BunFS || r.RunnerLoginRelay || len(r.CLIStates) > 0) {
		return domain.RunnerTask{}, errors.New("unsupported background sandbox requirements")
	}
	p := t.Sandbox.Profile
	if p.Driver != domain.SandboxDriverWindowsDirect || p.DirectRunnerID != t.RunnerID || domain.ValidateFrozenSandbox(p) != nil {
		return domain.RunnerTask{}, errors.New("background script requires a matching Windows direct profile")
	}
	switch inv.DirectScriptLanguage {
	case "powershell", "pwsh", "cmd", "python":
	default:
		return domain.RunnerTask{}, errors.New("unsupported background script language")
	}
	if len(invocationRepositories(inv)) != 0 || len(inv.MCPCallServers)+len(inv.Assets.MCPServers)+len(inv.Assets.MCPFiles) != 0 ||
		len(t.ProjectCredentialIDs)+len(t.ProjectCredentialEnv) != 0 || len(inv.Artifacts)+len(inv.OutputFiles)+len(inv.Inputs)+len(inv.StaleInputs)+len(inv.ArchivedFiles) != 0 ||
		inv.ArtifactDirectory != "" || inv.GateResultPath != "" || inv.HumanContext != "" {
		return domain.RunnerTask{}, errors.New("background worker supports standalone scripts only")
	}
	return domain.RunnerTask{
		ID: t.ID, Attempt: t.Attempt, RunnerID: t.RunnerID, RunID: t.RunID, NodeID: t.NodeID, Action: action,
		Workspace: t.Workspace, Provider: t.Provider, Command: t.Command, Args: slices.Clone(t.Args),
		Sandbox:    &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: p.ID, Driver: p.Driver, ProjectID: p.ProjectID, DirectRunnerID: p.DirectRunnerID, Environment: maps.Clone(p.Environment)}},
		Invocation: &domain.RunnerInvocation{RunID: t.RunID, NodeID: t.NodeID, DirectScriptLanguage: inv.DirectScriptLanguage, DirectWorkBranches: inv.DirectWorkBranches},
	}, nil
}

func backgroundFailure(message string) CompleteRequest {
	return CompleteRequest{Status: domain.RunnerTaskFailed, Error: message}
}

// RunBackgroundScript runs inside the Worker process only. Even creation of
// the workspace and interpreter selection happen under the worker identity.
func RunBackgroundScript(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	t, err := ProjectBackgroundTask(task)
	if err != nil {
		return backgroundFailure(err.Error()), nil
	}
	return executeProjectedScript(ctx, t, emit)
}

func executeProjectedScript(ctx context.Context, t domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	p := t.Sandbox.Profile
	p.Driver = domain.SandboxDriverLocal
	sb, err := runtime.OpenRemoteSandbox(ctx, t.ID, t.Workspace, p, runtime.SandboxRequirements{}, runtime.SandboxResources{})
	if err != nil {
		return backgroundFailure(err.Error()), nil
	}
	defer sb.Close(context.Background())
	cmd, cleanup, err := directScript(t, t.Workspace)
	if err != nil {
		return backgroundFailure(err.Error()), nil
	}
	defer cleanup()
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var emitErr error
	var seq int64
	output, _, err := runtime.ExecRunnerCommand(execCtx, sb, cmd, func(ev domain.TelemetryEvent) {
		if emit == nil || emitErr != nil || (ev.Name != "process.stdout" && ev.Name != "process.stderr") {
			return
		}
		seq++
		emitErr = emit(domain.RunnerTaskEvent{Seq: seq, Type: strings.TrimPrefix(ev.Name, "process."), Data: ev.Message, Ts: time.Now().UTC()})
		if emitErr != nil {
			cancel()
		}
	})
	if emitErr != nil {
		return CompleteRequest{}, emitErr
	}
	result := CompleteRequest{Status: domain.RunnerTaskSuccess, Result: tailString(output, resultTailBytes)}
	if ctx.Err() != nil {
		result.Status = domain.RunnerTaskCanceled
		return result, nil
	}
	result.ExitCode = directProcessExit(err)
	if err != nil {
		result.Status = domain.RunnerTaskFailed
		result.Error = err.Error()
	}
	return result, nil
}

// The engine checks the action against the frozen node at claim time.
// Recheck this service instance and its current terminal before execution.
func (d *Daemon) systemReady() bool {
	if !d.cfg.WindowsService || !d.cfg.Direct || !d.cfg.SystemOperations {
		return false
	}
	r := domain.Runner{OS: goruntime.GOOS, Status: domain.RunnerStatusOnline, RunnerVersion: Version(), Runtimes: d.currentRuntimes()}
	return r.SupportsWindowsSystem()
}

func (d *Daemon) dispatchBackground(ctx context.Context, t domain.RunnerTask) CompleteRequest {
	if t.Sandbox == nil || t.Sandbox.Profile.Driver != domain.SandboxDriverWindowsDirect {
		return backgroundFailure("invalid Windows service task")
	}
	system := t.Action == domain.RunnerTaskActionWindowsSystemScript
	codex := t.Provider == "codex"
	desktop := t.Provider == domain.WindowsDesktopProvider || codex
	if desktop {
		if !d.cfg.WindowsService || d.cfg.DesktopWorker == nil || !d.cfg.DesktopWorker.Ready() || (codex && !d.desktopCodexReady()) || t.Action != "" ||
			t.LeaseOwner != d.runnerID() || t.Attempt != 1 || t.MaxAttempts != 1 || d.validateDirectWorkspace(t) != nil {
			return backgroundFailure("Windows desktop unavailable or binding mismatch")
		}
	} else if system {
		if !d.systemReady() || t.LeaseOwner != d.runnerID() || t.Attempt != 1 || t.MaxAttempts != 1 || d.validateDirectWorkspace(t) != nil {
			return backgroundFailure("Windows system script unavailable or binding mismatch")
		}
	} else if d.validateDirectTask(t) != nil {
		return backgroundFailure("invalid Windows service task")
	}
	if t.Action == domain.RunnerTaskActionCleanupRun && t.Command == "" && t.Invocation == nil {
		result := d.executeRunCleanup(ctx, t)
		return CompleteRequest{Status: result.status, Result: result.result, Error: result.errMsg}
	}
	if !system && t.Action != "" {
		return backgroundFailure("unsupported service action")
	}
	if !d.backgroundReady() {
		return backgroundFailure("background worker unavailable")
	}
	if err := d.bindWorkspace(t.RunID, true); err != nil {
		return backgroundFailure(err.Error())
	}
	var err error
	t.Workspace, err = filepath.Abs(d.taskWorkspace(t))
	if err != nil {
		return backgroundFailure(err.Error())
	}
	var input domain.RunnerTask
	var baseline runtime.ArtifactOutputBaseline
	if codex {
		input, err = ProjectDesktopCodexTask(t)
	} else if desktop {
		input, err = ProjectDesktopTask(t)
		if err == nil {
			baseline, err = desktopOutputBaseline(t)
		}
	} else if system {
		input, err = projectServiceScript(t, domain.RunnerTaskActionWindowsSystemScript)
	} else {
		input, err = ProjectBackgroundTask(t)
	}
	if err != nil {
		return backgroundFailure(err.Error())
	}
	control := d.taskControl(t.ID)
	select {
	case state := <-control:
		if state == domain.RunnerTaskDesiredCancel {
			return CompleteRequest{Status: domain.RunnerTaskCanceled}
		}
	default:
	}
	if err := d.client.StartTask(ctx, t.ID); err != nil {
		return backgroundFailure(fmt.Sprintf("start: %v", err))
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	events := &eventBatcher{taskID: t.ID, client: d.client}
	flushEvents := func() {
		send, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		events.flush(send)
	}
	unknown := func() CompleteRequest {
		result := backgroundFailure("background execution outcome unknown; check the original attempt before retrying")
		result.Outputs = &domain.RunnerTaskOutputs{RecoveryState: domain.RunRecoveryRetryDecision}
		return result
	}
	done := make(chan CompleteRequest, 1)
	go func() {
		execute := d.cfg.BackgroundWorker.Execute
		executeCtx := work
		if desktop {
			if !d.cfg.DesktopWorker.Ready() || (codex && !d.desktopCodexReady()) {
				done <- backgroundFailure("Windows desktop no longer ready")
				return
			}
			execute = d.cfg.DesktopWorker.Execute
			if codex && hasDesktopInputs(input.Invocation) {
				// Keep the transfer authorization and downloads on the Controller.
				// The Desktop asks only after its checkout, which can require an
				// empty workspace on first use.
				inputs := input
				inputs.Invocation = &domain.RunnerInvocation{Inputs: input.Invocation.Inputs, StaleInputs: input.Invocation.StaleInputs}
				executeCtx = context.WithValue(work, desktopInputPreparationKey{}, prepareDesktopInputs(func(ctx context.Context) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					return d.prepareTaskInvocation(ctx, inputs.Workspace, inputs)
				}))
			}
		} else if system {
			// StartTask involved a round trip. A withdrawn capability
			// must fail here, never redirect this action to the worker.
			if !d.systemReady() {
				done <- backgroundFailure("Windows system capability unavailable")
				return
			}
			execute = executeProjectedScript
		}
		result, err := execute(executeCtx, input, func(ev domain.RunnerTaskEvent) error {
			if ev.Type != "stdout" && ev.Type != "stderr" {
				return errors.New("invalid background event")
			}
			events.add(ev.Type, ev.Data)
			return nil
		})
		if err != nil {
			result = unknown()
		} else if codex {
			if !validDesktopCodexResult(input, result) {
				result = unknown()
			} else if result.Outputs != nil && work.Err() == nil {
				d.uploadTaskOutputs(work, input, result.Outputs)
			}
		} else if !validBackgroundResult(result) {
			result = unknown()
		} else if desktop && result.Status == domain.RunnerTaskSuccess && len(baseline) > 0 && work.Err() == nil {
			// Keep cancellation polling active through the native transfer.
			result.Outputs = d.uploadDesktopOutputs(work, t, baseline)
		}
		done <- result
	}()
	poll := time.NewTicker(controlFallbackInterval)
	defer poll.Stop()
	flush := time.NewTicker(eventFlushInterval)
	defer flush.Stop()
	stopping := work.Done()
	var unconfirmed <-chan time.Time
	for {
		select {
		case result := <-done:
			flushEvents()
			if desktop && result.Status == domain.RunnerTaskSuccess && work.Err() != nil {
				return CompleteRequest{Status: domain.RunnerTaskCanceled, ProcessTreeExitedAttempt: result.ProcessTreeExitedAttempt}
			}
			return result
		case <-stopping:
			// Allow the endpoint's cancellation confirmation window before
			// reporting an unknown result. Do not issue a second Execute.
			stopping = nil
			poll.Stop()
			unconfirmed = time.After(12 * time.Second)
		case <-unconfirmed:
			return unknown()
		case <-flush.C:
			flushEvents()
		case state := <-control:
			if state == domain.RunnerTaskDesiredCancel {
				cancel()
			}
		case <-poll.C:
			req, stop := context.WithTimeout(work, 5*time.Second)
			response, err := d.client.TaskControl(req, t.ID)
			stop()
			if err == nil && response != nil && response.DesiredState == domain.RunnerTaskDesiredCancel {
				cancel()
			}
		}
	}
}

// Only upload fresh declared images. No output recovery or repository probes
// run under the controller identity.
func (d *Daemon) uploadDesktopOutputs(ctx context.Context, t domain.RunnerTask, baseline runtime.ArtifactOutputBaseline) *domain.RunnerTaskOutputs {
	out := &domain.RunnerTaskOutputs{}
	markFreshTaskOutputs(t.Workspace, out, baseline, nil)
	inv := *t.Invocation
	inv.OutputFiles = out.FreshOutputFiles
	t.Invocation = &inv
	d.uploadTaskOutputs(ctx, t, out)
	return out
}

func desktopOutputBaseline(t domain.RunnerTask) (runtime.ArtifactOutputBaseline, error) {
	inv := t.Invocation
	if !inv.ReportOutputs || !inv.ArtifactTransfer || inv.RecoverOutputs || len(inv.RetainedOutputSHA256) != 0 ||
		len(inv.Artifacts) != 0 || inv.ArtifactDirectory != "" || !slices.Equal(inv.OutputFiles, inv.FreshOutputFiles) {
		return nil, errors.New("invalid desktop output contract")
	}
	for _, rel := range inv.OutputFiles {
		if !domain.SafeWorkspaceRelPath(rel) || strings.Contains(rel, ":") || !strings.EqualFold(filepath.Ext(rel), ".png") {
			return nil, errors.New("invalid desktop PNG path")
		}
	}
	// A new workspace is created by the desktop user, not the controller.
	if _, err := os.Stat(t.Workspace); os.IsNotExist(err) {
		baseline := runtime.ArtifactOutputBaseline{}
		for _, rel := range inv.OutputFiles {
			baseline[rel] = nil
		}
		return baseline, nil
	}
	return runtime.SnapshotArtifactOutputs(t.Workspace, inv.OutputFiles)
}

func validBackgroundResult(r CompleteRequest) bool {
	if r.Outputs != nil || len(r.Artifacts) > 0 || r.ProcessTreeExitedAttempt != 0 {
		return false
	}
	switch r.Status {
	case domain.RunnerTaskSuccess:
		return r.ExitCode != nil && *r.ExitCode == 0 && r.Error == ""
	case domain.RunnerTaskFailed:
		return r.ExitCode != nil && *r.ExitCode != 0 || r.ExitCode == nil && r.Error != ""
	case domain.RunnerTaskCanceled:
		return r.ExitCode == nil
	}
	return false
}
