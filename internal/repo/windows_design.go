package repo

import (
	"encoding/json"
	"errors"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

func windowsRoleTask(t domain.RunnerTask) bool {
	return t.Invocation != nil && (t.Invocation.WindowsRole != nil || t.Invocation.NodeAttempt != 0)
}

func windowsRolesRun(row runRow) bool {
	var ctx domain.TelemetryContext
	return json.Unmarshal(row.ExecutionContext, &ctx) == nil && ctx.WindowsCodex != nil &&
		ctx.WindowsCodex.RunnerVersion == domain.RunnerVersionWindowsRoles && !ctx.WindowsCodex.ValidMaterial()
}

// WindowsDesignFacts reads the same evidence used for dispatch, before the
// engine routes a just-completed design. The new artifact need not be archived
// yet. CheckDesignResult binds it to the completed task in this snapshot.
func (r *RunsRepo) WindowsDesignFacts(runID string) (domain.WindowsDesignFacts, error) {
	var facts domain.WindowsDesignFacts
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var row runRow
		if err := tx.Where("id = ?", runID).Take(&row).Error; err != nil {
			return err
		}
		var err error
		facts, err = loadWindowsDesignFacts(tx, row, nil)
		return err
	})
	return facts, err
}

// The caller timestamp may precede a database lock wait. Both the request
// time and the actual validation time must still be inside the lease.
func windowsLeaseCurrent(until *time.Time, now time.Time) bool {
	return until != nil && until.After(now) && until.After(time.Now())
}

func checkWindowsRoleDispatch(tx *gorm.DB, row runRow, task domain.RunnerTask, now time.Time) error {
	if row.OwnerInstanceID == "" || row.Generation <= 0 || !windowsLeaseCurrent(row.LeaseUntil, now) {
		return ErrRunLeaseLost
	}
	if task.StartedAt != nil || task.CompletedAt != nil || task.DesiredState != "" || task.Invocation == nil || task.Invocation.WindowsRole == nil {
		return ErrRunnerTaskNotClaimable
	}
	switch task.Status {
	case domain.RunnerTaskQueued:
		if task.Attempt != 0 || task.LeaseOwner != "" || task.LeaseUntil != nil {
			return ErrRunnerTaskNotClaimable
		}
	case domain.RunnerTaskLeased:
		if task.Attempt != 1 || task.LeaseOwner != task.RunnerID || !windowsLeaseCurrent(task.LeaseUntil, now) {
			return ErrRunnerTaskLeaseLost
		}
	default:
		return ErrRunnerTaskNotClaimable
	}
	facts, err := loadWindowsDesignFacts(tx, row, &task)
	if err != nil {
		return err
	}
	if !windowsLeaseCurrent(row.LeaseUntil, now) || task.Status == domain.RunnerTaskLeased && !windowsLeaseCurrent(task.LeaseUntil, now) {
		return ErrRunnerTaskLeaseLost
	}
	if task.Invocation.WindowsRole.Key == "development" {
		_, err := facts.CheckDevelopment(task)
		return err
	}
	return facts.CheckRole(task)
}

