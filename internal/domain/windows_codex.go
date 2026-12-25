package domain

import (
	"errors"
	"slices"
	"strings"
)

// This capability describes one verified, read-only Codex LOOP. It never
// means that Windows can run arbitrary native or Docker sandbox commands.
const (
	RunnerVersionWindowsCodex     = "0.13.9"
	RuntimeCapabilityWindowsCodex = "windows_codex_loop_v1"
	WindowsCodexUnavailable       = "Windows 个人机器的 Codex 只读沙箱与本机账号登录尚未验证，不能执行任务"
	WindowsWorkspaceUnavailable   = "Windows 个人机器不支持工作区操作、对话或维护"
)

func (r Runner) IsWindows() bool {
	return strings.EqualFold(strings.TrimSpace(r.OS), "windows")
}

// WindowsCodexReady requires the complete capability, never just a binary
// discovered on PATH or the presence of a non-disabled runtime.
func (r Runner) WindowsCodexReady() bool {
	if !r.IsWindows() || r.Arch != "amd64" || r.RunnerVersion != RunnerVersionWindowsCodex ||
		r.OwnerUserID <= 0 || r.Status != RunnerStatusOnline || r.NativeSandboxAvailable ||
		r.MaxConcurrency != 1 || r.RunLimit != 1 || len(r.Runtimes) != 1 {
		return false
	}
	return r.Runtimes[0].WindowsCodexReady()
}

func (rt RunnerRuntime) WindowsCodexReady() bool {
	return rt.WindowsCatalogReady() && rt.Capabilities[0] == RuntimeCapabilityWindowsCodex
}

// WindowsCodexSelection is frozen in the Run and carried by its invocation.
// The account catalog stays on the machine record. No credentials travel.
type WindowsCodexSelection struct {
	MaterialPath   string               `json:"materialPath,omitempty"`
	MaterialSHA256 string               `json:"materialSHA256,omitempty"`
	Identity       WindowsCodexIdentity `json:"identity"`
	GateResultPath string               `json:"gateResultPath"`
	RunnerID       string               `json:"runnerId"`
	OwnerUserID    int64                `json:"ownerUserId"`
	ProjectID      string               `json:"projectId"`
	NodeID         string               `json:"nodeId"`
	AgentID        string               `json:"agentId"`
	AgentVersion   int                  `json:"agentVersion"`
	CLIVersion     string               `json:"cliVersion"`
	Model          string               `json:"model"`
	Effort         string               `json:"effort"`
}

func (s WindowsCodexSelection) validModel() bool {
	return ValidateCLIModelID(s.Model) == nil && s.Model != "default" && s.Model != "codex:default" &&
		!strings.HasPrefix(s.Model, "-") && slices.Contains(ExecutorEffortLevels["codex"], s.Effort)
}

func (r Runner) CheckWindowsCodexSelection(s *WindowsCodexSelection) error {
	if !r.WindowsCodexReady() {
		return errors.New(WindowsCodexUnavailable)
	}
	if s == nil || s.RunnerID != r.ID || s.OwnerUserID != r.OwnerUserID || !r.SharedWithProject(s.ProjectID) ||
		s.CLIVersion != r.Runtimes[0].Version {
		return errors.New("Windows 执行机器、机主、项目授权或 Codex 版本已变化，请重新检查")
	}
	if s.Identity != r.Runtimes[0].WindowsIdentity {
		return errors.New("Windows Codex 登录账号或工作区已变化，请重新选择")
	}
	catalog := WindowsCodexCatalog{Identity: r.Runtimes[0].WindowsIdentity, Version: r.Runtimes[0].Version, Models: r.LoginModels["codex"]}
	if catalog.Matches(*s) {
		return nil
	}
	return errors.New("请选择该机器本机登录已发现的 Codex 模型和推理等级")
}

func (s WindowsCodexSelection) CheckRole(role AgentDefinition) error {
	if role.ExecutorID != "codex" || role.ID != s.AgentID || role.Version != s.AgentVersion ||
		role.Model != s.Model || role.Effort != s.Effort || role.PlatformMCP || role.KnowledgeBase ||
		len(role.Hooks)+len(role.Rules)+len(role.Skills)+len(role.MCPServers)+len(role.ArtifactOutputs)+
			len(role.Verification)+len(role.Interventions) != 0 || role.Loop.Enabled {
		return errors.New("Windows 仅支持固定模型的 Codex 角色和内置 Gate，不支持额外资产、脚本或循环")
	}
	return nil
}

func (p SandboxProfile) WindowsCodexProfile() bool {
	return p.ID != "" && p.Driver == SandboxDriverNative && !p.Privileged && !p.DependencyCache &&
		!p.HasCPUMemoryLimits() && p.StorageMiB == 0 && p.Dockerfile == nil && p.DockerfileID == "" && len(p.Environment) == 0
}

