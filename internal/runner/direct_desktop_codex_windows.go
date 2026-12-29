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
func NewDesktopExecutor(checkSession func() error, cli *runtime.DesktopCodex, codexReady func() bool) LocalExecute {
	return desktopExecutor{
		checkSession: checkSession, cli: cli, codexReady: codexReady,
		checkout: checkoutInvocationRepositories, localGitSource: installedDesktopLocalGitSource,
	}.execute
}

type desktopExecutor struct {
	checkSession   func() error
	cli            *runtime.DesktopCodex
	codexReady     func() bool
	checkout       func(context.Context, string, *domain.RunnerInvocation, ...bool) error
	localGitSource func(domain.RunnerLocalGitSnapshot) (string, error)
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
	if d.cli == nil || !desktop.ValidCodexExe(d.cli.Binary()) || d.codexReady == nil || !d.codexReady() {
		return backgroundFailure("desktop Codex unavailable"), nil
	}
	t, err := ProjectDesktopCodexTask(task)
	if err != nil {
		return backgroundFailure(err.Error()), nil
	}
	t.Invocation.Executor.Binary = d.cli.Binary()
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
	sb, err := d.cli.OpenSandbox(ctx, t.ID, workspace, t.Sandbox.Profile)
	if err != nil {
		return fail("open desktop workspace", err), nil
	}
	defer sb.Close(context.Background())
	checkoutCtx := gitwork.WithoutConsole(taskRepositoryContext(ctx, t, sb, inv))
	if inv.Repositories[0].LocalGit != nil {
		err = d.checkoutLocalGit(checkoutCtx, workspace, inv)
	} else {
		err = d.checkout(checkoutCtx, workspace, inv)
	}
	if err != nil {
		return fail("repository checkout", err), nil
	}
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	if err := writeRunnerHumanContext(workspace, inv.HumanContext); err != nil {
		return fail("write human context", err), nil
	}
	if err := prepareDesktopInvocation(ctx, workspace, inv); err != nil {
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
	cmd = runtime.WithCommandEnvironment(cmd, gitEnv)
	// Check again at the launch boundary after Git preparation.
	if ctx.Err() != nil {
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	if err := d.checkSession(); err != nil {
		return CompleteRequest{}, err
	}
	if !d.codexReady() {
		return backgroundFailure("desktop Codex unavailable"), nil
	}
	result, err := executeDesktopCodex(ctx, sb, cmd, inv.Executor, t.Attempt, emit)
	if err == nil && result.Status != domain.RunnerTaskCanceled {
		result.Outputs = collectTaskOutputs(workspace, inv, baseline)
	}
	return result, err
}

func prepareDesktopInvocation(ctx context.Context, workspace string, inv *domain.RunnerInvocation) error {
	prepare, _ := ctx.Value(desktopInputPreparationKey{}).(prepareDesktopInputs)
	if prepare == nil || !hasDesktopInputs(inv) {
		return prepareInvocationWorkspace(workspace, inv)
	}
	if err := prepare(ctx); err != nil {
		return err
	}
	return prepareInvocationWorkspace(workspace, &domain.RunnerInvocation{GateResultPath: inv.GateResultPath})
}

func executeDesktopCodex(ctx context.Context, sb runtime.Sandbox, cmd runtime.CommandSpec, executor domain.ExecutorDefinition, attempt int, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	// Keep the native JSONL result parser without creating a platform client.
	stream := eventBatcher{observer: runtime.NewProtocolObserver(executor, nil)}
	var emitErr error
	var seq int64
	output, _, processTreeExited, processErr := runtime.ExecRunnerCommandWithProcessTreeExit(work, sb, cmd, func(ev domain.TelemetryEvent) {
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
	result := CompleteRequest{}
	if processTreeExited {
		result.ProcessTreeExitedAttempt = attempt
	}
	if ctx.Err() != nil {
		result.Status = domain.RunnerTaskCanceled
		return result, nil
	}
	err := stream.protocolProcessError(processErr, false)
	stream.finalizeProtocol(err == nil)
	result.Status, result.Result, result.ExitCode = domain.RunnerTaskSuccess, stream.taskResult(output), directProcessExit(processErr)
	if err != nil {
		result.Status, result.Error = domain.RunnerTaskFailed, err.Error()
		if processErr == nil {
			result.ExitCode = nil
		}
	}
	return result, nil
}