func loadWindowsDesignFacts(tx *gorm.DB, row runRow, pending *domain.RunnerTask) (domain.WindowsDesignFacts, error) {
	// Reuse the regular definition, node, event and artifact readers on this
	// transaction's connection. Never load the header again after locking it.
	s := newStore(tx)
	f := domain.WindowsDesignFacts{Run: runFromRow(row), Agents: make(map[string]domain.AgentDefinition)}
	ctx := f.Run.ExecutionContext
	if ctx.TaskID != "" {
		task, ok := s.Task(ctx.TaskID)
		if !ok || task.ID != ctx.TaskID || task.RunID != f.Run.ID || task.WorkflowID != f.Run.WorkflowID ||
			task.IssueID != ctx.IssueID || task.Status != "running" && task.Status != "dispatched" {
			return f, ErrRunDecisionStale
		}
	}
	var ok bool
	if f.Workflow, ok = s.Workflow(f.Run.WorkflowID); !ok {
		return f, ErrRunDecisionStale
	}
	var ids []string
	for _, node := range f.Workflow.Nodes {
		ids = append(ids, node.AgentID)
	}
	for _, agent := range payloadList[domain.AgentDefinition](tx, "agents", "id IN ?", ids) {
		f.Agents[agent.ID] = agent
	}
	flow, err := domain.CheckWindowsDesignWorkflow(f.Workflow, f.Agents)
	if err != nil {
		return f, err
	}
	if f.Repository, ok = s.Repository(flow.Brief.Repository); !ok {
		return f, ErrRunDecisionStale
	}
	profile, ok := s.WorkflowSandbox(f.Workflow.SandboxProfileID)
	if !ok || !profile.WindowsCodexProfile() || profile.Shared || profile.ProjectID != f.Workflow.ProjectID {
		return f, ErrRunDecisionStale
	}
	f.Rules = s.Rules()
	if err := s.loadRunNodes(&f.Run); err != nil {
		return f, err
	}
	if err := s.loadRunEvents(&f.Run); err != nil {
		return f, err
	}
	if err := s.loadArtifactContents(&f.Run); err != nil {
		return f, err
	}
	// Include terminal attempts and work on any machine. The management
	// view is limited to the latest 200 tasks across all runs.
	q := tx.Where(s.sqlPayloadJSONText("runId")+" = ?", f.Run.ID)
	if pending != nil {
		// The claim already holds this row. An enqueue uses INSERT, so a
		// collision on the same primary key cannot replace a previous task.
		q = q.Where("id <> ?", pending.ID)
	}
	var rows []runnerTaskRow
	if err := q.Find(&rows).Error; err != nil {
		return f, err
	}
	var previousAttempt int
	for _, row := range rows {
		prior := runnerTaskFromRow(row)
		if prior.RunID != f.Run.ID || prior.CompletedAt == nil || prior.LeaseOwner != "" || prior.LeaseUntil != nil ||
			prior.Status != domain.RunnerTaskSuccess && prior.Status != domain.RunnerTaskFailed && prior.Status != domain.RunnerTaskCanceled ||
			prior.ExitUnconfirmed() || prior.Error == domain.RunnerTaskLeaseExpired || prior.StartedAt != nil && prior.ExitCode == nil {
			return f, errors.New("Windows 任务仍在执行或退出结果不明，请先核对原任务")
		}
		if prior.Action != "" {
			continue
		}
		n := f.Run.Nodes[prior.NodeID]
		inv := prior.Invocation
		if n == nil || inv == nil || inv.WindowsRole == nil || inv.NodeAttempt < 1 || prior.RunnerID != ctx.ExecutionRunnerID {
			return f, ErrRunDecisionStale
		}
		if pending != nil && prior.NodeID == pending.NodeID && inv.NodeAttempt >= pending.Invocation.NodeAttempt {
			return f, errors.New("Windows 节点的本次尝试已派发，请先核对原任务")
		}
		if prior.NodeID == flow.Development && inv.NodeAttempt < n.Attempt && prior.Outputs != nil && prior.Outputs.WindowsCandidate != nil {
			c := prior.Outputs.WindowsCandidate
			if prior.Status != domain.RunnerTaskSuccess || c.TaskID != prior.ID || c.Branch != flow.Brief.TaskBranch || c.BaselineSHA != flow.Brief.BaselineSHA || c.ParentSHA != inv.WindowsCandidateSHA || c.SHA == "" || inv.NodeAttempt == previousAttempt {
				return f, ErrRunDecisionStale
			}
			if inv.NodeAttempt > previousAttempt {
				f.PreviousCandidateSHA = c.SHA
				f.PreviousCandidateInputs = inv.Inputs
				previousAttempt = inv.NodeAttempt
			}
		}
		if n.Attempt != inv.NodeAttempt {
			continue
		}
		var evidence *domain.WindowsRoleEvidence
		switch prior.NodeID {
		case flow.Requirements:
			evidence = &f.Requirements
		case flow.Design:
			evidence = &f.Design
		case flow.Development:
			evidence = &f.Development
		case flow.Review:
			evidence = &f.Review
		case flow.Test:
			evidence = &f.Test
		default:
			continue
		}
		if evidence.Task.ID != "" {
			return f, errors.New("Windows 同一次节点尝试有多个任务，无法确认产物来源")
		}
		evidence.Task = prior
		evidence.Events = s.RunnerTaskEvents(prior.ID)
	}
	return f, nil
}
