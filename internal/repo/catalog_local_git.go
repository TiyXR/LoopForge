package repo

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

var (
	ErrLocalGitBindingConflict    = errors.New("local Git source does not match the registered repository")
	ErrLocalGitRepositoryNotFound = errors.New("repository not found in project")
)

// SetRepositoryRunnerLocalGit changes only the source of an existing repository.
func (r *CatalogRepo) SetRepositoryRunnerLocalGit(projectID, repositoryID, runnerID string, ownerID int64) (domain.Repository, error) {
	var repository domain.Repository
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		machine, err := r.runners.lockRunner(tx, runnerID)
		if err != nil {
			return err
		}
		project, err := r.projects.projectWithMembersInTx(tx, projectID)
		if err != nil {
			return err
		}
		runner := runnerFromRow(machine)
		if runner.OwnerUserID != ownerID || runner.OS != "windows" ||
			!writableRunnerProject(project, projectID, ownerID) || !runner.SharedWithProject(projectID) {
			return ErrRunnerShareForbidden
		}
		var row repositoryRow
		if err := r.locking(tx).Where("id = ? AND project_id = ?", repositoryID, projectID).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrLocalGitRepositoryNotFound
			}
			return err
		}
		if err := json.Unmarshal(row.Payload, &repository); err != nil {
			return err
		}
		if repository.LocalGit != nil && repository.LocalGit.OwnerUserID != ownerID {
			return ErrRunnerShareForbidden
		}
		if !domain.ValidLocalGitBaseRef("refs/heads/" + repository.DefaultBranch) {
			return ErrLocalGitBindingConflict
		}
		source := domain.RunnerLocalGitSource{RunnerID: runnerID, OwnerUserID: ownerID}
		if repository.Provider == domain.RepositoryProviderRunnerLocalGit && repository.LocalGit != nil && *repository.LocalGit == source {
			return nil
		}
		repository.Provider = domain.RepositoryProviderRunnerLocalGit
		repository.LocalGit = &source
		repository.CloneURL, repository.WebURL, repository.LocalPath = "", "", ""
		repository.GongfengProjectID, repository.GitToken, repository.IntegrateBranch = "", "", ""
		repository.UpdatedAt = time.Now().UTC()
		return tx.Model(&row).Updates(map[string]any{
			"payload": mustJSON(repository), "updated_at": repository.UpdatedAt,
		}).Error
	})
	return repository, err
}

// ValidateRunnerLocalGit checks the source selection. Git on the target
// machine verifies the actual commit.
func (r *CatalogRepo) ValidateRunnerLocalGit(snapshot domain.RunnerLocalGitSnapshot, projectID, runnerID string, actorID int64) error {
	if snapshot.ProjectID != projectID || snapshot.RunnerID != runnerID || snapshot.OwnerUserID != actorID ||
		!domain.ValidLocalGitBaseRef(snapshot.BaseRef) || !domain.ValidLocalGitCommit(snapshot.BaseCommit) {
		return ErrLocalGitBindingConflict
	}
	repository, found := r.Repository(snapshot.RepositoryID)
	if !found || repository.ProjectID != projectID || repository.Provider != domain.RepositoryProviderRunnerLocalGit ||
		repository.LocalGit == nil || *repository.LocalGit != snapshot.RunnerLocalGitSource ||
		snapshot.BaseRef != "refs/heads/"+repository.DefaultBranch {
		return ErrLocalGitBindingConflict
	}
	runner, found := r.runners.Runner(runnerID)
	if !found || runner.OwnerUserID != actorID || !r.runners.CanUseRunner(runner, projectID, actorID) ||
		runner.RuntimeAuthModeForUser("codex", actorID) != domain.RuntimeAuthLocal {
		return ErrRunnerProjectDenied
	}
	if !runner.SupportsWindowsLocalGit() {
		return fmt.Errorf("runner %q does not advertise online %s", runnerID, domain.RunnerCapabilityWindowsLocalGitV1)
	}
	return nil
}
