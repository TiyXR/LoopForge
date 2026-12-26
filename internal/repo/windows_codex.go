package repo

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// Lookup uses the queue transaction's connection. No change to the queue
// schema or to the meaning of untargeted work for other operating systems.
func windowsRunner(tx *gorm.DB, id string) (domain.Runner, error) {
	var row runnerRow
	if id == "" {
		return domain.Runner{}, nil
	}
	err := tx.Where("id = ? AND os = ?", id, "windows").Limit(1).Find(&row).Error
	return runnerFromRow(row), err
}

func (r *RunnersRepo) checkWindowsDispatch(tx *gorm.DB, runner domain.Runner, task domain.RunnerTask) error {
	if err := runner.CheckWindowsCodexDispatch(task); err != nil {
		return err
	}
	if task.Action == domain.RunnerTaskActionCleanupRun {
		return nil
	}
	s := task.Invocation.WindowsCodex
	allowed, err := r.canAssignProjectRun(tx, domain.TelemetryContext{
		ExecutionRunnerID: s.RunnerID, ProjectID: s.ProjectID, ResponsibleUserID: s.OwnerUserID,
	}, &runner)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrRunnerProjectDenied
	}
	return nil
}

func (r *RunnersRepo) checkWindowsLease(tx *gorm.DB, runner domain.Runner, task domain.RunnerTask, generation int, now time.Time) error {
	if err := r.checkWindowsDispatch(tx, runner, task); err != nil || !windowsRoleTask(task) {
		return err
	}
	// Claim and Start already hold the task lock. Use the transaction's
	// consistent snapshot: a run lock here would invert dispatch's order.
	run, ok := takeRun(tx, task.RunID)
	if !ok || generation != run.Generation {
		return ErrRunLeaseLost
	}
	return checkWindowsRoleDispatch(tx, run, task, now)
}

// The Windows host calls the existing control endpoint before a Git write.
// A live task lease alone is insufficient if the brief or design changed
// while the model was running. Check the same attempt and current catalog.
func (r *RunnersRepo) CheckWindowsCommit(id, runnerID string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.takeRunnerTaskForLease(tx, id, runnerID)
		if err != nil {
			return err
		}
		if row.Status != domain.RunnerTaskRunning || row.DesiredState != "" {
			return ErrRunnerTaskLeaseLost
		}
		task, generation := decodeRunnerTask(row)
		if task.Invocation == nil || task.Invocation.WindowsCodex == nil || task.Invocation.WindowsCodex.RequirementID == "" {
			return nil
		}
		runner, err := windowsRunner(tx, runnerID)
		if err != nil {
			return err
		}
		return r.checkWindowsLease(tx, runner, task, generation, time.Now().UTC())
	})
}

// Preflight and claim select the same eligible tasks. The claim locks the
// machine before counting its durable leases, including across daemons.
func (r *RunnersRepo) runnerTaskQueue(tx *gorm.DB, runnerID string, providers []string, lease bool) (*gorm.DB, domain.Runner, error) {
	lookup := tx
	if lease {
		lookup = r.locking(tx)
	}
	runner, err := windowsRunner(lookup, runnerID)
	if err != nil {
		return nil, runner, err
	}
	q := tx.Model(&runnerTaskRow{}).Where("status = ? AND provider IN ?", domain.RunnerTaskQueued, providers)
	if !runner.IsWindows() {
		return q.Where("(runner_id = '' OR runner_id = ?)", runnerID), runner, nil
	}
	if !runner.WindowsCodexReady() {
		return q.Where("1 = 0"), runner, nil
	}
	q = q.Where("runner_id = ? AND provider = ?", runnerID, "codex")
	run := r.sqlPayloadJSONText("runId")
	role := r.sqlPayloadJSONText("invocation.windowsRole.key")
	var active []struct{ RunID, RoleKey string }
	busy := tx.Model(&runnerTaskRow{}).Where("runner_id = ? AND lease_owner = ? AND status IN ?", runnerID, runnerID,
		[]string{domain.RunnerTaskLeased, domain.RunnerTaskRunning})
	if runner.RunLimit > 0 {
		busy = busy.Limit(runner.RunLimit)
	}
	if err := busy.Select(run + " AS run_id, " + role + " AS role_key").Find(&active).Error; err != nil {
		return nil, runner, err
	}
	if runner.RunLimit > 0 && len(active) >= runner.RunLimit {
		return q.Where("1 = 0"), runner, nil
	}
	// Each run owns a disposable directory, including its cleanup. Only the
	// five-role path also opens this machine's single owner-bound checkout.
	// Skip conflicts in SQL so an independent one-shot can pass a blocked role.
	var runs []string
	var reader, writer bool
	for _, task := range active {
		runs = append(runs, task.RunID)
		reader = reader || task.RoleKey != ""
		writer = writer || task.RoleKey == "development"
	}
	if len(runs) > 0 {
		q = q.Where(run+" NOT IN ?", runs)
	}
	if writer {
		q = q.Where(role + " IS NULL")
	} else if reader {
		q = q.Where("("+role+" IS NULL OR "+role+" <> ?)", "development")
	}
	return q, runner, nil
}

