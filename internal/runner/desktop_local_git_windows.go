package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// An installed desktop process can read this sibling of the Runner binary
// through the existing installation directory ACL. Maintenance owns writes.
const desktopLocalGitFilename = "runner-local-git.json"

// This receipt lives in the Run directory, outside the model's workspace.
const desktopLocalGitReceipt = "local-git-checkout-v1"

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
	runDir := filepath.Dir(workspace)
	runs := filepath.Dir(runDir)
	if !filepath.IsAbs(source) || workspacePathWithin(runs, source) || workspacePathWithin(source, runs) {
		return errors.New("local Git source overlaps or is outside the registered local directory scope")
	}
	run, err := os.OpenRoot(runDir)
	if err != nil {
		return errors.New("open local Git Run directory")
	}
	defer run.Close()
	dir := safeRunnerRepoDir(repo.Dir)
	target := filepath.Join(workspace, dir)
	ctx = gitwork.WithWorkspaceCheckoutRoot(ctx, workspace)
	if info, err := run.Lstat(desktopLocalGitReceipt); err == nil {
		if !info.Mode().IsRegular() || info.Size() != 2*sha256.Size {
			return errors.New("invalid local Git checkout receipt")
		}
		recorded, err := run.ReadFile(desktopLocalGitReceipt)
		if err != nil {
			return errors.New("read local Git checkout receipt")
		}
		current, err := localGitReceipt(ctx, inv.RunID, source, target, repo.WorkBranch, frozen)
		if err != nil {
			return err
		}
		if string(recorded) != current {
			return errors.New("local Git checkout does not match this Run's recorded checkout")
		}
		return ctx.Err()
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("check local Git checkout receipt")
	}

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return errors.New("open local Git task workspace")
	}
	defer root.Close()
	if dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return errors.New("prepare local Git checkout directory")
		}
	}
	if err := gitwork.CheckoutLocalGit(ctx, source, target, frozen.BaseRef, frozen.BaseCommit, repo.WorkBranch, runnerCloneWatch(&repo)); err != nil {
		return err
	}
	if err := configureRepositoryGitIdentity(gitwork.WithLocalGitCheckoutCommands(ctx), target, inv.GitUserName, inv.GitUserEmail); err != nil {
		return err
	}
	receipt, err := localGitReceipt(ctx, inv.RunID, source, target, repo.WorkBranch, frozen)
	if err != nil {
		return err
	}
	file, err := run.OpenFile(desktopLocalGitReceipt, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("create local Git checkout receipt")
	}
	_, writeErr := file.WriteString(receipt)
	if closeErr := file.Close(); writeErr != nil || closeErr != nil {
		return errors.New("write local Git checkout receipt")
	}
	return nil
}

func localGitReceipt(ctx context.Context, runID, source, target, branch string, frozen domain.RunnerLocalGitSnapshot) (string, error) {
	identity, err := gitwork.InspectLocalGitCheckout(ctx, target, frozen.BaseCommit, branch)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(struct {
		RunID, Source, Target, Branch, Checkout string
		Repository                              domain.RunnerLocalGitSnapshot
	}{runID, filepath.Clean(source), target, branch, identity, frozen})
	if err != nil {
		return "", errors.New("encode local Git checkout receipt")
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}
