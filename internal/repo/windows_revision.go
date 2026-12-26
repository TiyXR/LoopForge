package repo

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"gorm.io/gorm"
)

var errWindowsHistory = errors.New("请核对同一目标的前次运行、修订与尝试记录，再重新预检")
var errWindowsExit = errors.New("请取消旧运行，确认所有尝试已退出且租约已释放，再重新发布和预检")

// WindowsHistory resolves the frozen brief, node attempts, decisions and
// original role tasks. This is a local evidence view, not an API payload.
func (r *RunsRepo) WindowsHistory(runID string) (domain.WindowsRunHistory, error) {
	var result domain.WindowsRunHistory
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = loadWindowsHistory(tx, runID, false)
		return err
	})
	return result, err
}

func loadWindowsHistory(tx *gorm.DB, id string, requireExit bool) (domain.WindowsRunHistory, error) {
	var h domain.WindowsRunHistory
	store := newStore(tx)
	run, err := store.RunWithNodes(id)
	if err != nil {
		return h, err
	}
	b, ok := domain.WindowsRunBrief(run)
	if !ok || b.Focus == nil || run.ID != id {
		return h, errWindowsHistory
	}
	if requireExit && !domain.TerminalRunStatus(run.Status) {
		return h, errWindowsExit
	}
	if err := store.loadRunEvents(&run); err != nil {
		return h, err
	}
	h.Run, h.Brief = run, b
	tasks, err := store.windowsRunTasks(run.ID, "")
	if err != nil {
		return h, err
	}
	events := make(map[string][]domain.RunnerTaskEvent)
	for _, task := range tasks {
		if task.Action == domain.RunnerTaskActionCleanupRun {
			// Cleanup has no role process and never targets the owner's checkout.
			continue
		}
		if task.Action != "" || task.Invocation == nil || task.Invocation.WindowsRole == nil {
			return h, errWindowsHistory
		}
		h.Tasks = append(h.Tasks, task)
		if requireExit {
			events[task.ID], err = store.runnerTaskEventsAfter(task.ID, 0)
			if err != nil {
				return h, err
			}
		}
	}
	if requireExit && !h.ConfirmedExit(events) {
		return h, errWindowsExit
	}
	return h, nil
}

// WindowsRetryHistory checks every attempt, including those superseded
// within this run. The UI is only a preview. Recheck before acquiring a
// new execution lease, then keep the original decision revision for CAS.
func (r *RunsRepo) WindowsRetryHistory(id string, revision int) ([]domain.WindowsRunHistory, error) {
	var history []domain.WindowsRunHistory
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		h, err := loadWindowsHistory(tx, id, true)
		if err != nil {
			return err
		}
		if h.Run.Revision != revision || h.Run.Status != "failed" {
			return ErrRunDecisionStale
		}
		history, err = windowsPredecessors(tx, h.Brief, *h.Run.ExecutionContext.WindowsCodex)
		return err
	})
	return history, err
}

// WindowsPredecessors returns only earlier runs, oldest first. Each link
// must strictly decrease the workflow revision when following it backwards.
func (r *RunsRepo) WindowsPredecessors(runID string) ([]domain.WindowsRunHistory, error) {
	var history []domain.WindowsRunHistory
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		row, ok := takeRun(tx, runID)
		if !ok {
			return errWindowsHistory
		}
		run := runFromRow(row)
		b, ok := domain.WindowsRunBrief(run)
		if !ok || b.Focus == nil {
			return errWindowsHistory
		}
		var err error
		history, err = windowsPredecessors(tx, b, *run.ExecutionContext.WindowsCodex)
		return err
	})
	return history, err
}

func windowsPredecessors(tx *gorm.DB, b domain.WindowsDesignBrief, s domain.WindowsCodexSelection) ([]domain.WindowsRunHistory, error) {
	var history []domain.WindowsRunHistory
	for s.PreviousRunID != "" {
		h, err := loadWindowsHistory(tx, s.PreviousRunID, true)
		if err != nil {
			return nil, err
		}
		if err := h.CheckSuccessor(b, s); err != nil {
			return nil, err
		}
		history = append(history, h)
		b, s = h.Brief, *h.Run.ExecutionContext.WindowsCodex
	}
	slices.Reverse(history)
	return history, nil
}

func (r *RunsRepo) CheckWindowsPredecessor(wf domain.WorkflowDefinition, s domain.WindowsCodexSelection) error {
	if s.RequirementID == "" {
		return nil
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		return checkWindowsPredecessor(tx, wf, s)
	})
}