// A lease authorizes sandbox preparation. Recheck the account and time
// window before launching v3 single-node jobs as well as role workflows.
func recheckWindowsStart(task domain.RunnerTask) bool {
	return windowsRoleTask(task) || task.Invocation != nil && task.Invocation.WindowsCodex != nil &&
		task.Invocation.WindowsCodex.RunnerVersion == domain.RunnerVersionWindowsParallel
}

// A machine may stay connected after losing its sandbox, local login or
// model. Settle obsolete queued work and unstarted role leases in the same
// transaction. A fresh probe of the same account must not revive them.
func (r *RunnersRepo) recheckWindowsQueue(tx *gorm.DB, id string, now time.Time) error {
	runner, err := windowsRunner(tx, id)
	if err != nil || !runner.IsWindows() {
		return err
	}
	var rows []runnerTaskRow
	if err := r.locking(tx).Where("runner_id = ? AND status IN ?", id, []string{domain.RunnerTaskQueued, domain.RunnerTaskLeased}).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		task := runnerTaskFromRow(row)
		if task.Status == domain.RunnerTaskLeased && (!recheckWindowsStart(task) || task.StartedAt != nil) {
			continue
		}
		if err := r.checkWindowsDispatch(tx, runner, task); err != nil {
			if err := failQueuedTask(tx, task, err, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// A role may lose its authorization during sandbox preparation. Settle that
// lease as well, but never finalize a process that has already started.
func failQueuedTask(tx *gorm.DB, task domain.RunnerTask, reason error, now time.Time) error {
	status := task.Status
	if status != domain.RunnerTaskQueued && (status != domain.RunnerTaskLeased || task.StartedAt != nil) {
		return ErrRunnerTaskLeaseLost
	}
	task.LeaseOwner, task.LeaseUntil = "", nil
	task.Status, task.Error, task.CompletedAt, task.UpdatedAt = domain.RunnerTaskFailed, reason.Error(), &now, now
	scrubRunnerTaskCredentials(&task)
	return tx.Model(&runnerTaskRow{}).Where("id = ? AND status = ?", task.ID, status).Updates(runnerTaskRowValues(task)).Error
}

var ErrWindowsRunnerDowngrade = errors.New("此绑定已升级到 Windows Runner 0.13.13。请使用该版本，旧版执行机请使用新的绑定和独立的状态文件")

func (r *RunnersRepo) updateWindowsRunner(id string, ownerID int64, runtimes []domain.RunnerRuntime, values map[string]any, now time.Time) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.lockRunner(tx, id)
		if err != nil {
			return err
		}
		if version, ok := values["runner_version"].(string); ok {
			// A restart can upgrade through the first heartbeat without a new
			// registration. Only legacy builds forced 1. A v3 owner may choose
			// 1 explicitly, including before a restart or a fresh binding code.
			switch {
			case version != domain.RunnerVersionWindowsParallel:
				if row.RunnerVersion == domain.RunnerVersionWindowsParallel {
					return ErrWindowsRunnerDowngrade
				}
				values["max_concurrency"] = 1
			case (row.RunnerVersion == domain.RunnerVersionWindowsCodex || row.RunnerVersion == domain.RunnerVersionWindowsRoles) &&
				row.RunLimit != nil && *row.RunLimit == 1:
				values["run_limit"] = domain.DefaultRunnerRunLimit
			}
		}
		reconcileWindowsInventory(row, runtimes, values)
		updated := tx.Model(&runnerRow{}).Where("id = ? AND os = ? AND owner_user_id = ?", id, "windows", ownerID).Updates(values)
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected == 0 {
			return ErrRunnerNotFound
		}
		return r.recheckWindowsQueue(tx, id, now)
	})
}

func (r *RunnersRepo) RejectWindowsReport(runner domain.Runner, now time.Time) error {
	return r.updateWindowsRunner(runner.ID, runner.OwnerUserID, nil, map[string]any{
		"status": domain.RunnerStatusOffline, "runtimes": "[]", "updated_at": now,
	}, now)
}

// Include terminal attempts and work on any machine. The management view
// is limited to the latest 200 tasks and cannot establish the attempt chain.
func (r *RunnersRepo) windowsRunTasks(runID, exclude string) ([]domain.RunnerTask, error) {
	q := r.DB.Where(r.sqlPayloadJSONText("runId")+" = ?", runID)
	if exclude != "" {
		q = q.Where("id <> ?", exclude)
	}
	var rows []runnerTaskRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	tasks := make([]domain.RunnerTask, 0, len(rows))
	for _, row := range rows {
		tasks = append(tasks, runnerTaskFromRow(row))
	}
	slices.SortFunc(tasks, func(a, b domain.RunnerTask) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return tasks, nil
}
