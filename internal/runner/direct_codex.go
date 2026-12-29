package runner

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// CodexDesktopWorker is optional. A graphics session alone never advertises a CLI.
type CodexDesktopWorker interface {
	BackgroundWorker
	CodexReady() bool
}

// Call only after checking the current desktop connection's Ready state.
func (d *Daemon) desktopCodexReady() bool {
	host, ok := d.cfg.DesktopWorker.(CodexDesktopWorker)
	return runtime.GOOS == "windows" && d.cfg.WindowsService && d.cfg.Direct && ok && host.CodexReady()
}

// ProjectDesktopCodexTask is the single-invocation, local-login subset shared
// by both ends of the desktop connection. Never forward a claim wholesale.
func ProjectDesktopCodexTask(t domain.RunnerTask) (domain.RunnerTask, error) {
	inv := t.Invocation
	if runtime.GOOS != "windows" || t.ID == "" || t.Provider != "codex" || t.Action != "" || t.Command != "" || len(t.Args) != 0 || strings.TrimSpace(t.Prompt) == "" ||
		t.DesiredState != "" || t.Attempt != 1 || t.MaxAttempts != 1 || !validWorkspaceOwner(t.RunID) || !validServiceWorkspace(t) || t.NodeID == "" ||
		t.Sandbox == nil || t.Sandbox.Dockerfile != nil || inv == nil || inv.RunID != t.RunID || inv.NodeID != t.NodeID || inv.InvocationID == "" ||
		inv.Executor.Kind != "codex" || inv.CredentialSource != domain.RuntimeAuthLocal || inv.DirectScriptLanguage != "" || inv.ResumeSessionID != "" {
		return domain.RunnerTask{}, errors.New("invalid local desktop Codex invocation")
	}
	p := t.Sandbox.Profile
	if p.Driver != domain.SandboxDriverWindowsDirect || p.DirectRunnerID != t.RunnerID || domain.ValidateFrozenSandbox(p) != nil {
		return domain.RunnerTask{}, errors.New("desktop Codex requires a matching Windows direct profile")
	}
	// Only the built-in workspace-write invocation may use the user's CLI.
	// Neither custom flags nor a profile environment may select another login.
	ex := inv.Executor
	if len(p.Environment) != 0 || ex.Protocol != "jsonl" ||
		!slices.Equal(ex.Args, []string{"exec", "--json", "--sandbox", "workspace-write", "--skip-git-repo-check"}) ||
		domain.ValidateCLIModelID(ex.Model) != nil || strings.HasPrefix(ex.Model, "-") || domain.ValidateAgentEffort(ex.Effort, ex.Kind) != nil ||
		strings.HasPrefix(t.Prompt, "-") {
		return domain.RunnerTask{}, errors.New("unsupported desktop Codex command or environment")
	}
	if r := t.Sandbox.Requirements; r != nil && (r.BunFS || r.RunnerLoginRelay || len(r.CLIStates) > 0) {
		return domain.RunnerTask{}, errors.New("unsupported desktop Codex sandbox requirements")
	}
	a := inv.Agent
	if len(t.ProjectCredentialIDs)+len(t.ProjectCredentialEnv)+len(inv.MCPCallServers)+len(inv.Assets.MCPServers)+len(inv.Assets.MCPFiles) != 0 ||
		a.PlatformMCP || a.KnowledgeBase || len(a.MCPServers)+len(a.Hooks) != 0 || inv.CodexAPIKey != "" || inv.CodexBaseURL != "" ||
		len(inv.ArchivedFiles)+len(inv.Artifacts)+len(inv.RetainedOutputSHA256) != 0 ||
		inv.ArtifactDirectory != "" || inv.RepositoryPreview != nil || !inv.ReportOutputs || !inv.ArtifactTransfer {
		return domain.RunnerTask{}, errors.New("unsupported desktop Codex inputs or output mode")
	}
	var inputs []domain.RunnerInputFile
	paths := make(map[string]bool)
	for _, input := range inv.Inputs {
		// Legacy archive restoration writes at original output locations. A
		// Desktop task gets upstream files only at the managed input aliases.
		if input.Restore {
			continue
		}
		if !validDesktopInputPath(input.Path) || paths[strings.ToLower(input.Path)] {
			return domain.RunnerTask{}, errors.New("invalid desktop Codex input path")
		}
		if input.ArtifactID != "" {
			if digest, err := hex.DecodeString(input.SHA256); err != nil || len(digest) != 32 || input.SHA256 != strings.ToLower(input.SHA256) || input.Content != "" {
				return domain.RunnerTask{}, errors.New("invalid desktop Codex artifact reference")
			}
		} else if input.SHA256 != "" || len(input.Content) > domain.MaxInlineRunnerArtifactBytes {
			return domain.RunnerTask{}, errors.New("invalid desktop Codex inline input")
		}
		paths[strings.ToLower(input.Path)] = true
		inputs = append(inputs, input)
	}
	for _, path := range inv.StaleInputs {
		if !validDesktopInputPath(path) || paths[strings.ToLower(path)] {
			return domain.RunnerTask{}, errors.New("invalid desktop Codex stale input path")
		}
		paths[strings.ToLower(path)] = true
	}
	repos := invocationRepositories(inv)
	if len(repos) != 1 || len(inv.GitSSHKeys) != 0 {
		return domain.RunnerTask{}, errors.New("desktop Codex requires one repository without supplied credentials")
	}
	repo := repos[0]
	if local := repo.LocalGit; local != nil {
		if local.RunnerID != t.RunnerID || local.OwnerUserID <= 0 || local.ProjectID == "" || local.ProjectID != p.ProjectID ||
			local.RepositoryID == "" || local.RepositoryID != repo.RepositoryID || local.BaseRef != repo.Ref ||
			!domain.ValidLocalGitBaseRef(local.BaseRef) || !domain.ValidLocalGitCommit(local.BaseCommit) ||
			!domain.ValidNewWorkBranchName(repo.WorkBranch) || repo.CloneURL != "" || repo.UseSSH || repo.GitToken != "" ||
			repo.RequireExistingWorkBranch || repo.CreateNewWorkBranch {
			return domain.RunnerTask{}, errors.New("desktop Codex requires a matching registered local Git source")
		}
		frozen := *local
		repo.LocalGit = &frozen
	} else {
		_, _, urlErr := gitwork.GitHTTPRepositoryURL(repo.CloneURL)
		endpoint, ok := gitwork.GitHTTPRemoteEndpoint(repo.CloneURL)
		if urlErr != nil || !ok || repo.UseSSH || repo.GitToken != "" {
			return domain.RunnerTask{}, errors.New("desktop Codex requires an HTTP(S) clone URL without credentials")
		}
		// Hydrated credentials for unrelated sites are omitted from the desktop task.
		if _, bound := inv.GitHTTPCredentials[endpoint.Scope()]; bound {
			return domain.RunnerTask{}, errors.New("desktop Codex does not support credentials for this repository")
		}
	}
	if repo.PreserveCheckout ||
		repo.PushIntegrate || repo.IntegrateBranch != "" || repo.SharedPushTarget != "" || repo.DefaultBranch != "" ||
		(repo.Dir != "" && !validCodexPath(repo.Dir)) {
		return domain.RunnerTask{}, errors.New("unsupported desktop Codex checkout")
	}
	repo.SyncWorkBranch = false
	for _, path := range inv.OutputFiles {
		if !validCodexPath(path) {
			return domain.RunnerTask{}, errors.New("invalid desktop Codex output path")
		}
	}
	if (inv.GateResultPath != "" && !slices.Contains(inv.OutputFiles, inv.GateResultPath)) || !declaredCodexPaths(inv, inv.FreshOutputFiles) {
		return domain.RunnerTask{}, errors.New("undeclared desktop Codex output")
	}
	return domain.RunnerTask{
		ID: t.ID, RunnerID: t.RunnerID, RunID: t.RunID, NodeID: t.NodeID, Attempt: 1, MaxAttempts: 1, Provider: t.Provider, Workspace: t.Workspace, Prompt: t.Prompt,
		Sandbox: &domain.RunnerSandboxSpec{
			Profile:      domain.SandboxProfile{ID: p.ID, ProjectID: p.ProjectID, Driver: p.Driver, DirectRunnerID: p.DirectRunnerID},
			Requirements: &domain.RunnerSandboxRequirements{PrivateHome: true},
		},
		Invocation: &domain.RunnerInvocation{
			RunID: t.RunID, NodeID: t.NodeID, InvocationID: inv.InvocationID, Language: inv.Language, CredentialSource: domain.RuntimeAuthLocal,
			Executor: inv.Executor,
			Agent: domain.AgentDefinition{
				ID: a.ID, Name: a.Name, Version: a.Version, ProjectID: a.ProjectID,
				Prompt: a.Prompt, Rules: a.Rules, Skills: a.Skills,
				ExecutorID: a.ExecutorID, Model: a.Model, Effort: a.Effort,
			},
			Assets: inv.Assets, HumanContext: inv.HumanContext, DisableBrowser: true,
			Repositories: []domain.RunnerRepository{repo}, GitUserName: inv.GitUserName, GitUserEmail: inv.GitUserEmail,
			GateResultPath: inv.GateResultPath, ReportOutputs: true, ArtifactTransfer: true, RecoverOutputs: inv.RecoverOutputs,
			OutputFiles: slices.Clone(inv.OutputFiles), FreshOutputFiles: slices.Clone(inv.FreshOutputFiles),
			Inputs: inputs, StaleInputs: slices.Clone(inv.StaleInputs),
		},
	}, nil
}

