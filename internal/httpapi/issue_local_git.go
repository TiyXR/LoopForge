package httpapi

import (
	"net/http"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

func (h issuesHandlers) bindIssueLocalGit(c *gin.Context, issue *domain.Issue, existing domain.Issue) error {
	snapshot := issue.LocalGit
	if existing.LocalGit != nil {
		if snapshot != nil && *snapshot != *existing.LocalGit {
			return HTTPError{http.StatusConflict, "local Git source is frozen on this issue"}
		}
		snapshot = existing.LocalGit
		issue.LocalGit = snapshot
	}
	if snapshot == nil {
		return nil
	}
	ids := issue.EffectiveRepositoryIDs()
	if len(ids) != 1 || ids[0] != snapshot.RepositoryID || issue.ProjectID != snapshot.ProjectID ||
		issue.ExecutionRunnerID != snapshot.RunnerID || issue.BaseBranch != "" ||
		len(issue.RepositoryBranches) != 0 || issue.AutoDispatch {
		return HTTPError{http.StatusConflict, "local Git requires the original project, repository and runner on a new work branch"}
	}
	if existing.LocalGit != nil {
		return nil
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok || user == nil || user.ID <= 0 {
		return HTTPError{http.StatusForbidden, "only the registered runner owner can select its local Git source"}
	}
	if err := h.repo.ValidateRunnerLocalGit(*snapshot, issue.ProjectID, issue.ExecutionRunnerID, user.ID); err != nil {
		return HTTPError{http.StatusConflict, err.Error()}
	}
	return nil
}
