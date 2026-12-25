package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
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
	if f.CheckRetry("n2") == nil {
		t.Fatal("no process events")
	}
	f.Development.Task.StartedAt = nil
	f.Development.Task.Outputs = &domain.RunnerTaskOutputs{RecoveryState: domain.RunRecoveryNone}
	if f.CheckRetry("n2") != nil {
		t.Fatal("refused before StartTask")
	}
	f.Development.Task.Outputs.Files = map[string]string{"unexpected": "partial"}
	if f.CheckRetry("n2") == nil {
		t.Fatal("partial before StartTask")
	}
	f.Development.Task = task
	events := slices.Clone(f.Design.Events[:4])
	f.Development.Events = events[:2]
	f.Development.Task.ExitCode = new(int)
	if f.CheckRetry("n2") == nil {
		t.Fatal("missing entire Codex event batch")
	}
	f.Development.Task = task
	f.Development.Events = events
	if f.CheckRetry("n2") == nil {
		t.Fatal("task exit mismatch")
	}
	good := strings.Replace(events[3].Data, `"exitCode":0`, `"exitCode":19`, 1)
	events[3].Data = strings.Replace(good, `"pid":5`, `"pid":44`, 1)
	if f.CheckRetry("n2") == nil {
		t.Fatal("wrong PID")
	}
	events[3].Data = good
	f.Development.Events = events[:3]
	if f.CheckRetry("n2") == nil {
		t.Fatal("missing process finish")
	}
	f.Development.Events = events
	n.GateResult = &domain.GateResult{Decision: "rework"}
	if f.CheckRetry("n2") == nil || f.CheckRetry("n1") != nil {
		t.Fatal("redesign request ignored")
	}
	n.GateResult = nil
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

func TestWindowsRoleCleanupAndRetryRace(t *testing.T) {
	engine, store := newRecoveryEngine(t)
	runner := domain.Runner{ID: "windows-owner", Name: "owner", Status: domain.RunnerStatusOffline}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"roles", "oneshot"} {
		selection := &domain.WindowsCodexSelection{RunnerID: runner.ID}
		if id == "roles" {
			selection.RoleSetSHA256 = strings.Repeat("f", 64)
		}
		run := domain.Run{ID: id, Status: "failed", UpdatedAt: time.Now().UTC(),
			ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: runner.ID, WindowsCodex: selection},
			Nodes:            map[string]*domain.NodeRun{}}
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	engine.reconcileTerminalWorkspaceCleanup()
	for _, id := range []string{"roles", "oneshot"} {
		if _, found := store.RunnerTask("rt-cleanup-" + id); found != (id == "oneshot") {
			t.Fatalf("unexpected immediate cleanup %s", id)
		}
	}
	old, _ := store.RunState("roles")
	if !old.WorkspaceCleanedAt.IsZero() {
		t.Fatal("lost opportunity to reopen")
	}
	if err := store.PutRunAtRevision(old, old.Revision); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ClaimRunWorkspaceCleanup(old, time.Now().UTC()); err != nil || ok {
		t.Fatalf("claimed stale revision: %v", err)
	}
	run, _ := store.RunState("roles")
	engine.cleanupWorkspace(run, run.UpdatedAt.Add(ConversationWorkspaceIdleTimeout()))
	if _, found := store.RunnerTask("rt-cleanup-roles"); !found {
		t.Fatal("idle cleanup task missing")
	}
	run.Status = "running"
	if err := store.PutRunAtRevision(run, run.Revision); !errors.Is(err, repo.ErrRunDecisionStale) {
		t.Fatalf("stale manual retry: %v", err)
	}
}
