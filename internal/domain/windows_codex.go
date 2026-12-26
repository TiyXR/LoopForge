package domain

import (
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// Each Windows runner build advertises exactly one matching Codex protocol.
// None of these capabilities enables a general native or Docker command runner.
const (
	RunnerVersionWindowsCodex        = "0.13.10"
	RuntimeCapabilityWindowsCodex    = "windows_codex_loop_v1"
	RunnerVersionWindowsRoles        = "0.13.12"
	RuntimeCapabilityWindowsRoles    = "windows_codex_loop_v2"
	RunnerVersionWindowsParallel     = "0.13.13"
	RuntimeCapabilityWindowsParallel = "windows_codex_loop_v3"
	WindowsCodexUnavailable          = "Windows 个人机器的 Codex 只读沙箱与本机账号登录尚未验证，不能执行任务"
	WindowsWorkspaceUnavailable      = "Windows 个人机器不支持工作区操作、对话或维护"
)

func (r Runner) IsWindows() bool {
	return strings.EqualFold(strings.TrimSpace(r.OS), "windows")
}

func WindowsRolesSupported(version string) bool {
	return version == RunnerVersionWindowsRoles || version == RunnerVersionWindowsParallel
}

// Old Windows daemons can execute only one task, regardless of the CLI flags.
func (r Runner) SerialWindowsRunner() bool {
	return r.IsWindows() && r.RunnerVersion != RunnerVersionWindowsParallel
}

func (r Runner) InitialRunLimit() int {
	if r.SerialWindowsRunner() {
		return 1
	}
	return DefaultRunnerRunLimit
}

// WindowsCodexReady requires the complete capability, never just a binary
// discovered on PATH or the presence of a non-disabled runtime.
func (r Runner) WindowsCodexReady() bool {
	return r.CanProbeWindowsCodex() && r.Runtimes[0].Status == RuntimeStatusOnline
}

// WindowsCodexCapability is an exact protocol match, not a minimum version.
func WindowsCodexCapability(version string) string {
	switch version {
	case RunnerVersionWindowsCodex:
		return RuntimeCapabilityWindowsCodex
	case RunnerVersionWindowsRoles:
		return RuntimeCapabilityWindowsRoles
	case RunnerVersionWindowsParallel:
		return RuntimeCapabilityWindowsParallel
	}
	return ""
}

func (rt RunnerRuntime) WindowsCodexReady() bool {
	return rt.WindowsCodexReadyFor(RunnerVersionWindowsCodex) || rt.WindowsCodexReadyFor(RunnerVersionWindowsRoles) ||
		rt.WindowsCodexReadyFor(RunnerVersionWindowsParallel)
}

func (rt RunnerRuntime) WindowsCodexReadyFor(version string) bool {
	capability := WindowsCodexCapability(version)
	return capability != "" && len(rt.Capabilities) == 1 && rt.Capabilities[0] == capability &&
		rt.Provider == "codex" && rt.Status == RuntimeStatusOnline && rt.AuthMode == RuntimeAuthLocal &&
		rt.WindowsIdentity.Valid() && rt.Version == WindowsCodexVersion
}

type WindowsRoleSummary struct {
	Key          string `json:"key"`
	NodeID       string `json:"nodeId"`
	AgentID      string `json:"agentId"`
	AgentVersion int    `json:"agentVersion"`
}

// WindowsCodexSelection is frozen in the Run and carried by its invocation.
// The account catalog stays on the machine record. No credentials travel.
type WindowsCodexSelection struct {
	WorkflowID       string `json:"workflowId"`
	WorkflowRevision int    `json:"workflowRevision"`
	RunnerVersion    string `json:"runnerVersion"`
	SandboxProfileID string `json:"sandboxProfileId"`
	AuthMode         string `json:"authMode"`
	AgentPromptHash  string `json:"agentPromptHash"`
	MaterialPath     string `json:"materialPath,omitempty"`
	MaterialSHA256   string `json:"materialSHA256,omitempty"`
	RoleSetSHA256    string `json:"roleSetSHA256,omitempty"`

	RequirementID       string `json:"requirementId,omitempty"`
	RequirementRevision int    `json:"requirementRevision,omitempty"`
	PreviousRunID       string `json:"previousRunId,omitempty"`

	Roles          [5]WindowsRoleSummary `json:"roles,omitzero"`
	RepositoryID   string                `json:"repositoryId,omitempty"`
	TaskBranch     string                `json:"taskBranch,omitempty"`
	Service        string                `json:"service,omitempty"`
	BaselineSHA    string                `json:"baselineSha,omitempty"`
	Identity       WindowsCodexIdentity  `json:"identity"`
	GateResultPath string                `json:"gateResultPath"`
	RunnerID       string                `json:"runnerId"`
	OwnerUserID    int64                 `json:"ownerUserId"`
	ProjectID      string                `json:"projectId"`
	NodeID         string                `json:"nodeId"`
	AgentID        string                `json:"agentId"`
	AgentVersion   int                   `json:"agentVersion"`
	CLIVersion     string                `json:"cliVersion"`
	Model          string                `json:"model"`
	Effort         string                `json:"effort"`
}

func ValidWindowsMaterialPath(name string) bool {
	if !SafeWorkspaceRelPath(name) || ValidateRelativeFilePath(name) != nil || strings.ContainsAny(name, "*?") || name != strings.TrimSpace(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}
func (s WindowsCodexSelection) ValidMaterial() bool {
	_, err := hex.DecodeString(s.MaterialSHA256)
	return ValidWindowsMaterialPath(s.MaterialPath) && len(s.MaterialSHA256) == 64 && err == nil &&
		s.RoleSetSHA256 == "" && s.Roles == [5]WindowsRoleSummary{} && s.RepositoryID == "" &&
		s.TaskBranch == "" && s.Service == "" && s.BaselineSHA == "" &&
		s.RequirementID == "" && s.RequirementRevision == 0 && s.PreviousRunID == ""
}

func (g GateResult) MatchesWindowsCodexResult(line string) bool {
	return g.Decision == "pass" && g.matchesWindowsLine(line)
}

func (g GateResult) MatchesWindowsSubmission(line string, role bool) bool {
	return g.MatchesWindowsCodexResult(line) || role && (g.Decision == "fail" || g.Decision == "rework") && g.matchesWindowsLine(line)
}

func (g GateResult) matchesWindowsLine(line string) bool {
	return strings.TrimSpace(g.Reason) != "" && g.Reason == line &&
		len(line) <= 4000 && !strings.ContainsAny(line, "\r\n\x00") &&
		len(g.Route)+len(g.Findings) == 0 && g.ActionRequired == "" && g.Summary == ""
}

func (s WindowsCodexSelection) validModel() bool {
	return ValidateCLIModelID(s.Model) == nil && s.Model != "default" && s.Model != "codex:default" &&
		!strings.HasPrefix(s.Model, "-") && slices.Contains(ExecutorEffortLevels["codex"], s.Effort)
}

func (r Runner) WindowsCatalog() WindowsCodexCatalog {
	if !r.WindowsCodexReady() {
		return WindowsCodexCatalog{}
	}
	return WindowsCodexCatalog{Identity: r.Runtimes[0].WindowsIdentity, Version: r.Runtimes[0].Version, Models: r.LoginModels["codex"]}
}

func (r Runner) CheckWindowsCodexSelection(s *WindowsCodexSelection) error {
	if !r.WindowsCodexReady() {
		return errors.New(WindowsCodexUnavailable)
	}
	if s == nil || s.RunnerID != r.ID || s.OwnerUserID != r.OwnerUserID || !r.SharedWithProject(s.ProjectID) ||
		s.RunnerVersion != r.RunnerVersion || s.CLIVersion != r.Runtimes[0].Version || s.AuthMode != RuntimeAuthLocal {
		return errors.New("Windows 执行机器、机主、项目授权或 Codex 版本已变化，请重新检查")
	}
	if s.Identity != r.Runtimes[0].WindowsIdentity {
		return errors.New("Windows Codex 登录账号或工作区已变化，请重新选择")
	}
	if r.WindowsCatalog().Matches(*s) {
		return nil
	}
	return errors.New("请选择该机器本机登录已发现的 Codex 模型和推理等级")
}

func (s WindowsCodexSelection) CheckRole(role AgentDefinition) error {
	if role.WindowsOutputSchema != "" || role.ProjectID != s.ProjectID || role.Shared || role.ExecutionRunnerID != s.RunnerID ||
		role.ExecutorID != "codex" || role.ID != s.AgentID || role.Version < 1 || role.Version != s.AgentVersion ||
		role.WindowsMaterialPath != s.MaterialPath || !ValidWindowsMaterialPath(s.MaterialPath) || !strings.Contains(role.Prompt, s.MaterialPath) || !strings.Contains(role.Prompt, "submit_gate_result") ||
		strings.Contains(role.Prompt, "{{") || ContentHash(role.Prompt) != s.AgentPromptHash ||
		role.Model != s.Model || role.Effort != s.Effort || role.PlatformMCP || role.KnowledgeBase ||
		len(role.Hooks)+len(role.Rules)+len(role.Skills)+len(role.MCPServers)+len(role.ArtifactOutputs)+
			len(role.Verification)+len(role.Interventions) != 0 || role.Loop.Enabled {
		return errors.New("请使用本项目同机的固定 Codex 角色，在角色和说明中指定同一份只读材料并声明 submit_gate_result，关闭变量、附加资产和循环")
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
	if t.Action != RunnerTaskActionCleanupRun && (len(runtimes) != 1 || !runtimes[0].WindowsCodexReady()) {
		return errors.New(WindowsCodexUnavailable)
	}
	if runnerID == "" || t.RunnerID != runnerID || t.Provider != "codex" || t.RunID == "" ||
		!SafeWorkspaceRelPath(t.RunID) || strings.Contains(t.RunID, "/") || t.Command != "" || len(t.Args) != 0 ||
		t.Sandbox == nil || !t.Sandbox.Profile.WindowsCodexProfile() || t.Sandbox.Dockerfile != nil || t.Sandbox.Requirements != nil ||
		len(t.ProjectCredentialIDs)+len(t.ProjectCredentialEnv) != 0 || t.GitSSHKnownHosts != nil || t.PreviewArchive != nil {
		return errors.New("Windows 仅接受显式绑定本机、使用只读配置的 Codex LOOP 任务")
	}
	if t.Action == RunnerTaskActionCleanupRun {
		if t.ID != "rt-cleanup-"+t.RunID || t.Invocation != nil || t.NodeID != "" || t.Workspace != "runs/"+t.RunID || t.Prompt != "" {
			return errors.New("Windows 清理任务与运行工作区不一致")
		}
		return nil
	}
	inv := t.Invocation
	if t.Action != "" || t.MaxAttempts != 1 ||
		t.NodeID == "" || inv == nil || inv.WindowsCodex == nil || inv.InvocationID == "" ||
		inv.RunID != t.RunID || inv.NodeID != t.NodeID || inv.CredentialSource != RuntimeAuthLocal ||
		inv.ResumeSessionID != "" || !inv.DisableBrowser || !inv.ReportOutputs ||
		!SafeWorkspaceRelPath(inv.GateResultPath) || !strings.HasPrefix(inv.GateResultPath, ".agentflow/gate-results/") ||
		inv.GateResultPath != inv.WindowsCodex.GateResultPath {
		return errors.New("Windows 仅接受使用本机登录、含内置 Gate 的全新 Codex 调用")
	}
	s, ex := inv.WindowsCodex, inv.Executor
	if s.WorkflowID == "" || s.WorkflowRevision < 1 || !runtimes[0].WindowsCodexReadyFor(s.RunnerVersion) ||
		s.AuthMode != RuntimeAuthLocal || s.SandboxProfileID != t.Sandbox.Profile.ID || t.Sandbox.Profile.ProjectID != s.ProjectID ||
		t.Sandbox.Profile.Shared {
		return errors.New("Windows 任务的流程、执行器、沙箱或登录未冻结")
	}
	if s.RunnerID != runnerID || s.OwnerUserID <= 0 || s.ProjectID == "" || s.NodeID != t.NodeID ||
		s.Identity != runtimes[0].WindowsIdentity || s.CLIVersion != runtimes[0].Version || !s.validModel() || ex.Kind != "codex" || ex.ID != "codex" ||
		ex.Binary != "" || len(ex.Args) != 0 || ex.Protocol != "jsonl" || ex.Model != s.Model || ex.Effort != s.Effort {
		return errors.New("Windows Codex 调用与冻结的机器、版本、模型或推理等级不一致")
	}
	a := inv.Assets
	if inv.WindowsRole != nil {
		if err := t.checkWindowsRoleInvocation(); err != nil {
			return err
		}
	} else {
		if inv.WindowsCandidateSHA != "" || inv.WindowsFeedback != "" || inv.NodeAttempt != 0 || t.Workspace != "runs/"+t.RunID+"/workspace" || t.Prompt != inv.Agent.Prompt ||
			len(a.Rules)+len(inv.Inputs) != 0 || len(inv.OutputFiles) != 1 || inv.OutputFiles[0] != inv.GateResultPath || !s.ValidMaterial() {
			return errors.New("Windows 只读任务的材料、工作区或角色说明未冻结")
		}
		if err := s.CheckRole(inv.Agent); err != nil {
			return err
		}
	}
	if len(a.Skills)+len(a.MCPServers)+len(a.MCPFiles)+len(a.SkillFiles)+len(inv.MCPCallServers) != 0 ||
		inv.HumanContext != "" || inv.CodexContextWindow != 0 || inv.ArtifactDirectory != "" || inv.RecoverOutputs ||
		inv.GitUserEmail != "" || inv.GitUserName != "" || inv.CodeBuddyInternetEnvironment != "" ||
		inv.AgentCLIProtocol != "" || len(inv.AgentCLIModels)+len(inv.RetainedOutputSHA256) != 0 ||
		inv.Repository != nil || inv.RepositoryPreview != nil || inv.RepositoryPreparationFallback || len(inv.Repositories) != 0 ||
		inv.GitSSHUserID != 0 || inv.GitHTTPUserID != 0 || len(inv.GitSSHKeys)+len(inv.GitHTTPCredentials) != 0 ||
		inv.CodexAPIKey != "" || inv.CodexBaseURL != "" || inv.ClaudeCodeAPIKey != "" || inv.ClaudeCodeBaseURL != "" ||
		inv.CodeBuddyAPIKey != "" || inv.CodeBuddyBaseURL != "" || inv.AgentCLIAPIKey != "" || inv.AgentCLIBaseURL != "" ||
		len(inv.Artifacts)+len(inv.StaleInputs)+len(inv.ArchivedFiles)+len(inv.FreshOutputFiles) != 0 {
		return errors.New("Windows Codex 不支持额外资产、仓库、凭据或外部调用设置")
	}
	return nil
}

// The worker owns this empty per-attempt directory. It never contains the
// host checkout and can be collected by the existing run cleanup operation.
func WindowsRoleWorkspace(runID, nodeID string, attempt int) string {
	return "runs/" + runID + "/nodes/" + nodeID + "/" + strconv.Itoa(attempt) + "/workspace"
}

func (t RunnerTask) checkWindowsRoleInvocation() error {
	inv := t.Invocation
	if !WindowsRolesSupported(inv.WindowsCodex.RunnerVersion) || inv.NodeAttempt < 1 ||
		!SafeWorkspaceRelPath(t.NodeID) || strings.Contains(t.NodeID, "/") ||
		t.Workspace != WindowsRoleWorkspace(t.RunID, t.NodeID, inv.NodeAttempt) ||
		inv.GateResultPath != ".agentflow/gate-results/"+t.NodeID+"/attempt-"+strconv.Itoa(inv.NodeAttempt)+".json" {
		return errWindowsRole
	}
	if err := inv.WindowsRole.Check(t); err != nil {
		return err
	}
	if !slices.Equal(inv.OutputFiles, []string{inv.Agent.ArtifactOutputs[0].Path, inv.GateResultPath}) {
		return errWindowsRole
	}
	for _, input := range inv.Inputs {
		if _, err := hex.DecodeString(input.SHA256); err != nil || input.ArtifactID == "" || len(input.SHA256) != 64 ||
			input.Restore || !SafeWorkspaceRelPath(input.Path) || !strings.HasPrefix(input.Path, ".agentflow/inputs/") ||
			input.Content != "" && windowsDigest(input.Content) != input.SHA256 {
			return errWindowsRole
		}
	}
	return nil
}

func (r Runner) CheckWindowsCodexDispatch(t RunnerTask) error {
	// Keep an exact cleanup queued across a lost login. The queue still
	// requires a verified owner probe before leasing any task.
	if t.Action != RunnerTaskActionCleanupRun && !r.WindowsCodexReady() {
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
