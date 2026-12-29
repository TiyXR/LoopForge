package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// An installed desktop process can read this sibling of the Runner binary
// through the existing installation directory ACL. Maintenance owns writes.
const desktopLocalGitFilename = "runner-local-git.json"

func installedDesktopLocalGitSource(source domain.RunnerLocalGitSnapshot) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", errors.New("local Git installation path unavailable")
	}
	return readDesktopLocalGitSource(filepath.Join(filepath.Dir(self), desktopLocalGitFilename), source)
}

func readDesktopLocalGitSource(file string, source domain.RunnerLocalGitSnapshot) (string, error) {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("local Git source is not configured on this runner")
	}
	f, err := os.Open(file)
	if err != nil {
		return "", errors.New("local Git source configuration unavailable")
	}
	defer f.Close()
	const maxConfig = 64 << 10
	content, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	var cfg struct {
		Repositories []struct {
			OwnerUserID  int64  `json:"ownerUserId"`
			RepositoryID string `json:"repositoryId"`
			Path         string `json:"path"`
		} `json:"repositories"`
	}
	if err != nil || len(content) > maxConfig || json.Unmarshal(content, &cfg) != nil {
		return "", errors.New("invalid local Git source configuration")
	}
	var path string
	found := false
	for _, entry := range cfg.Repositories {
		if entry.OwnerUserID == source.OwnerUserID && entry.RepositoryID == source.RepositoryID {
			if found || entry.Path == "" {
				return "", errors.New("ambiguous or invalid local Git source configuration")
			}
			path, found = entry.Path, true
		}
	}
	if !found {
		return "", errors.New("local Git source is not configured for the repository owner")
	}
	return path, nil
}

func (d desktopExecutor) checkoutLocalGit(ctx context.Context, workspace string, inv *domain.RunnerInvocation) error {
	if d.localGitSource == nil {
		return errors.New("local Git source configuration unavailable")
	}
	repo := inv.Repositories[0]
	frozen := *repo.LocalGit
	source, err := d.localGitSource(frozen)
	if err != nil {
		return err
	}
	runs := filepath.Dir(filepath.Dir(workspace))
	if !filepath.IsAbs(source) || workspacePathWithin(runs, source) || workspacePathWithin(source, runs) {
		return errors.New("local Git source overlaps or is outside the registered local directory scope")
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return errors.New("open local Git task workspace")
	}
	defer root.Close()
	dir := safeRunnerRepoDir(repo.Dir)
	if dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return errors.New("prepare local Git checkout directory")
		}
	}
	target := filepath.Join(workspace, dir)
	ctx = gitwork.WithWorkspaceCheckoutRoot(ctx, workspace)
	if err := gitwork.CheckoutLocalGit(ctx, source, target, frozen.BaseRef, frozen.BaseCommit, repo.WorkBranch, runnerCloneWatch(&repo)); err != nil {
		return err
	}
	return configureRepositoryGitIdentity(gitwork.WithLocalGitCheckoutCommands(ctx), target, inv.GitUserName, inv.GitUserEmail)
}
