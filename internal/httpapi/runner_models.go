package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

func (h *runnersHandlers) probeRunnerModels(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	runner, ok := h.runnerModelOwner(c)
	if !ok {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		UseSaved bool   `json:"useSaved"`
	}
	if !decode(c, &req) {
		return
	}
	provider := strings.TrimSpace(req.Provider)
	if runner.IsWindows() {
		if provider != "codex" || !runner.CanProbeWindowsCodex() {
			c.JSON(http.StatusConflict, cliModelProbeResult{Error: "请连接本人的 Windows 执行机并启用 Codex 账号登录"})
			return
		}
		// useSaved never authorizes a stale or hand-edited Windows catalog.
		status, result := h.probeWindowsCatalog(c.Request.Context(), runner)
		c.JSON(status, result)
		return
	}
	if !runnerUsesLocalLogin(runner, provider) {
		c.JSON(http.StatusConflict, cliModelProbeResult{Error: "请先为该 CLI 启用账号登录"})
		return
	}
	var saved []domain.CLIModel
	if req.UseSaved {
		saved = runner.LoginModels[provider]
		if provider == runtime.AgentCLIAntigravity {
			stored, _ := h.repo.User(runner.OwnerUserID)
			saved = assistantEngineCustomModels(stored, provider)
		}
	}
	status, result := runnerLoginModelCatalog(c.Request.Context(), h.runnerControls, runner, provider, saved)
	c.JSON(status, result)
}

func (h *runnersHandlers) probeWindowsCatalog(ctx context.Context, runner domain.Runner) (int, cliModelProbeResult) {
	revision := randomID()
	if err := h.repo.BeginWindowsCatalogProbe(runner.ID, runner.OwnerUserID, revision); err != nil {
		return http.StatusConflict, cliModelProbeResult{Error: "Windows 执行机器状态发生变化，请重新检查"}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var catalog domain.WindowsCodexCatalog
	var failure string
	if h.runnerControls != nil {
		response, err := h.runnerControls.requestWorkspace(ctx, runner.ID, domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationLoginModels, ModelProvider: "codex", ModelOwnerID: runner.OwnerUserID})
		if err == nil && response.Status == http.StatusConflict && response.Code == domain.WorkspaceErrorBusy {
			// The daemon never attempted verification. Keep the existing catalog.
			if err := h.repo.CancelWindowsCatalogProbe(runner.ID, runner.OwnerUserID, revision); err != nil {
				return http.StatusConflict, cliModelProbeResult{Error: "Windows 执行机器状态发生变化，请重新检查"}
			}
			return http.StatusConflict, cliModelProbeResult{Error: "Windows Codex 正在使用，请在任务结束后再探测"}
		}
		if err != nil || ctx.Err() != nil || response.Status != http.StatusOK || response.Error != "" || json.Unmarshal(response.Payload, &catalog) != nil {
			catalog = domain.WindowsCodexCatalog{}
			if response.Error != "" {
				failure = runtime.WindowsCodexError(errors.New(response.Error))
			}
		}
	}
	if err := h.repo.FinishWindowsCatalogProbe(runner.ID, runner.OwnerUserID, revision, catalog); err != nil {
		if failure != "" {
			return http.StatusBadGateway, cliModelProbeResult{Error: failure}
		}
		return http.StatusBadGateway, cliModelProbeResult{Error: "Windows Codex 登录、工作区、模型或只读沙箱验证失败，或机器状态已变化，请重新探测"}
	}
	return http.StatusOK, cliModelProbeResult{Source: "runner", Models: catalog.Models, WindowsIdentity: catalog.Identity}
}

func (h *runnersHandlers) runnerModelOwner(c *gin.Context) (domain.Runner, bool) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, cliModelProbeResult{Error: "请先登录后管理账号模型"})
		return domain.Runner{}, false
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		c.JSON(http.StatusNotFound, cliModelProbeResult{Error: "执行机器不存在"})
		return domain.Runner{}, false
	}
	if runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, cliModelProbeResult{Error: "只能管理自己绑定的执行机器的账号模型"})
		return domain.Runner{}, false
	}
	return runner, true
}

func runnerHasSeparateLoginModels(provider string) bool {
	return provider == assistantEngineCodex || provider == assistantEngineClaude
}

