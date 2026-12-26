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

func TestRunAdmissionNestedApprovalReleasesAndReclaimsOneSlot(t *testing.T) {
	for _, mode := range []string{"approve", "restart", "cancel", "missing"} {
		t.Run(mode, func(t *testing.T) { checkNestedApproval(t, mode) })
	}
}

func checkNestedApproval(t *testing.T, mode string) {
	e, s := newRecoveryEngine(t)
	if err := s.SetPlatformRunnerRunLimit(1, 1); err != nil {
		t.Fatal(err)
	}
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "leaf", Name: "Gate", Nodes: []domain.WorkflowNode{{ID: "gate", Name: "Gate", Type: "approval"}}},
		{ID: "middle", Name: "Middle", Nodes: []domain.WorkflowNode{{ID: "sub", Name: "Gate", Type: "sop", SOPWorkflowID: "leaf"}}},
		{ID: "outer", Name: "Outer", Nodes: []domain.WorkflowNode{{ID: "sub", Name: "Middle", Type: "sop", SOPWorkflowID: "middle"}}},
	} {
		wf.SandboxProfileID = "test-native"
		if mode == "missing" && wf.ID != "leaf" {
			wf.Nodes[0].MaxAttempts = 3
		}
		if err := s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	run, err := e.Start("outer", "")
	if err != nil {
		t.Fatal(err)
	}
	childID := func(id string) string {
		t.Helper()
		return waitRun(t, s, id, 4*time.Second, func(r domain.Run) bool {
			return r.Nodes["sub"] != nil && r.Nodes["sub"].ChildRunID != ""
		}).Nodes["sub"].ChildRunID
	}
	middle := childID(run.ID)
	leaf := childID(middle)
	waitRun(t, s, leaf, 4*time.Second, func(r domain.Run) bool { return r.Status == "waiting" && r.OwnerInstanceID == "" })
	load := func() domain.RunnerLoad {
		t.Helper()
		loads, err := s.LoadSnapshots(nil)
		if err != nil {
			t.Fatal(err)
		}
		return loads[repo.PlatformAdmissionBucketKey]
	}
	waitRun(t, s, run.ID, 3*time.Second, func(r domain.Run) bool { return load().OccupiedRuns == 0 })
	if mode == "restart" || mode == "missing" {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		if err := e.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		host := e.workspaceHost
		e = New(s, e.sandboxes)
		e.ConfigureExecution("recovered", host, 5*time.Second, true)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := e.Drain(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	if mode == "missing" {
		if err := e.Cancel(leaf); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRun(leaf); err != nil {
			t.Fatal(err)
		}
		e.ResumeInterruptedRuns()
		got := waitRun(t, s, middle, 4*time.Second, func(r domain.Run) bool {
			return r.Status == "failed" || r.Nodes["sub"].ChildRunID != leaf
		})
		if got.Status != "failed" || childRunsOf(s, middle) != 0 || got.Nodes["sub"].ChildRunID != leaf {
			t.Fatal("missing child was silently replaced during recovery")
		}
		outer := waitRun(t, s, run.ID, 4*time.Second, func(r domain.Run) bool {
			return r.Status == "failed" || r.Nodes["sub"].ChildRunID != middle
		})
		if outer.Status != "failed" || childRunsOf(s, run.ID) != 1 || outer.Nodes["sub"].ChildRunID != middle || outer.Nodes["sub"].Attempt != 1 ||
			outer.Nodes["sub"].RecoveryState != domain.RunRecoveryChildUnavailable || got.Nodes["sub"].RecoveryState != domain.RunRecoveryChildUnavailable {
			t.Fatal("an ancestor retried a subtree with missing execution evidence")
		}
		return
	}
	if err := s.PutRun(domain.Run{ID: "other", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if other, _ := s.RunState("other"); other.Status != "running" {
		t.Fatal("waiting subtree blocked independent work")
	}
	if mode == "restart" {
		// Keep the second run owned while recovering the observers.
		if err := s.TryAcquireRunLease("other", "independent", 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		if resumed := e.ResumeInterruptedRuns(); len(resumed) != 2 {
			t.Fatalf("resumed %v", resumed)
		}
		for id, want := range map[string]string{run.ID: middle, middle: leaf} {
			waitRun(t, s, id, 3*time.Second, func(r domain.Run) bool {
				n := r.Nodes["sub"]
				return r.Status == "running" && r.AdmissionState == "retained" && n.Status == "running" && n.ChildRunID == want
			})
		}
		if got := load(); got.OccupiedRuns != 1 || got.QueuedRuns != 0 {
			t.Fatalf("restart load: %+v", got)
		}
		if err := s.ReleaseRunLease("other", "independent", 1); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "cancel" {
		if err := e.Cancel(leaf); err != nil {
			t.Fatal(err)
		}
		waitRun(t, s, run.ID, 5*time.Second, func(r domain.Run) bool { return r.Status == "failed" })
		if got := load(); got.OccupiedRuns != 1 || got.QueuedRuns != 0 {
			t.Fatalf("cancel load: %+v", got)
		}
		return
	}
	before, _ := s.RunState(leaf)
	if err := e.Approve(leaf, "gate", ""); !errors.Is(err, repo.ErrChildAdmissionFull) {
		t.Fatalf("approval bypassed the limit: %v", err)
	}
	if got, _ := s.RunState(leaf); got.Revision != before.Revision || got.Status != "waiting" || got.OwnerInstanceID != "" {
		t.Fatal("refused activation changed the waiting child")
	}
	other, _ := s.RunState("other")
	other.Status = "succeeded"
	if err := s.PutRun(other); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(leaf, "gate", ""); err != nil {
		t.Fatal(err)
	}
	waitRun(t, s, run.ID, 5*time.Second, func(r domain.Run) bool { return r.Status == "succeeded" })
	if childRunsOf(s, run.ID) != 1 || childRunsOf(s, middle) != 1 {
		t.Fatal("duplicated child")
	}
	if got := load(); got.OccupiedRuns != 0 || got.QueuedRuns != 0 {
		t.Fatalf("load after handoff: %+v", got)
	}
}

func TestRunAdmissionObservingParentKeepsSlotForActiveSibling(t *testing.T) {
	e, s := newRecoveryEngine(t)
	parent := domain.Run{ID: "observer", Status: "running", WorkflowSnapshot: domain.WorkflowDefinition{ID: "root",
		Nodes: []domain.WorkflowNode{{ID: "watch", Type: "sop"}, {ID: "work", Type: "command"}}}, Nodes: map[string]*domain.NodeRun{
		"watch": {NodeID: "watch", Status: "running", ChildRunID: "gate"}, "work": {NodeID: "work", Status: "running"}}}
	if err := s.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	if err := s.TryAcquireRunLease(parent.ID, "worker", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{ID: "gate", Status: "waiting", ExecutionContext: domain.TelemetryContext{ParentRunID: parent.ID}}); err != nil {
		t.Fatal(err)
	}
	parent, _ = s.RunState(parent.ID)
	e.retainWaitingParent(parent)
	got, _ := s.RunState(parent.ID)
	if got.AdmissionState != "held" {
		t.Fatal("running sibling lost its slot")
	}
	got.Nodes["work"].Status = "succeeded"
	if err := s.PutRunSettlement(got); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RetainWaitingParent(parent, []string{"gate"}); ok || err != nil {
		t.Fatalf("stale parent: %v %v", ok, err)
	}
	got, _ = s.RunState(parent.ID)
	e.retainWaitingParent(got)
	if current, _ := s.RunState(parent.ID); current.AdmissionState != "retained" {
		t.Fatal("idle tree did not release after sibling finished")
	}
}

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
