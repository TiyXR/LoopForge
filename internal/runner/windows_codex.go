package runner

import (
	"context"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// Never pass a Windows invocation through the generic native driver, host
// command fallback or workspace-local login preparation.
func (d *Daemon) executeWindowsCodex(ctx context.Context, task domain.RunnerTask) (result execResult) {
	result = execResult{status: domain.RunnerTaskFailed, exitCode: -1, errMsg: "Windows Codex 工作区或 CLI 不可用"}
	sandbox, err := runtime.OpenWindowsCodex(ctx, d.taskWorkspaceBase(task), d.runnerID(), d.currentRuntimes(), task)
	if err != nil {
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
	cmd, err := sandbox.Prepare(d.executor, task)
	if err != nil {
		result.errMsg = "Windows Codex 内置 Gate 准备失败"
		return result
	}
	result = d.executeSandboxProcess(ctx, task, sandbox, cmd)
	if result.status == domain.RunnerTaskSuccess {
		// A successful preflight must never complete an Agent task.
		result.status = domain.RunnerTaskFailed
		result.errMsg = domain.WindowsCodexUnavailable
	}
	return result
}