func validDesktopInputPath(path string) bool {
	_, err := filepath.Localize(path)
	return err == nil && validCodexPath(path) && strings.HasPrefix(path, ".agentflow/inputs/") &&
		!slices.ContainsFunc(strings.Split(path, "/"), func(part string) bool { return strings.TrimRight(part, " .") != part })
}

func hasDesktopInputs(inv *domain.RunnerInvocation) bool {
	return inv != nil && len(inv.Inputs)+len(inv.StaleInputs) != 0
}

// This callback is local to the task pipe. No platform client or credentials
// are held by the Desktop process.
type desktopInputPreparationKey struct{}

type prepareDesktopInputs func(context.Context) error

func validCodexPath(path string) bool {
	return domain.SafeWorkspaceRelPath(path) && !strings.Contains(path, ":")
}

func declaredCodexPaths(inv *domain.RunnerInvocation, paths []string) bool {
	for _, path := range paths {
		if !slices.Contains(inv.OutputFiles, path) {
			return false
		}
	}
	return true
}

func validDesktopCodexResult(task domain.RunnerTask, r CompleteRequest) bool {
	if r.ProcessTreeExitedAttempt != 0 && (task.Attempt < 1 || r.ProcessTreeExitedAttempt != task.Attempt) {
		return false
	}
	inv := task.Invocation
	out := r.Outputs
	r.Outputs = nil
	r.ProcessTreeExitedAttempt = 0
	if !validBackgroundResult(r) {
		return false
	}
	if out == nil {
		return r.Status != domain.RunnerTaskSuccess
	}
	if len(out.FileBlobs) != 0 || out.RecoveryState != "" || out.DockerExit != "" || out.RepositoryPreview != "" {
		return false
	}
	for path := range out.Files {
		if path == "" || path != inv.GateResultPath {
			return false
		}
	}
	for path := range out.FileErrors {
		if !slices.Contains(inv.OutputFiles, path) {
			return false
		}
	}
	return declaredCodexPaths(inv, out.TooLarge) && declaredCodexPaths(inv, out.FreshOutputFiles)
}
