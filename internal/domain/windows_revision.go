package domain

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// WindowsRunHistory is for local control decisions only. Never serialize
// historical tasks or events into a new role's prompt or approval.
type WindowsRunHistory struct {
	Run   Run
	Brief WindowsDesignBrief
	Tasks []RunnerTask
}

// WindowsRunBrief reads the frozen requirements node, independent of any
// subsequent catalog changes or the current role in the workflow.
func WindowsRunBrief(r Run) (WindowsDesignBrief, bool) {
	s, wf := r.ExecutionContext.WindowsCodex, r.WorkflowSnapshot
	if s == nil || s.RoleSetSHA256 == "" || s.WorkflowID != r.WorkflowID || s.WorkflowID != wf.ID ||
		s.WorkflowRevision != wf.Revision || s.ProjectID != wf.ProjectID || s.ProjectID != r.ExecutionContext.ProjectID {
		return WindowsDesignBrief{}, false
	}
	for _, n := range wf.Nodes {
		if n.ID != s.NodeID {
			continue
		}
		b, err := ParseWindowsDesignBrief(n.NodePrompt)
		if err != nil || b.Repository != s.RepositoryID || b.Service != s.Service ||
			b.TaskBranch != s.TaskBranch || b.BaselineSHA != s.BaselineSHA {
			break
		}
		if b.Focus == nil {
			return b, s.RequirementID == "" && s.RequirementRevision == 0 && s.PreviousRunID == ""
		}
		return b, b.RequirementID == s.RequirementID && b.Revision == s.RequirementRevision &&
			b.Focus.PreviousRunID == s.PreviousRunID
	}
	return WindowsDesignBrief{}, false
}

// Business revisions may stay the same for a new design or a cancelled
// attempt. The published workflow always advances, including its back-link.
func (h WindowsRunHistory) CheckSuccessor(b WindowsDesignBrief, s WindowsCodexSelection) error {
	old, base := h.Brief, h.Run.ExecutionContext.WindowsCodex
	invalid := errors.New("请关联同一目标的前次运行，核对修订、替代条款和已发布简报")
	if b.Focus == nil || old.Focus == nil || base == nil || h.Run.ID == "" || h.Run.ID != b.Focus.PreviousRunID ||
		base.WorkflowID != s.WorkflowID || base.WorkflowRevision >= s.WorkflowRevision || base.ProjectID != s.ProjectID ||
		base.OwnerUserID != s.OwnerUserID || base.RunnerID != s.RunnerID || base.Identity != s.Identity ||
		b.RequirementID != old.RequirementID || b.Service != old.Service || b.Repository != old.Repository || b.Revision < old.Revision {
		return invalid
	}
	if b.Revision == old.Revision {
		if h.Run.Status == "succeeded" || b.Goal != old.Goal || !sameWindowsSet(b.AcceptanceIDs, old.AcceptanceIDs) {
			return invalid
		}
		return nil
	}
	for _, id := range old.AcceptanceIDs {
		if slices.Contains(b.Focus.Supersedes, fmt.Sprintf("R%d/%s", old.Revision, id)) {
			return nil
		}
	}
	return invalid
}

// Retain the chain of evidence even when a run has settled. Removing an
// earlier link would also reset the failure count for the next run.
func CheckWindowsDeletion(r Run) error {
	if s := r.ExecutionContext.WindowsCodex; s != nil && s.RequirementID != "" {
		return errors.New("此运行用于核对修订、退出和纠正记录，不能删除。可单独清理工作区")
	}
	return nil
}

const WindowsNotDispatched = "windows.not_dispatched"

func (h WindowsRunHistory) refused(id string) bool {
	n := h.Run.Nodes[id]
	if n == nil || n.Attempt < 1 || (n.Status != "failed" && n.Status != "cancelled") {
		return false
	}
	return slices.ContainsFunc(h.Run.Events, func(event RunEvent) bool {
		return event.Type == WindowsNotDispatched && event.RunID == h.Run.ID && event.NodeID == id && event.Message == strconv.Itoa(n.Attempt)
	})
}

// CheckWindowsRestart keeps a failed attempt on the targeted retry path.
func CheckWindowsRestart(current WindowsDesignBrief, prior []WindowsRunHistory) error {
	if len(prior) > 0 {
		last := prior[len(prior)-1]
		if last.Run.Status == "failed" && last.Brief.Revision == current.Revision {
			// Repeating a failed goal belongs on its original retry path.
			// A reviewed rebaseline or changed design scope requires a
			// newly cited source and the full, fresh approval path.
			old := last.Brief
			changed := old.BaselineSHA != current.BaselineSHA || !sameWindowsSet(old.AllowedFiles, current.AllowedFiles) || !sameWindowsSet(old.Dependencies, current.Dependencies) || !sameWindowsSet(old.RemoveDependencies, current.RemoveDependencies) || old.Configuration != current.Configuration
			for id := range last.Run.Nodes {
				if last.refused(id) {
					changed = true
				}
			}
			if changed && old.Focus != nil && current.Focus != nil {
				for _, ref := range current.Focus.References {
					if !slices.Contains(old.Focus.References, ref) {
						return nil
					}
				}
			}
			return errors.New("同一修订应定向重做。重新选择基线或设计范围时须增加本次核验依据并重新预检")
		}
	}
	return nil
}

// Confirm every dispatched attempt against its own task events. A cancelled
// run can be terminal while a machine is still shutting the process down.
func (h WindowsRunHistory) ConfirmedExit(events map[string][]RunnerTaskEvent) bool {
	r := h.Run
	s := r.ExecutionContext.WindowsCodex
	if s == nil || !TerminalRunStatus(r.Status) || r.HasActiveNode() || r.OwnerInstanceID != "" ||
		!r.LeaseUntil.IsZero() || len(r.Nodes) != len(r.WorkflowSnapshot.Nodes) {
		return false
	}
	seen := make(map[string]map[int]bool)
	for _, task := range h.Tasks {
		inv, n := task.Invocation, r.Nodes[task.NodeID]
		if inv == nil || inv.WindowsRole == nil || inv.WindowsCodex == nil || inv.WindowsCodex.RoleSetSHA256 != s.RoleSetSHA256 ||
			task.RunID != r.ID || task.RunnerID != s.RunnerID || n == nil || n.NodeID != task.NodeID ||
			inv.NodeAttempt < 1 || inv.NodeAttempt > n.Attempt || seen[task.NodeID][inv.NodeAttempt] ||
			inv.WindowsRole.Check(task) != nil || !(WindowsRoleEvidence{Task: task, Events: events[task.ID]}).ConfirmedExit() {
			return false
		}
		if seen[task.NodeID] == nil {
			seen[task.NodeID] = map[int]bool{}
		}
		seen[task.NodeID][inv.NodeAttempt] = true
	}
	for _, n := range r.WorkflowSnapshot.Nodes {
		state := r.Nodes[n.ID]
		count := len(seen[n.ID])
		if h.refused(n.ID) {
			if seen[n.ID][state.Attempt] {
				return false
			}
			count++
		}
		if state == nil || state.Status == "waiting_approval" || state.Attempt != count {
			return false
		}
	}
	return true
}
