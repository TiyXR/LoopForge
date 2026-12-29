package engine

import (
	"fmt"

	"agentflow/internal/domain"
)

// validateLocalGitSource is shared by issue preflight and actual run start.
// Its result only attests to the current native selection and machine.
func (e *Engine) validateLocalGitSource(repositories []domain.RepositoryContext, ec domain.TelemetryContext, profile domain.SandboxProfile) (*domain.RunnerLocalGitSnapshot, error) {
	for _, repository := range repositories {
		if repository.Provider != domain.RepositoryProviderRunnerLocalGit && repository.LocalGit == nil {
			continue
		}
		source := repository.LocalGit
		if source == nil || len(repositories) != 1 || repository.Provider != domain.RepositoryProviderRunnerLocalGit ||
			repository.RepositoryID != source.RepositoryID || repository.CloneURL != "" || repository.LocalPath != "" ||
			repository.RequireExistingWorkBranch || repository.AlignOnly || repository.ReadOnly ||
			repository.IntegrateBranch != "" || ec.IssueID == "" || ec.IssueRunnerID != source.RunnerID ||
			!ec.WorkflowRunnerPinned || ec.ExecutionMode != domain.ExecutionModeRunner || ec.ExecutionPool != "" ||
			profile.Driver != domain.SandboxDriverWindowsDirect || profile.DirectRunnerID != source.RunnerID {
			return nil, fmt.Errorf("runner-local-git requires one frozen repository on its specified Windows direct runner")
		}
		if err := e.repo.ValidateRunnerLocalGit(*source, ec.ProjectID, ec.ExecutionRunnerID, ec.ResponsibleUserID); err != nil {
			return nil, err
		}
		return source, nil
	}
	return nil, nil
}
