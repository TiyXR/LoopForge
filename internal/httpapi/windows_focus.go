package httpapi

import (
	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

type windowsFocusView struct {
	Revision        int                         `json:"revision"`
	CurrentRevision int                         `json:"currentRevision"`
	Current         bool                        `json:"current"`
	ExitConfirmed   bool                        `json:"exitConfirmed"`
	RetryTargets    []string                    `json:"retryTargets"`
	Corrections     []domain.WindowsCorrection  `json:"corrections"`
	Attempts        []domain.WindowsAttemptView `json:"attempts"`
}

// Enrich a detail read, not the summary or SSE hot path. A stale join must
// never grant an action. The retry transaction independently repeats checks.
func (h *runsHandlers) focusView(c *gin.Context, r domain.Run) *windowsFocusView {
	b, ok := domain.WindowsRunBrief(r)
	if !ok || b.Focus == nil || r.ExecutionContext.WindowsCodex == nil {
		return nil
	}
	v := &windowsFocusView{Revision: r.Revision, RetryTargets: []string{}, Corrections: []domain.WindowsCorrection{}, Attempts: []domain.WindowsAttemptView{}}
	live, ok := h.repo.Workflow(r.WorkflowID)
	if ok {
		s := r.ExecutionContext.WindowsCodex
		for _, node := range live.Nodes {
			if node.ID == s.NodeID {
				cur, err := domain.ParseWindowsDesignBrief(node.NodePrompt)
				if err == nil && cur.Focus != nil && cur.RequirementID == b.RequirementID && live.PublishedRevision == live.Revision && live.Status == "published" {
					v.CurrentRevision = cur.Revision
					v.Current = live.Revision == r.WorkflowSnapshot.Revision && cur.Revision == b.Revision
				}
			}
		}
	}
	current, err := h.repo.WindowsHistory(r.ID)
	if err != nil || current.Run.Revision != r.Revision {
		return v
	}
	events := make(map[string][]domain.RunnerTaskEvent)
	for _, task := range current.Tasks {
		events[task.ID] = h.repo.RunnerTaskEvents(task.ID)
		ev := domain.WindowsRoleEvidence{Task: task, Events: events[task.ID]}
		view := ev.AttemptView(b)

		v.Attempts = append(v.Attempts, view)
	}
	v.ExitConfirmed = current.ConfirmedExit(events)
	prior, err := h.repo.WindowsPredecessors(r.ID)
	if err != nil {
		v.Current = false
		return v
	}
	corrections, err := domain.WindowsCorrectionHistory(prior, current.Run)
	if err != nil {
		v.Current = false
		return v
	}
	v.Corrections = append(v.Corrections, corrections...)
	if !v.Current || !v.ExitConfirmed || r.Status != "failed" || !r.WorkspaceCleanedAt.IsZero() {
		return v
	}
	actor, ok := h.requestUser(c.Request, true)
	if !ok || actor.ID <= 0 || actor.ID != r.ExecutionContext.ResponsibleUserID {
		return v
	}
	f, err := h.repo.WindowsDesignFacts(r.ID)
	if err != nil || f.Run.Revision != r.Revision {
		return v
	}
	for _, node := range r.WorkflowSnapshot.Nodes {
		if f.CheckRetry(node.ID) == nil {
			v.RetryTargets = append(v.RetryTargets, node.ID)
		}
	}
	return v
}
