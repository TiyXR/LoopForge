package repo

import (
	"context"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// RunnerProcessTreeExits projects execution facts for the node attempts in this
// Run view. The caller authorizes access to the Run before asking for them.
func (r *RunnersRepo) RunnerProcessTreeExits(ctx context.Context, run domain.Run) ([]domain.RunnerProcessTreeExitObservation, error) {
	frozen, ec := run.WorkflowSnapshot.SandboxSnapshot, run.ExecutionContext
	if run.ID == "" || run.IsWorkspace() || ec.ProjectID == "" || ec.ProjectID != run.WorkflowSnapshot.ProjectID ||
		ec.ExecutionMode != domain.ExecutionModeRunner || !ec.WorkflowRunnerPinned || ec.ExecutionRunnerID == "" ||
		ec.WorkspaceRunID != "" || ec.ParentRunID != "" || frozen == nil ||
		frozen.Profile.Driver != domain.SandboxDriverWindowsDirect || frozen.Profile.ProjectID != ec.ProjectID ||
		frozen.Profile.DirectRunnerID != ec.ExecutionRunnerID || run.WorkflowSnapshot.DirectRunnerID != ec.ExecutionRunnerID {
		return nil, nil
	}

	// Select only native identity and completion fields. Prompts, output,
	// workspace paths and the rest of the invocation must stay in storage.
	fields := []string{"id", "runner_id", "attempt", "status", "lease_owner", "lease_until"}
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
		ID, RunnerID, Status, LeaseOwner                 string
		LeaseUntil                                       *time.Time
		Attempt, ObservedAttempt                         int
		RunID, NodeID, InvocationRunID, InvocationNodeID string
		InvocationID, CredentialSource, Action           string
		Driver, ProjectID, DirectRunnerID                string
		StartedAt, CompletedAt                           string
	}
	if err := r.DB.WithContext(ctx).Model(&runnerTaskRow{}).Select(fields).
		Where("runner_id = ? AND provider = ?", ec.ExecutionRunnerID, "codex").
		Where(r.sqlJSONText("$.runId")+" = ?", "$.runId", run.ID).
		Order("id").Scan(&rows).Error; err != nil {
		return nil, err
	}

	type candidate struct {
		observation  domain.RunnerProcessTreeExitObservation
		invocationID string
	}
	var candidates []candidate
	invocations := make(map[string]int)
	for _, row := range rows {
		node := run.Nodes[row.NodeID]
		if row.RunID != run.ID || row.InvocationRunID != run.ID || row.InvocationNodeID != row.NodeID ||
			node == nil || node.NodeID != row.NodeID || row.RunnerID != ec.ExecutionRunnerID || row.DirectRunnerID != row.RunnerID ||
			row.ProjectID != ec.ProjectID || row.Driver != domain.SandboxDriverWindowsDirect ||
			row.Action != "" || row.CredentialSource != domain.RuntimeAuthLocal {
			continue
		}
		attempt := windowsDirectInvocationAttempt(row.NodeID, row.InvocationID)
		if attempt < 1 || attempt != node.Attempt {
			continue
		}
		invocations[row.InvocationID]++
		if row.ID == "" || row.ObservedAttempt < 1 || row.ObservedAttempt != row.Attempt ||
			row.LeaseOwner != "" || row.LeaseUntil != nil || row.StartedAt == "" || row.CompletedAt == "" {
			continue
		}
		switch row.Status {
		case domain.RunnerTaskSuccess, domain.RunnerTaskFailed, domain.RunnerTaskCanceled:
			candidates = append(candidates, candidate{domain.RunnerProcessTreeExitObservation{
				TaskID: row.ID, RunnerID: row.RunnerID, NodeID: row.NodeID, NodeAttempt: attempt,
				ProcessTreeExitedAttempt: row.ObservedAttempt,
			}, row.InvocationID})
		}
	}
	var observations []domain.RunnerProcessTreeExitObservation
	for _, candidate := range candidates {
		if invocations[candidate.invocationID] == 1 {
			observations = append(observations, candidate.observation)
		}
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
