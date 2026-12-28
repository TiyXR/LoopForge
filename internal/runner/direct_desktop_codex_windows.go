package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/runtime"
)

// NewDesktopExecutor runs in the scheduled user's process. The configured
// absolute path selects development mode; never use a binary from the claim.
func NewDesktopExecutor(checkSession func() error, codexExe string, codexReady func() bool) LocalExecute {
	return desktopExecutor{
		checkSession: checkSession, codexExe: codexExe, codexReady: codexReady,
		checkout: checkoutInvocationRepositories, login: runtime.PrepareRunnerSandboxLogin,
	}.execute
}

type desktopExecutor struct {
	checkSession func() error
	codexExe     string
	codexReady   func() bool
	checkout     func(context.Context, string, *domain.RunnerInvocation, ...bool) error
	login        func(runtime.Sandbox, string, string, string) (map[string]string, func() error, error)
}

func (d desktopExecutor) execute(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	if d.checkSession == nil {
		return CompleteRequest{}, errors.New("desktop session check required")
	}
	if err := d.checkSession(); err != nil {
		return CompleteRequest{}, err
	}
	if task.Provider != "codex" {
		return RunDesktopTask(ctx, task, emit)
	}
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	if !desktop.ValidCodexExe(d.codexExe) || d.codexReady == nil || !d.codexReady() {
		return backgroundFailure("desktop Codex unavailable"), nil
	}
	t, err := ProjectDesktopCodexTask(task)
	if err != nil {
		return backgroundFailure(err.Error()), nil
	}
	t.Invocation.Executor.Binary = d.codexExe
	return d.runCodex(ctx, t, emit)
}

func (d desktopExecutor) runCodex(ctx context.Context, t domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	inv, workspace := t.Invocation, t.Workspace
	fail := func(stage string, cause error) CompleteRequest {
		if ctx.Err() != nil {
			return CompleteRequest{Status: domain.RunnerTaskCanceled}
		}
		return backgroundFailure(fmt.Sprintf("%s: %v", stage, cause))
	}
	profile := t.Sandbox.Profile
	profile.Driver = domain.SandboxDriverLocal
	sb, err := runtime.OpenRemoteSandbox(ctx, t.ID, workspace, profile, runtime.SandboxRequirements{PrivateHome: true}, runtime.SandboxResources{})
	if err != nil {
		return fail("open desktop workspace", err), nil
	}
	defer sb.Close(context.Background())
	checkoutCtx := gitwork.WithoutConsole(taskRepositoryContext(ctx, t, sb, inv))
	if err := d.checkout(checkoutCtx, workspace, inv); err != nil {
		return fail("repository checkout", err), nil
	}
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	if err := writeRunnerHumanContext(workspace, inv.HumanContext); err != nil {
		return fail("write human context", err), nil
	}
	if err := prepareInvocationWorkspace(workspace, inv); err != nil {
		return fail("prepare workspace", err), nil
	}
	// First attempts have no replay list. Track all declared artifacts and
	// never recover a missing Gate or check from another checkout path.
	// ProjectDesktopCodexTask gave us our own invocation.
	inv.RecoverOutputs = false
	var artifacts []string
	for _, path := range inv.OutputFiles {
		if path != inv.GateResultPath {
			artifacts = append(artifacts, path)
		}
	}
	baseline, err := runtime.SnapshotArtifactOutputs(workspace, artifacts)
	if err != nil {
		return fail("check prior outputs", err), nil
	}
	prepared, err := runtime.NewExecutorRunner().PrepareRemote(workspace, runtime.RemoteInvocation{
		InvocationID: inv.InvocationID, Executor: inv.Executor, Agent: inv.Agent, Assets: inv.Assets,
		Prompt: t.Prompt, Driver: t.Sandbox.Profile.Driver,
		Options: runtime.InvocationOptions{
			RunID: inv.RunID, NodeID: inv.NodeID, Language: inv.Language, GateResultPath: inv.GateResultPath,
			Repositories: invocationRepositoryContexts(inv), RunnerLogin: true, DisableBrowser: true,
		},
	})
	if err != nil {
		return fail("prepare invocation", err), nil
	}
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	// Checkout may have outlived the original session or readiness snapshot.
	if err := d.checkSession(); err != nil {
		return CompleteRequest{}, err
	}
	if !d.codexReady() {
		return backgroundFailure("desktop Codex unavailable"), nil
	}
	cmd := prepared.Command
	gitEnv, closeGit, err := runtime.RunGitEnvironment(ctx, sb, workspace, invocationGitCredentials(inv))
	if err != nil {
		return fail("prepare Git environment", err), nil
	}
	defer closeGit()
	loginEnv, cleanup, err := d.login(sb, cmd.Provider, inv.RunID, inv.NodeID)
	if err != nil {
		return fail("prepare local login", err), nil
	}
	cmd = runtime.WithCommandEnvironment(cmd, gitEnv)
	cmd = runtime.WithCommandEnvironment(cmd, loginEnv)
	// Login preparation may block. Recheck at the launch boundary and
	// release the prepared login even when the desktop was withdrawn.
	var result CompleteRequest
	started := false
	if ctx.Err() != nil {
		result.Status = domain.RunnerTaskCanceled
	} else if err = d.checkSession(); err == nil {
		if !d.codexReady() {
			result = backgroundFailure("desktop Codex unavailable")
		} else {
			started = true
			result, err = executeDesktopCodex(ctx, sb, cmd, inv.Executor, emit)
		}
	}
	// Release the local login before collecting any workspace outputs.
	if cleanup != nil {
		if cleanupErr := cleanup(); cleanupErr != nil && err == nil {
			return backgroundFailure(fmt.Sprintf("clean local login: %v", cleanupErr)), nil
		}
	}
	if started && err == nil && result.Status != domain.RunnerTaskCanceled {
		result.Outputs = collectTaskOutputs(workspace, inv, baseline)
	}
	return result, err
}

func executeDesktopCodex(ctx context.Context, sb runtime.Sandbox, cmd runtime.CommandSpec, executor domain.ExecutorDefinition, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	// Keep the native JSONL result parser without creating a platform client.
	stream := eventBatcher{observer: runtime.NewProtocolObserver(executor, nil)}
	var emitErr error
	var seq int64
	output, _, processErr := runtime.ExecRunnerCommand(work, sb, cmd, func(ev domain.TelemetryEvent) {
		if ev.Name != "process.stdout" && ev.Name != "process.stderr" {
			return
		}
		stream.observer.Handle(ev)
		if emit != nil && emitErr == nil {
			seq++
			emitErr = emit(domain.RunnerTaskEvent{Seq: seq, Type: strings.TrimPrefix(ev.Name, "process."), Data: ev.Message, Ts: ev.Timestamp})
			if emitErr != nil {
				cancel()
			}
		}
	})
	if emitErr != nil {
		return CompleteRequest{}, emitErr
	}
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	err := stream.protocolProcessError(processErr, false)
	stream.finalizeProtocol(err == nil)
	result := CompleteRequest{Status: domain.RunnerTaskSuccess, Result: stream.taskResult(output), ExitCode: directProcessExit(processErr)}
	if err != nil {
		result.Status, result.Error = domain.RunnerTaskFailed, err.Error()
		if processErr == nil {
			result.ExitCode = nil
		}
	}
	return result, nil
}
