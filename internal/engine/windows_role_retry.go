package engine

import (
	"slices"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// Only the workbench's authenticated owner can reopen a confirmed attempt.
// Non-Windows and single-node calls still use the ordinary activation guard.
func (e *Engine) checkWindowsRetry(r domain.Run, id, reason, human, child string, expected []NodeExpectation) (*domain.WindowsCorrection, error) {
	conflict := func() error {
		return apperr.New(apperr.Conflict, "请由机主核对失败节点、候选和原任务退出状态，刷新后再指定重做范围")
	}
	s := r.ExecutionContext.WindowsCodex
	if s == nil || s.RoleSetSHA256 == "" || id == "" || child != "" || human != "" ||
		len(expected) != 1 || expected[0].WindowsCodex == nil || *expected[0].WindowsCodex != *s || expected[0].NodeID != id || expected[0].ManualRunUserID != s.OwnerUserID || s.OwnerUserID <= 0 ||
		r.ExecutionContext.ResponsibleUserID != s.OwnerUserID || expected[0].Revision != r.Revision || r.Revision < 1 ||
		checkNodeExpectation(r, expected) != nil || r.Status != "failed" || r.HasActiveNode() ||
		r.CancelRequested || r.PauseRequested || !r.WorkspaceCleanedAt.IsZero() || strings.TrimSpace(reason) == "" ||
		len(reason) > 4000 || strings.ContainsRune(reason, 0) {
		return nil, conflict()
	}
	m, ok := e.repo.Runner(s.RunnerID)
	if !ok || m.CheckWindowsCodexSelection(s) != nil || !e.repo.CanUseRunner(m, s.ProjectID, s.OwnerUserID) {
		return nil, conflict()
	}
	f, err := e.repo.WindowsDesignFacts(r.ID)
	if err != nil || f.Run.Revision != r.Revision {
		return nil, conflict()
	}
	if err = f.CheckRetry(id); err != nil {
		return nil, apperr.New(apperr.Conflict, err.Error())
	}
	if b, ok := domain.WindowsRunBrief(r); !ok {
		return nil, conflict()
	} else if b.Focus == nil {
		return nil, nil
	}
	prior, err := e.repo.WindowsRetryHistory(r.ID, r.Revision)
	if err != nil {
		return nil, conflict()
	}
	correction, err := f.Correct(id, reason, prior)
	if err != nil {
		return nil, apperr.New(apperr.Conflict, err.Error())
	}
	if correction == nil {
		return nil, conflict()
	}
	return correction, nil
}

// The existing manual retry raises just the target's attempt limit by one.
// Starting the node consumes that permission by incrementing Attempt in the
// same write. A later interruption cannot reuse the control event.
func windowsResumable(run domain.Run) bool {
	s := run.ExecutionContext.WindowsCodex
	first := run.Nodes[s.NodeID]
	if first == nil {
		return false
	}
	if first.Status == "pending" && first.Attempt == 0 && first.StartedAt.IsZero() {
		return true
	}
	if s.RoleSetSHA256 == "" || run.Status != "running" || run.HasActiveNode() || !run.WorkspaceCleanedAt.IsZero() {
		return false
	}
	for _, node := range run.WorkflowSnapshot.Nodes {
		n := run.Nodes[node.ID]
		if n != nil && n.Status == "pending" && n.Attempt > 0 && n.StartedAt.IsZero() && n.Feedback != "" && node.MaxAttempts == n.Attempt+1 &&
			slices.ContainsFunc(run.Events, func(ev domain.RunEvent) bool {
				return ev.Type == "node.retry_requested" && ev.RunID == run.ID && ev.NodeID == node.ID
			}) &&
			replayUpstreamSucceeded(run, node.ID) {
			return true
		}
	}
	return false
}
