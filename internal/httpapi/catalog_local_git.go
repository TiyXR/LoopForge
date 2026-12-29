package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

// This form of the repository PUT can select a source on the caller's
// machine without granting the caller access to other repository settings.
func (h *catalogHandlers) selectRepositoryRunnerLocalGit(c *gin.Context, raw json.RawMessage) {
	var req struct {
		ID        string `json:"id"`
		ProjectID string `json:"projectId"`
		Provider  string `json:"provider"`
		LocalGit  struct {
			RunnerID string `json:"runnerId"`
		} `json:"localGit"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if c.Request.Method != http.MethodPut || decoder.Decode(&req) != nil ||
		req.ID == "" || req.ProjectID == "" || req.LocalGit.RunnerID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid local Git repository source"})
		return
	}
	user, signedIn := h.requestUser(c.Request, true)
	if !signedIn || user == nil || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "login required"})
		return
	}
	stored, err := h.repo.SetRepositoryRunnerLocalGit(req.ProjectID, req.ID, req.LocalGit.RunnerID, user.ID)
	switch {
	case errors.Is(err, repo.ErrLocalGitRepositoryNotFound), errors.Is(err, repo.ErrRunnerNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case errors.Is(err, repo.ErrRunnerShareForbidden):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
	case errors.Is(err, repo.ErrLocalGitBindingConflict), errors.Is(err, repo.ErrLocalGitIntegration):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case err != nil:
		respond(c, err)
	default:
		c.JSON(http.StatusOK, domain.PublicRepository(stored))
	}
}
