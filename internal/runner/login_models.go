package runner

import (
	"context"
	"net/http"
	"sync/atomic"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// One owner-only operation on Windows. A failed or changed identity is
// withdrawn locally too, so a heartbeat cannot advertise the old catalog.
func (d *Daemon) windowsCodexModels(ctx context.Context) domain.RunnerWorkspaceResponse {
	if !d.windowsCodexMu.TryLock() {
		return domain.RunnerWorkspaceResponse{Status: http.StatusConflict, Error: "Windows Codex 正在使用"}
	}
	defer d.windowsCodexMu.Unlock()
	current := d.currentRuntimes()
	if len(current) != 1 || current[0].Provider != "codex" || current[0].AuthMode != domain.RuntimeAuthLocal ||
		current[0].Status == domain.RuntimeStatusDisabled || atomic.LoadInt32(&d.running) != 0 {
		return domain.RunnerWorkspaceResponse{Status: http.StatusConflict, Error: domain.WindowsCodexUnavailable}
	}
	old := current[0]
	catalog, err := runtime.DiscoverWindowsCodex(ctx, old.BinaryPath)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.runtimes) != 1 || d.runtimes[0].BinaryPath != old.BinaryPath {
		return domain.RunnerWorkspaceResponse{Status: http.StatusConflict, Error: domain.WindowsCodexUnavailable}
	}
	if err != nil || ctx.Err() != nil || old.WindowsCatalogReady() && old.WindowsIdentity != catalog.Identity {
		d.runtimes[0] = domain.WindowsCodexCatalog{}.Runtime(old.BinaryPath)
		if err != nil {
			return domain.RunnerWorkspaceResponse{Status: http.StatusBadGateway, Error: runtime.WindowsCodexError(err)}
		}
		return domain.RunnerWorkspaceResponse{Status: http.StatusBadGateway, Error: "Windows Codex 登录、工作区、模型或只读沙箱无法核验，请重新检查"}
	}
	d.runtimes[0] = catalog.Runtime(old.BinaryPath)
	return runnerWorkspacePayload(catalog)
}

func (d *Daemon) runnerLoginModels(ctx context.Context, provider string) domain.RunnerWorkspaceResponse {
	for _, cli := range d.currentRuntimes() {
		if cli.Provider != provider || cli.BinaryPath == "" || cli.Status != domain.RuntimeStatusOnline {
			continue
		}
		models, err := runtime.DiscoverRunnerLoginModels(ctx, provider, cli.BinaryPath)
		if err != nil {
			return domain.RunnerWorkspaceResponse{Status: http.StatusBadGateway, Error: err.Error()}
		}
		return runnerWorkspacePayload(models)
	}
	return domain.RunnerWorkspaceResponse{Status: http.StatusNotFound, Error: "执行机器上的 CLI 当前不可用"}
}
