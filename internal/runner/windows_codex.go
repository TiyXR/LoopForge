package runner

import (
	"context"
	"encoding/json"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// Never pass a Windows invocation through the generic native driver, host
// command fallback or workspace-local login preparation.
func (d *Daemon) executeWindowsCodex(ctx context.Context, task domain.RunnerTask) (result execResult) {
	result = execResult{status: domain.RunnerTaskFailed, exitCode: -1, errMsg: "Windows Codex 工作区或 CLI 不可用"}
	if !d.windowsCodexMu.TryLock() {
		return result
	}
	defer d.windowsCodexMu.Unlock()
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
	if task.Invocation.WindowsCodex.MaterialSHA256 != "" && result.status != domain.RunnerTaskSuccess {
		// A failed verification must not leave a claimable stale catalog.
		d.mu.Lock()
		if len(d.runtimes) == 1 {
			d.runtimes[0] = domain.WindowsCodexCatalog{}.Runtime(d.runtimes[0].BinaryPath)
		}
		d.mu.Unlock()
		d.wakeHeartbeat()
	}
	if result.status == domain.RunnerTaskSuccess && result.result == "" {
		// A successful preflight must never complete an Agent task.
		result.status = domain.RunnerTaskFailed
		result.errMsg = domain.WindowsCodexUnavailable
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
		gate.Decision != "pass" || strings.TrimSpace(gate.Reason) == "" || gate.Reason != line || len(line) > 4000 || strings.ContainsAny(line, "\r\n\x00") ||
		len(gate.Route)+len(gate.Findings) != 0 || gate.ActionRequired != "" || gate.Summary != "" {
		return nil
	}
	raw, err := json.Marshal(gate)
	if err != nil {
		return nil
	}
	return &domain.RunnerTaskOutputs{Files: map[string]string{path: string(raw)}}
}
