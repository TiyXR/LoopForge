package domain

import (
	"errors"
	"reflect"
)

// CheckRetry grants no new scope. Returning to design is allowed before
// there is a code candidate. A changed brief or post-commit redesign needs
// a new preflight with a deliberately selected baseline.
func (f WindowsDesignFacts) CheckRetry(id string) error {
	flow, err := f.currentFlow()
	if err != nil {
		return err
	}
	bad := errors.New("目标不是本次失败节点或其可重做的上游，不能沿用旧候选")
	r := f.Run
	target := r.Nodes[id]
	if r.Status != "failed" || target == nil || target.Attempt < 1 || target.Status != "failed" && target.Status != "succeeded" {
		return bad
	}
	failed := ""
	for _, n := range r.Nodes {
		if n.Status == "failed" {
			if failed != "" || n.Attempt < 1 {
				return bad
			}
			failed = n.NodeID
		}
	}
	if failed == "" {
		return bad
	}
	var evidence WindowsRoleEvidence
	switch failed {
	case flow.Requirements:
		evidence = f.Requirements
	case flow.Design:
		evidence = f.Design
	case flow.Development:
		evidence = f.Development
	case flow.Review:
		evidence = f.Review
	case flow.Test:
		evidence = f.Test
	default:
		return bad
	}
	t := evidence.Task
	if t.ID == "" || t.Status != RunnerTaskSuccess && t.Status != RunnerTaskFailed ||
		t.DesiredState != "" || f.checkInvocation(flow, t, "failed") != nil || !evidence.ConfirmedExit() {
		return bad
	}
	if id != failed && !(id == flow.Development && (failed == flow.Review || failed == flow.Test)) &&
		!(id == flow.Design && (failed == flow.Development || failed == flow.Review || failed == flow.Test)) {
		return bad
	}
	dev := f.Development.Task
	committed := dev.Outputs != nil && dev.Outputs.WindowsCandidate != nil
	// A request for upstream changes cannot turn into a second opinion
	// on the same design or the same candidate. Failures of the execution
	// itself can still be retried on that node.
	if gate := r.Nodes[failed].GateResult; gate != nil && gate.Decision == "rework" {
		switch failed {
		case flow.Development:
			if id != flow.Design {
				return bad
			}
		case flow.Review, flow.Test:
			if committed && id != flow.Development || !committed && id != flow.Design {
				return bad
			}
		}
	}
	if id == flow.Design && (committed || f.PreviousCandidateSHA != "") {
		return bad
	}
	if id == flow.Development && committed {
		if failed == flow.Development {
			return bad
		}
		if _, err = f.roleInput(flow, flow.Review); err != nil {
			return err
		}
	}
	_, err = f.roleInput(flow, id)
	return err
}

// A developer may have stopped before a commit and requested a new design.
// A later reuse decision skips the node without erasing its previous attempt.
func (f WindowsDesignFacts) retiredDevelopment(b WindowsDesignBrief, design Artifact) bool {
	t := f.Development.Task
	if t.Invocation == nil || t.Outputs != nil && t.Outputs.WindowsCandidate != nil || t.CompletedAt == nil {
		return false
	}
	for _, in := range t.Invocation.Inputs {
		for _, a := range f.Run.Artifacts {
			if a.Name == "design" && a.NodeID == design.NodeID && a.ID == in.ArtifactID && a.Attempt < design.Attempt {
				view, err := b.WindowsInput("development", a)
				return err == nil && view.SHA256 == in.SHA256
			}
		}
	}
	return false
}

// A refusal before the runner started carries no process events. Once
// started, a terminal status and exit code alone do not prove termination.
func (e WindowsRoleEvidence) ConfirmedExit() bool {
	t := e.Task
	if t.ID == "" || t.Invocation == nil || t.Invocation.WindowsRole == nil || t.CompletedAt == nil ||
		t.LeaseOwner != "" || t.LeaseUntil != nil || t.ExitUnconfirmed() || t.Error == RunnerTaskLeaseExpired ||
		t.DesiredState != "" && t.DesiredState != RunnerTaskDesiredCancel ||
		t.Status != RunnerTaskSuccess && t.Status != RunnerTaskFailed && t.Status != RunnerTaskCanceled {
		return false
	}
	if t.StartedAt == nil {
		// A Runner rejection before StartTask carries only the default
		// recovery marker. Never reopen a partial output or a lost lease.
		empty := t.Outputs == nil || reflect.DeepEqual(t.Outputs, &RunnerTaskOutputs{RecoveryState: RunRecoveryNone})
		return (t.Status == RunnerTaskFailed || t.Status == RunnerTaskCanceled) &&
			t.Result == "" && len(t.Artifacts) == 0 && empty && len(e.Events) == 0
	}
	if t.CompletedAt.Before(*t.StartedAt) {
		return false
	}
	_, err := e.checkTrace(nil)
	return err == nil
}