func checkWindowsPredecessor(tx *gorm.DB, wf domain.WorkflowDefinition, s domain.WindowsCodexSelection) error {
	b, ok := domain.WindowsRunBrief(domain.Run{WorkflowID: wf.ID, WorkflowSnapshot: wf,
		ExecutionContext: domain.TelemetryContext{ProjectID: wf.ProjectID, WindowsCodex: &s}})
	if !ok || b.Focus == nil {
		return errWindowsHistory
	}
	history, err := windowsPredecessors(tx, b, s)
	if err != nil {
		return err
	}
	// Counting the exact target rejects a second first run, a skipped
	// predecessor and competing children without relying on wall clocks.
	var count int64
	d := deps{DB: tx}
	if err := tx.Model(&runRow{}).Where("workflow_id = ? AND "+d.sqlExecutionContextJSONText("windowsCodex.requirementId")+" = ?", wf.ID, b.RequirementID).Count(&count).Error; err != nil {
		return err
	}
	if count != int64(len(history)) {
		return errWindowsHistory
	}
	return domain.CheckWindowsRestart(b, history)
}

// Serialise publication, launch and owner reactivation on the same workflow
// row. The publishing transaction takes this lock before its first read.
func checkWindowsPublication(tx *gorm.DB, workflowID string) error {
	d := deps{DB: tx}
	var previous runRow
	err := tx.Select("id").Where("workflow_id = ? AND "+d.sqlExecutionContextJSONText("windowsCodex.requirementId")+" IS NOT NULL", workflowID).
		Order("CAST(" + d.sqlExecutionContextJSONText("windowsCodex.workflowRevision") + " AS DECIMAL) DESC").Limit(1).Find(&previous).Error
	if err != nil || previous.ID == "" {
		return err
	}
	_, err = loadWindowsHistory(tx, previous.ID, true)
	if err != nil {
		return apperr.New(apperr.Conflict, err.Error())
	}
	return nil
}

func (r *RunsRepo) checkWindowsRunWrite(tx *gorm.DB, run *domain.Run, current runRow) error {
	s := run.ExecutionContext.WindowsCodex
	if s == nil || s.RequirementID == "" {
		return nil
	}
	if current.ID != "" {
		if run.Revision != current.Revision+1 {
			return ErrRunDecisionStale
		}
		if current.Status == "running" && (run.Status == "failed" || run.Status == "cancelled") {
			return recordWindowsRefusals(tx, run)
		}
		if current.Status != "failed" || (run.Status != "running" && run.Status != "queued") {
			return nil
		}
	}
	if current, err := r.windowsRevisionCurrent(tx, run.WorkflowID, s.WorkflowRevision); err != nil {
		return err
	} else if !current {
		return apperr.New(apperr.Conflict, staleWindowsRevision)
	}
	if current.ID == "" {
		if err := checkWindowsPredecessor(tx, run.WorkflowSnapshot, *s); err != nil {
			return apperr.New(apperr.Conflict, err.Error())
		}
	}
	return nil
}

const staleWindowsRevision = "简报已变更，请重新发布和预检"

// Recheck at promotion as well as at submission. A draft can replace the
// published workflow while a launch or a manual retry waits for capacity.
func (r *RunsRepo) windowsRevisionCurrent(tx *gorm.DB, workflowID string, revision int) (bool, error) {
	var wf workflowRow
	err := r.locking(tx).Select("id", "revision", "status").Where("id = ?", workflowID).Take(&wf).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return wf.Revision == revision && wf.Status == "published", err
}

// QueueRunnerTaskAtLease takes the same run lock and only accepts running
// runs. Record the last attempt that stopped before enqueue, while the
// terminal transition still holds that lock. Missing older tasks stay fatal.
func recordWindowsRefusals(tx *gorm.DB, run *domain.Run) error {
	tasks, err := newStore(tx).windowsRunTasks(run.ID, "")
	if err != nil {
		return err
	}
	for id, n := range run.Nodes {
		if n == nil || n.Attempt < 1 || n.StartedAt.IsZero() || n.Status != "failed" && n.Status != "cancelled" {
			continue
		}
		starts := 0
		for _, ev := range run.Events {
			if ev.RunID == run.ID && ev.NodeID == id && ev.Type == "node.started" {
				starts++
			}
		}
		if starts != n.Attempt || slices.ContainsFunc(tasks, func(t domain.RunnerTask) bool {
			return t.NodeID == id && (t.Invocation == nil || t.Invocation.NodeAttempt >= n.Attempt)
		}) {
			continue
		}
		now := time.Now().UTC()
		run.Events = append(run.Events, domain.RunEvent{ID: fmt.Sprintf("evt-%d-%d", now.UnixNano(), len(run.Events)), RunID: run.ID, NodeID: id, Type: domain.WindowsNotDispatched, Message: strconv.Itoa(n.Attempt), Timestamp: now})
	}
	return nil
}
