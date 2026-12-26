package runner

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// Never pass a Windows invocation through the generic native driver, host
// command fallback or workspace-local login preparation.
func (d *Daemon) executeWindowsCodex(ctx context.Context, task domain.RunnerTask) (result execResult) {
	result = execResult{status: domain.RunnerTaskFailed, exitCode: -1, errMsg: "Windows Codex 工作区或 CLI 不可用"}
	// Discovery holds the write side. Other tasks have independent CLI homes
	// and the runtime separately fences the owner's checkout.
	d.windowsCodexMu.RLock()
	defer d.windowsCodexMu.RUnlock()
	ctx, stop := d.watchWindowsControl(ctx, task.ID)
	defer stop()
	base := d.taskWorkspaceBase(task)
	sandbox, err := runtime.OpenWindowsCodex(ctx, base, d.runnerID(), d.currentRuntimes(), task)
	if err != nil {
		result.errMsg = runtime.WindowsCodexError(err)
		return result
	}
	defer func() {
		if err := sandbox.Close(ctx); err != nil {
			result = execResult{status: domain.RunnerTaskFailed, exitCode: -1, errMsg: "Windows Codex 临时目录清理失败"}
		}
	}()
	if err := d.prepareTaskInvocation(ctx, sandbox.Workspace(), task); err != nil {
		result.errMsg = "Windows Codex 工作区准备失败"
		return result
	}
	var cmd runtime.CommandSpec
	role := task.Invocation.WindowsRole
	if role != nil {
		if err := sandbox.OpenCheckout(ctx, base, task); err != nil {
			result.errMsg = runtime.WindowsCodexError(err)
			return result
		}
		cmd, err = sandbox.PrepareRole(d.executor, task, *role)
	} else {
		cmd, err = sandbox.Prepare(d.executor, task)
	}
	if err != nil {
		result.errMsg = "Windows Codex 内置 Gate 准备失败"
		return result
	}
	result = d.executeSandboxProcess(ctx, task, sandbox, cmd)
	if result.status != domain.RunnerTaskSuccess {
		result.outputs = sandbox.FailedTestEvidence()
		// Task-local errors and cancellations say nothing about other tasks'
		// accounts. Only a failed machine verification withdraws the catalog.
		if sandbox.RequiresProbe() {
			d.mu.Lock()
			if len(d.runtimes) == 1 && d.runtimes[0].WindowsIdentity == task.Invocation.WindowsCodex.Identity {
				d.runtimes[0] = domain.WindowsCodexCatalog{}.RuntimeForRunner(d.runtimes[0].BinaryPath, runnerVersion)
			}
			d.mu.Unlock()
			d.wakeHeartbeat()
		}
	}
	if result.status == domain.RunnerTaskSuccess && result.result == "" {
		// A successful preflight must never complete an Agent task.
		result.status = domain.RunnerTaskFailed
		result.errMsg = domain.WindowsCodexUnavailable
	} else if result.status == domain.RunnerTaskSuccess && role != nil {
		if role.Key == "development" {
			if err := d.confirmWindowsCommit(ctx, task.ID); err != nil {
				if task.Invocation.WindowsCodex.RequirementID == "" {
					result.exitCode = -1
				}
				if ctx.Err() != nil || errors.Is(err, context.Canceled) {
					return execResult{status: domain.RunnerTaskCanceled, exitCode: result.exitCode, errMsg: "runner stopped"}
				}
				return execResult{status: domain.RunnerTaskFailed, exitCode: result.exitCode, errMsg: "无法确认开发任务仍在运行，未提交候选"}
			}
		}
		task.Result = result.result
		result.outputs = sandbox.RoleOutputs()
		if err := sandbox.FinishRole(ctx, task); err != nil {
			result.status, result.result, result.errMsg = domain.RunnerTaskFailed, "", runtime.WindowsCodexError(err)
			if ctx.Err() != nil {
				result.status, result.errMsg, result.outputs = domain.RunnerTaskCanceled, "runner stopped", nil
			}
		}
	} else if result.status == domain.RunnerTaskSuccess {
		result.outputs = windowsGateOutput(sandbox.Workspace(), task.Invocation.GateResultPath, result.result)
		if result.outputs == nil {
			result.status, result.result, result.errMsg = domain.RunnerTaskFailed, "", "Windows Codex 内置 Gate 文件缺失或与单行结果不一致"
		}
	}
	return result
}

// The built-in Gate writes exclusively. Never forward arbitrary artifact
// contents, free-form metadata or a decision reconstructed from stdout.
func windowsGateOutput(workspace, path, line string) *domain.RunnerTaskOutputs {
	files, large := readOutputFiles(workspace, []string{path})
	var gate domain.GateResult
	if len(files) != 1 || len(large) != 0 || json.Unmarshal([]byte(files[path]), &gate) != nil ||
		!gate.MatchesWindowsCodexResult(line) {
		return nil
	}
	raw, err := json.Marshal(gate)
	if err != nil {
		return nil
	}
	return &domain.RunnerTaskOutputs{Files: map[string]string{path: string(raw)}}
}

var errWindowsControl = errors.New("cancel requested by platform")

// The lease renewal already reconciles durable state. Keep the existing
// push channel active during final event delivery, cleanup and Git, too.
func (d *Daemon) watchWindowsControl(parent context.Context, id string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	ch := d.taskControl(id)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case state, ok := <-ch:
				if !ok || state == domain.RunnerTaskDesiredCancel {
					cancel(errWindowsControl)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// Confirm the task is still running and the lease is ours before a Git
// write, even if the control socket missed a cancellation.
func (d *Daemon) confirmWindowsCommit(ctx context.Context, id string) error {
	check, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	state, err := d.client.TaskControl(check, id)
	if err != nil {
		return err
	}
	if state.DesiredState == domain.RunnerTaskDesiredCancel || state.Status == domain.RunnerTaskCanceled {
		return context.Canceled
	}
	if state.DesiredState != "" || state.Status != domain.RunnerTaskRunning {
		return ErrTaskLeaseLost
	}
	return ctx.Err()
}
