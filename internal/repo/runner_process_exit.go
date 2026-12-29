package repo

import (
	"context"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// RunnerProcessTreeExits projects only complete groups of persisted task facts
// for this terminal Run view. The caller authorizes access to the Run.
func (r *RunnersRepo) RunnerProcessTreeExits(ctx context.Context, run domain.Run) ([]domain.RunnerProcessTreeExitObservation, error) {
	frozen, ec := run.WorkflowSnapshot.SandboxSnapshot, run.ExecutionContext
	if run.ID == "" || !domain.TerminalRunStatus(run.Status) || run.HasActiveNode() || run.IsWorkspace() ||
		ec.ProjectID == "" || ec.ProjectID != run.WorkflowSnapshot.ProjectID ||
		ec.ExecutionMode != domain.ExecutionModeRunner || !ec.WorkflowRunnerPinned || ec.ExecutionRunnerID == "" ||
		ec.WorkspaceRunID != "" || ec.ParentRunID != "" || frozen == nil ||
		frozen.Profile.Driver != domain.SandboxDriverWindowsDirect || frozen.Profile.ProjectID != ec.ProjectID ||
		frozen.Profile.DirectRunnerID != ec.ExecutionRunnerID || run.WorkflowSnapshot.DirectRunnerID != ec.ExecutionRunnerID {
		return nil, nil
	}

	// Select only native identity and completion fields. Prompts, output,
	// workspace paths and the rest of the invocation must stay in storage.
	fields := []string{"runner_tasks.id", "runner_id", "provider", "attempt", "max_attempts", "runner_tasks.status", "lease_owner", "runner_tasks.lease_until"}
	for _, field := range []struct{ path, alias string }{
		{"runId", "run_id"}, {"nodeId", "node_id"},
		{"invocation.runId", "invocation_run_id"}, {"invocation.nodeId", "invocation_node_id"},
		{"invocation.invocationId", "invocation_id"}, {"invocation.credentialSource", "credential_source"},
		{"sandbox.profile.driver", "driver"}, {"sandbox.profile.projectId", "project_id"}, {"sandbox.profile.directRunnerId", "direct_runner_id"},
		{"action", "action"}, {"startedAt", "started_at"}, {"completedAt", "completed_at"},
		{"processTreeExitedAttempt", "observed_attempt"},
	} {
		fields = append(fields, r.sqlPayloadJSONText(field.path)+" AS "+field.alias)
	}
	var rows []struct {
		ID, RunnerID, Provider, Status, LeaseOwner       string
		LeaseUntil                                       *time.Time
		Attempt, MaxAttempts, ObservedAttempt            int
		CleanupShape                                     bool
		RunID, NodeID, InvocationRunID, InvocationNodeID string
		InvocationID, CredentialSource, Action           string
		Driver, ProjectID, DirectRunnerID                string
		StartedAt, CompletedAt                           string
	}
	// Match the loaded Run with its primary key and revision in this statement.
	// Do not prefilter by runner, provider, status, or observation. A related
	// row of any kind can make the group incomplete.
	runLink := r.sqlJSONText("$.runId")
	invocationLink := r.sqlJSONText("$.invocation.runId")
	// Match the canonical workspace without returning the stored path. HEX
	// keeps the match exact with both SQLite and MySQL, regardless of collation.
	fields = append(fields, "CASE WHEN HEX("+r.sqlPayloadJSONText("workspace")+") = HEX(?) AND "+
		r.sqlPayloadJSONText("invocation")+" IS NULL AND "+r.sqlPayloadJSONText("command")+" IS NULL THEN 1 ELSE 0 END AS cleanup_shape")
	if err := r.DB.WithContext(ctx).Model(&runnerTaskRow{}).Select(strings.Join(fields, ", "), "runs/"+run.ID).
		Joins("JOIN runs ON runs.id = ? AND runs.status = ? AND runs.revision = ? AND runs.execution_generation = ?",
			run.ID, run.Status, run.Revision, run.Generation).
		Where("runs.owner_instance_id = '' AND runs.lease_until IS NULL AND runs.workspace_editor_id = 0 AND runs.workspace_edit_until IS NULL").
		Where("("+runLink+" = ? OR "+invocationLink+" = ?)", "$.runId", run.ID, "$.invocation.runId", run.ID).
		Order("runner_tasks.id").Scan(&rows).Error; err != nil {
		return nil, err
	}

	var observations []domain.RunnerProcessTreeExitObservation
	invocations := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if row.RunID != run.ID || row.RunnerID != ec.ExecutionRunnerID || row.DirectRunnerID != row.RunnerID ||
			row.ProjectID != ec.ProjectID || row.Driver != domain.SandboxDriverWindowsDirect ||
			row.LeaseOwner != "" || row.LeaseUntil != nil || row.StartedAt == "" || row.CompletedAt == "" {
			return nil, nil
		}
		if row.Action == domain.RunnerTaskActionCleanupRun {
			// Native cleanup targets this exact Run root. A successful receipt
			// settles this row, but contributes no process tree observation.
			if row.ID != "rt-cleanup-"+run.ID || row.Provider != "terminal" || row.NodeID != "" ||
				!row.CleanupShape || row.Status != domain.RunnerTaskSuccess || row.Attempt != 1 || row.ObservedAttempt != 0 {
				return nil, nil
			}
			continue
		}
		node := run.Nodes[row.NodeID]
		if row.InvocationRunID != run.ID || row.InvocationNodeID != row.NodeID || node == nil || node.NodeID != row.NodeID ||
			row.Provider != "codex" || row.Action != "" || row.CredentialSource != domain.RuntimeAuthLocal {
			return nil, nil
		}
		attempt := windowsDirectInvocationAttempt(row.NodeID, row.InvocationID)
		if _, duplicate := invocations[row.InvocationID]; duplicate || attempt < 1 || attempt > node.Attempt {
			return nil, nil
		}
		invocations[row.InvocationID] = struct{}{}
		// Windows Desktop dispatch permits one claim per task. A row with a
		// later claim cannot establish the exit of an earlier claim of that row.
		if row.ID == "" || row.MaxAttempts != 1 || row.Attempt != 1 || row.ObservedAttempt != row.Attempt {
			return nil, nil
		}
		switch row.Status {
		case domain.RunnerTaskSuccess, domain.RunnerTaskFailed, domain.RunnerTaskCanceled:
		default:
			return nil, nil
		}
		observations = append(observations, domain.RunnerProcessTreeExitObservation{
			TaskID: row.ID, RunnerID: row.RunnerID, NodeID: row.NodeID, NodeAttempt: attempt,
			ProcessTreeExitedAttempt: row.ObservedAttempt,
		})
	}
	return observations, nil
}

// The engine writes nodeControlKey-attempt-invocationSeq at dispatch. Windows
// Direct excludes shared parent workspaces, so nodeControlKey is the node ID.
func windowsDirectInvocationAttempt(nodeID, invocationID string) int {
	suffix, ok := strings.CutPrefix(invocationID, nodeID+"-")
	if !ok || nodeID == "" {
		return 0
	}
	attemptText, seqText, ok := strings.Cut(suffix, "-")
	attempt, attemptErr := strconv.Atoi(attemptText)
	seq, seqErr := strconv.Atoi(seqText)
	if !ok || attemptErr != nil || seqErr != nil || attempt < 1 || seq < 1 ||
		strconv.Itoa(attempt) != attemptText || strconv.Itoa(seq) != seqText {
		return 0
	}
	return attempt
}