// CheckWindowsCodexTask runs before leasing or preparing files. The daemon
// calls it again with its own inventory and saved machine ID.
func (t RunnerTask) CheckWindowsCodexTask(runnerID string, runtimes []RunnerRuntime) error {
	if len(runtimes) != 1 || !runtimes[0].WindowsCodexReady() {
		return errors.New(WindowsCodexUnavailable)
	}
	if runnerID == "" || t.RunnerID != runnerID || t.Provider != "codex" || t.RunID == "" ||
		!SafeWorkspaceRelPath(t.RunID) || strings.Contains(t.RunID, "/") || t.Command != "" || len(t.Args) != 0 ||
		t.Sandbox == nil || !t.Sandbox.Profile.WindowsCodexProfile() || t.Sandbox.Dockerfile != nil || t.Sandbox.Requirements != nil ||
		len(t.ProjectCredentialIDs)+len(t.ProjectCredentialEnv) != 0 || t.GitSSHKnownHosts != nil || t.PreviewArchive != nil {
		return errors.New("Windows 仅接受显式绑定本机、使用只读配置的 Codex LOOP 任务")
	}
	if t.Action == RunnerTaskActionCleanupRun && t.ID == "rt-cleanup-"+t.RunID && t.Invocation == nil &&
		t.NodeID == "" && t.Workspace == "runs/"+t.RunID {
		return nil
	}
	inv := t.Invocation
	if t.Action != "" || t.MaxAttempts != 1 || t.Workspace != "runs/"+t.RunID+"/workspace" ||
		t.NodeID == "" || inv == nil || inv.WindowsCodex == nil || inv.InvocationID == "" ||
		inv.RunID != t.RunID || inv.NodeID != t.NodeID || inv.CredentialSource != RuntimeAuthLocal ||
		inv.ResumeSessionID != "" || !inv.DisableBrowser || !inv.ReportOutputs ||
		!SafeWorkspaceRelPath(inv.GateResultPath) || !strings.HasPrefix(inv.GateResultPath, ".agentflow/gate-results/") ||
		inv.GateResultPath != inv.WindowsCodex.GateResultPath || len(inv.OutputFiles) != 1 || inv.OutputFiles[0] != inv.GateResultPath {
		return errors.New("Windows 仅接受使用本机登录、含内置 Gate 的全新单节点 Codex 调用")
	}
	s, ex := inv.WindowsCodex, inv.Executor
	if s.RunnerID != runnerID || s.OwnerUserID <= 0 || s.ProjectID == "" || s.NodeID != t.NodeID ||
		s.Identity != runtimes[0].WindowsIdentity || s.CLIVersion != runtimes[0].Version || !s.validModel() || ex.Kind != "codex" || ex.ID != "codex" ||
		ex.Binary != "" || len(ex.Args) != 0 || ex.Protocol != "jsonl" || ex.Model != s.Model || ex.Effort != s.Effort {
		return errors.New("Windows Codex 调用与冻结的机器、版本、模型或推理等级不一致")
	}
	if err := s.CheckRole(inv.Agent); err != nil {
		return err
	}
	a := inv.Assets
	if len(a.Rules)+len(a.Skills)+len(a.MCPServers)+len(a.MCPFiles)+len(a.SkillFiles)+len(inv.MCPCallServers) != 0 ||
		inv.HumanContext != "" || inv.CodexContextWindow != 0 || inv.ArtifactDirectory != "" || inv.RecoverOutputs ||
		inv.GitUserEmail != "" || inv.GitUserName != "" || inv.CodeBuddyInternetEnvironment != "" ||
		inv.AgentCLIProtocol != "" || len(inv.AgentCLIModels)+len(inv.RetainedOutputSHA256) != 0 ||
		inv.Repository != nil || inv.RepositoryPreview != nil || inv.RepositoryPreparationFallback || len(inv.Repositories) != 0 ||
		inv.GitSSHUserID != 0 || inv.GitHTTPUserID != 0 || len(inv.GitSSHKeys)+len(inv.GitHTTPCredentials) != 0 ||
		inv.CodexAPIKey != "" || inv.CodexBaseURL != "" || inv.ClaudeCodeAPIKey != "" || inv.ClaudeCodeBaseURL != "" ||
		inv.CodeBuddyAPIKey != "" || inv.CodeBuddyBaseURL != "" || inv.AgentCLIAPIKey != "" || inv.AgentCLIBaseURL != "" ||
		len(inv.Artifacts)+len(inv.Inputs)+len(inv.StaleInputs)+len(inv.ArchivedFiles)+len(inv.FreshOutputFiles) != 0 {
		return errors.New("Windows Codex 不支持额外资产、仓库、凭据或外部调用设置")
	}
	return nil
}

func (r Runner) CheckWindowsCodexDispatch(t RunnerTask) error {
	if !r.WindowsCodexReady() {
		return errors.New(WindowsCodexUnavailable)
	}
	if err := t.CheckWindowsCodexTask(r.ID, r.Runtimes); err != nil {
		return err
	}
	if t.Action == RunnerTaskActionCleanupRun {
		return nil
	}
	return r.CheckWindowsCodexSelection(t.Invocation.WindowsCodex)
}
