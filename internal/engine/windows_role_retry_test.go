package engine

import (
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWindowsRoleConsumeOwnerRetry(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	f.route(t)
	run := f.Run
	id := "n2"
	n := run.Nodes[id]
	run.Status = "running"
	n.Status = "pending"
	n.Attempt = 1
	n.Feedback = "one failing case"
	run.WorkflowSnapshot.Nodes[2].MaxAttempts = 2
	if windowsResumable(run) {
		t.Fatal("no owner event")
	}
	run.Events = append(run.Events, domain.RunEvent{Type: "node.retry_requested", NodeID: id, RunID: run.ID})
	if !windowsResumable(run) {
		t.Fatal("owner action not recognized")
	}
	n.Status = "running"
	n.Attempt++
	if windowsResumable(run) {
		t.Fatal("running task resumed")
	}
	n.Status = "pending"
	if windowsResumable(run) {
		t.Fatal("consumed authorization reused after interruption")
	}
}

func TestWindowsRoleRetryParent(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	f.route(t)
	f.Run.Nodes["n2"].Attempt = 2
	f.PreviousCandidateSHA = strings.Repeat("1", 40)
	f.PreviousCandidateInputs = f.dev.Invocation.Inputs
	handoff, err := f.RoleInput("n2")
	if err != nil || handoff.CandidateSHA != f.PreviousCandidateSHA {
		t.Fatalf("same design: %v", err)
	}
	f.PreviousCandidateInputs[1].ArtifactID = "replaced"
	if _, err := f.RoleInput("n2"); err == nil {
		t.Fatal("inherited candidate across design attempts")
	}
}

func TestWindowsRoleOnlyRetrySettledAttempt(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	f.route(t)
	f.Run.Status = "failed"
	n := f.Run.Nodes["n2"]
	n.Status, n.Attempt, n.Error = "failed", 2, "change requires a new design"
	now := time.Now().UTC()
	task := f.dev
	code := 19
	task.Status, task.CompletedAt, task.StartedAt, task.ExitCode = domain.RunnerTaskFailed, &now, &now, &code
	f.Development.Task = task
	for _, id := range []string{"n2", "n1"} {
		if err := f.CheckRetry(id); err != nil {
			t.Fatalf("settled %s: %v", id, err)
		}
	}
	for _, id := range []string{"n0", "n3", "n4", "missing"} {
		if err := f.CheckRetry(id); err == nil {
			t.Fatalf("unrelated %s", id)
		}
	}
	for name, mutate := range map[string]func(*domain.RunnerTask){
		"still running": func(j *domain.RunnerTask) { j.Status = domain.RunnerTaskRunning },
		"no exit":       func(j *domain.RunnerTask) { j.ExitCode = nil },
		"no completion": func(j *domain.RunnerTask) { j.CompletedAt = nil },
		"cancelling":    func(j *domain.RunnerTask) { j.DesiredState = "cancel" },
		"candidate already created": func(j *domain.RunnerTask) {
			j.Outputs = &domain.RunnerTaskOutputs{WindowsCandidate: &domain.WindowsCandidate{SHA: strings.Repeat("a", 40)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.Development.Task = task
			mutate(&f.Development.Task)
			if err := f.CheckRetry("n1"); err == nil {
				t.Fatal("reopened a stale or uncertain design")
			}
		})
	}
}
