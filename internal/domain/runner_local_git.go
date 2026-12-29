package domain

import (
	"slices"
	"strings"
)

const (
	RepositoryProviderRunnerLocalGit  = "runner-local-git"
	RunnerCapabilityWindowsLocalGitV1 = "windows-local-git-v1"
)

// RunnerLocalGitSource records the machine and owner on the repository.
// The runner resolves the absolute source path from its protected local config.
type RunnerLocalGitSource struct {
	RunnerID    string `json:"runnerId"`
	OwnerUserID int64  `json:"ownerUserId"`
}

// RunnerLocalGitSnapshot freezes the source selection and expected commit.
type RunnerLocalGitSnapshot struct {
	RunnerLocalGitSource
	ProjectID    string `json:"projectId"`
	RepositoryID string `json:"repositoryId"`
	BaseRef      string `json:"baseRef"`
	BaseCommit   string `json:"baseCommit"`
}

func ValidLocalGitBaseRef(ref string) bool {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	return ok && len(ref) <= 255 && ValidNewWorkBranchName(branch)
}

func ValidLocalGitCommit(commit string) bool {
	return (len(commit) == 40 || len(commit) == 64) && strings.Trim(commit, "0") != "" &&
		strings.IndexFunc(commit, func(r rune) bool {
			return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
		}) == -1
}

func (r Runner) SupportsWindowsLocalGit() bool {
	if !r.SupportsWindowsDirect() {
		return false
	}
	for _, runtime := range r.Runtimes {
		if runtime.Provider == "codex" && runtime.Status == RuntimeStatusOnline &&
			slices.Contains(runtime.Capabilities, RunnerCapabilityWindowsLocalGitV1) {
			return true
		}
	}
	return false
}
