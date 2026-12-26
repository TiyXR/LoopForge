package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestFailedRunWakesQueueBeforeWorkspaceCleanup(t *testing.T) {
	e, s := newRecoveryEngine(t)
	if err := s.SetPlatformRunnerRunLimit(1, 1); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "next"} {
		if err := s.PutRun(domain.Run{ID: id, Status: "running"}); err != nil {
			t.Fatal(err)
		}
	}
	writeSOPIdleFile(t, e.RunWorkspace("first"))
	e.finish("first", "failed", "test failure")
	select {
	case <-e.claimKick:
	case <-time.After(time.Second):
		t.Fatal("failure did not wake admission")
	}
	e.promoteQueuedRuns()
	first, _ := s.RunState("first")
	next, _ := s.RunState("next")
	if first.Status != "failed" || first.AdmissionState != "retained" || !first.WorkspaceCleanedAt.IsZero() || next.Status != "running" {
		t.Fatalf("failure did not make capacity available before cleanup: %+v / %+v", first, next)
	}
}

func queuedRetainedParent(t *testing.T, archived bool) (*Engine, *repo.Store, string, string, func()) {
	t.Helper()
	e, s := newRecoveryEngine(t)
	ec := domain.TelemetryContext{ProjectID: "p", ExecutionMode: domain.ExecutionModeCloud}
	parent := stoppedSOPForReclaim(t, s, ec, "waiting", true)
	child := domain.Run{ID: "child", WorkflowID: "child", Status: "waiting", PauseRequested: true, ExecutionContext: ec,
		WorkflowSnapshot: parent.WorkflowSnapshot, Nodes: parent.Nodes}
	child.ExecutionContext.ParentRunID, child.ExecutionContext.WorkspaceRunID = parent.ID, parent.ID
	if err := s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	parent.Nodes["work"].ChildRunID = child.ID
	parent.WorkflowSnapshot.Nodes[0] = domain.WorkflowNode{ID: "work", Type: "sop", SOPWorkflowID: child.WorkflowID}
	if err := s.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	if archived {
		if err := s.DB.Table("runs").Where("id = ?", parent.ID).Updates(map[string]any{"workspace_cleaned_at": time.Now().UTC(), "admission_state": "released"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	free := putSOPSlotHolders(t, s, ec, repo.ProjectRunLimit)
	before, _ := s.RunState(child.ID)
	if err := e.ResumePaused(child.ID, ""); !errors.Is(err, repo.ErrChildAdmissionFull) {
		t.Fatalf("child consumed a busy slot: %v", err)
	}
	if err := e.ResumePaused(parent.ID, ""); err != nil {
		t.Fatal(err)
	}
	want := "retained"
	if archived {
		want = "queued"
	}
	if got, _ := s.RunState(parent.ID); got.Status != "queued" || got.AdmissionState != want || got.OwnerInstanceID != "" ||
		!isResumePausedChildActivity(got.Nodes["work"].Activity) {
		t.Fatalf("parent activation was not durably queued: %+v", got)
	}
	if got, _ := s.RunState(child.ID); got.Revision != before.Revision || got.Generation != before.Generation ||
		got.OwnerInstanceID != before.OwnerInstanceID || !got.PauseRequested || got.Status != "waiting" || len(got.Events) != len(before.Events) {
		t.Fatalf("blocked activation changed the child: %+v", got)
	}
	return e, s, parent.ID, child.ID, free
}

func TestCancelQueuedRetainedParentSettlesChild(t *testing.T) {
	e, s, parent, child, free := queuedRetainedParent(t, false)
	if err := e.Cancel(parent); err != nil {
		t.Fatal(err)
	}
	free()
	for _, id := range []string{parent, child} {
		if got, ok := s.RunState(id); !ok || got.Status != "cancelled" {
			t.Fatalf("%s remains %s after cancellation", id, got.Status)
		}
	}
	previous, _ := s.RunState(child)
	previous.Status = "running"
	if err := s.PutRun(previous); err == nil {
		t.Fatal("activated child under cancelled parent")
	}
}

func TestRetainedParentQueuesBeforeChildAndChildCannotTakeBusySlot(t *testing.T) {
	e, s, parent, _, free := queuedRetainedParent(t, false)
	free()
	e.promoteQueuedRuns()
	if got, _ := s.RunState(parent); got.Status != "running" || got.AdmissionState != "held" {
		t.Fatalf("parent did not reacquire the slot: %+v", got)
	}
}

func TestQueuedSOPDoesNotStartAndCancelDoesNotOccupy(t *testing.T) {
	t.Parallel()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wf := domain.WorkflowDefinition{ID: "queue-command", Name: "Queue", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "work", Type: "command", Command: "true", MaxAttempts: 1}}}
	if err := s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	for i := range repo.ProjectRunLimit {
		if err := s.PutRun(domain.Run{ID: fmt.Sprintf("held-%d", i), Status: "running", ExecutionContext: domain.TelemetryContext{ProjectID: "p"}}); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("queue-worker", "queue-host", time.Minute, true)
	r, err := e.StartWithRepositoriesContext(wf.ID, "", nil, domain.TelemetryContext{ProjectID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "queued" || r.OwnerInstanceID != "" || e.ActiveRunCount() != 0 {
		t.Fatalf("run=%+v active=%d", r, e.ActiveRunCount())
	}
	if r.Nodes["work"].Status != "pending" || r.SandboxID != "" {
		t.Fatal("queued LOOP started")
	}
	if len(r.Events) != 1 || r.Events[0].Type != "run.queued" {
		t.Fatalf("events=%+v", r.Events)
	}
	if err := e.DeleteRun(r.ID); err == nil {
		t.Fatal("queued deletion allowed")
	}
	if err := e.Cancel(r.ID); err != nil {
		t.Fatal(err)
	}
	cancelled, _ := s.RunState(r.ID)
	if cancelled.Status != "cancelled" || cancelled.AdmissionState != "unstarted" {
		t.Fatal(cancelled)
	}
	if promoted, err := s.PromoteQueuedRuns(); err != nil || len(promoted) != 0 {
		t.Fatalf("promoted=%v err=%v", promoted, err)
	}
}

func TestQueuedSOPAutomaticallyStartsAfterSuccess(t *testing.T) {
	t.Parallel()
	s, _ := repo.OpenTest()
	defer s.Close()
	wf := domain.WorkflowDefinition{ID: "queue-approval", Name: "Queue", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "gate", Name: "Gate", Type: "approval", MaxAttempts: 1}}}
	if err := s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	for i := range repo.ProjectRunLimit {
		if err := s.PutRun(domain.Run{ID: fmt.Sprintf("occupied-%d", i), Status: "running", OwnerInstanceID: "other", LeaseUntil: time.Now().Add(time.Minute), ExecutionContext: domain.TelemetryContext{ProjectID: "p"}}); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("queue-worker", "queue-host", time.Minute, true)
	r, err := e.StartWithRepositoriesContext(wf.ID, "", nil, domain.TelemetryContext{ProjectID: "p"})
	if err != nil || r.Status != "queued" {
		t.Fatalf("run=%+v err=%v", r, err)
	}
	updates, unsubscribe, err := e.Subscribe(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	<-updates
	held, _ := s.RunState("occupied-0")
	held.Status = "succeeded"
	if err := s.PutRun(held); err != nil {
		t.Fatal(err)
	}
	e.ResumeInterruptedRuns()
	waitRun(t, s, r.ID, 3*time.Second, func(got domain.Run) bool { return got.Status == "waiting" })
	select {
	case update := <-updates:
		if update.Status == "queued" {
			t.Fatal("queue promotion not published")
		}
	case <-time.After(time.Second):
		t.Fatal("no promotion event")
	}
	if err := e.Cancel(r.ID); err != nil {
		t.Fatal(err)
	}
	e.Drain(context.Background())
}

func TestCancelQueuedArchivedParentSettlesChild(t *testing.T) {
	e, s, parent, child, _ := queuedRetainedParent(t, true)
	if err := e.Cancel(parent); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.RunState(child); got.Status != "cancelled" {
		t.Fatalf("archived parent left child %s", got.Status)
	}
}