func (h *runnersHandlers) saveRunnerLoginModels(c *gin.Context) {
	runner, ok := h.runnerModelOwner(c)
	if !ok {
		return
	}
	if runner.IsWindows() {
		c.JSON(http.StatusConflict, gin.H{"error": "Windows 个人机器只接受本机账号已验证的模型目录"})
		return
	}
	var req struct {
		Provider string            `json:"provider"`
		Models   []domain.CLIModel `json:"models"`
	}
	if !decode(c, &req) {
		return
	}
	provider := strings.TrimSpace(req.Provider)
	if !runnerHasSeparateLoginModels(provider) || req.Models == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供 Codex 或 Claude Code 的账号模型目录"})
		return
	}
	if !runnerUsesLocalLogin(runner, provider) {
		c.JSON(http.StatusConflict, gin.H{"error": "请先为该 CLI 启用账号登录"})
		return
	}
	if err := h.repo.SetRunnerLoginModels(runner.ID, runner.OwnerUserID, provider, req.Models); err != nil {
		if _, ok := apperr.As(err); ok {
			respond(c, err)
		} else if errors.Is(err, repo.ErrRunnerNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "执行机器不存在"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存账号模型目录失败"})
		}
		return
	}
	runner, _ = h.repo.Runner(runner.ID)
	c.JSON(http.StatusOK, runnerViewForUser(runner, runner.OwnerUserID))
}

func runnerLoginModelCatalog(ctx context.Context, controls *runnerControlHub, runner domain.Runner, provider string, saved []domain.CLIModel) (int, cliModelProbeResult) {
	if runner.IsWindows() {
		return http.StatusConflict, cliModelProbeResult{Error: "请由机主在 Windows 执行机器上验证 Codex 账号模型"}
	}
	if models := runnerLoginModelsWithEfforts(provider, saved); len(models) > 0 {
		return http.StatusOK, cliModelProbeResult{Models: models, Source: "saved"}
	}
	if runner.Status != domain.RunnerStatusOnline || !runner.SupportsProvider(provider) || controls == nil {
		return http.StatusServiceUnavailable, cliModelProbeResult{Error: "执行机器或所选 CLI 当前不可用"}
	}
	if !runner.SupportsCLISettings() {
		return http.StatusConflict, cliModelProbeResult{Error: fmt.Sprintf("获取账号模型需要 Runner %s 或以上版本", domain.RunnerVersionCLISettings)}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	response, err := controls.requestWorkspace(ctx, runner.ID, domain.RunnerWorkspaceRequest{
		Operation: domain.RunnerWorkspaceOperationLoginModels, ModelProvider: provider,
	})
	if err != nil {
		return http.StatusServiceUnavailable, cliModelProbeResult{Error: "无法连接执行机器，请稍后重试"}
	}
	if response.Error != "" {
		return http.StatusBadGateway, cliModelProbeResult{Error: response.Error}
	}
	var models []domain.CLIModel
	if err := json.Unmarshal(response.Payload, &models); err != nil {
		return http.StatusBadGateway, cliModelProbeResult{Error: "执行机器返回了无效的模型列表"}
	}
	models = runnerLoginModelsWithEfforts(provider, models)
	if len(models) == 0 {
		return http.StatusOK, cliModelProbeResult{Error: "账号没有返回可用模型，可以手动添加模型"}
	}
	return http.StatusOK, cliModelProbeResult{Models: models, Source: "runner"}
}

func runnerLoginModelsWithEfforts(provider string, models []domain.CLIModel) []domain.CLIModel {
	models = slices.DeleteFunc(slices.Clone(models), func(model domain.CLIModel) bool {
		return model.ID == assistantDefaultModel || model.ID == provider+":"+assistantDefaultModel || !assistantValidEngineModel(model.ID)
	})
	if provider == runtime.AgentCLIAntigravity {
		models = runtime.FoldAgyAccountModels(models)
	}
	for i, model := range models {
		levels := append([]string{}, assistantModelEffortsInCatalog(provider+":"+model.ID, models, true)...)
		if model.ReasoningEfforts != nil {
			models[i].ReasoningEfforts = &levels
		} else {
			models[i].DiscoveredReasoningEfforts = &levels
		}
	}
	return models
}
