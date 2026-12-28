package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestSucceededRunnerWorkspaceQueuesImmediateDurableCleanup(t *testing.T) {
	t.Parallel()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	engine := New(store, runtime.NewManager(t.TempDir()))
	runner := domain.Runner{ID: "runner-cleanup", Name: "cleanup runner", Status: domain.RunnerStatusOffline}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{
		ID: "remote-cleanup", Status: "succeeded",
		ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: runner.ID},
		Nodes:            map[string]*domain.NodeRun{},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}

	engine.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, _ domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		payload, _ := json.Marshal(map[string]any{"checkpoint": runtime.EmptyWorkspaceCheckpoint()})
		return domain.RunnerWorkspaceResponse{Payload: payload}, nil
	}
	engine.reconcileTerminalWorkspaceCleanup()

	cleaned, _ := store.Run(run.ID)
	if cleaned.WorkspaceCleanedAt.IsZero() {
		t.Fatal("succeeded runner workspace was not marked unavailable")
	}
	task, ok := store.RunnerTask("rt-cleanup-" + run.ID)
	if !ok || task.Action != domain.RunnerTaskActionCleanupRun || task.RunnerID != runner.ID {
		t.Fatalf("durable runner cleanup was not queued: %+v", task)
	}
}

func TestCancelledWindowsDirectWorkspaceWaitsForCheckpointBeforeCleanup(t *testing.T) {
	t.Parallel()
	e, store := newRecoveryEngine(t)
	now := time.Now().UTC()
	runner := domain.Runner{ID: "win", OS: "windows", OwnerUserID: 7, Status: domain.RunnerStatusOnline}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRunnerRunLimit(runner.ID, 1); err != nil {
		t.Fatal(err)
	}
	profile := domain.SandboxProfile{
		ID: "windows-direct-project-win", ProjectID: "project",
		Driver: domain.SandboxDriverWindowsDirect, DirectRunnerID: runner.ID,
	}
	workflow := domain.WorkflowDefinition{
		ID: "script", ProjectID: profile.ProjectID, DirectRunnerID: runner.ID,
		SandboxProfileID: profile.ID, SandboxSnapshot: &domain.RunnerSandboxSpec{Profile: profile},
		Nodes: []domain.WorkflowNode{{
			ID: "step", Type: "script", Script: "echo fixture", ScriptLanguage: "powershell",
			WindowsExecution: domain.WindowsExecutionBackground,
		}},
	}
	run := domain.Run{
		ID: "run-cancelled-direct", WorkflowID: workflow.ID, WorkflowSnapshot: workflow,
		Status: "cancelled", AdmissionState: "held", CreatedAt: now, UpdatedAt: now,
		Events: []domain.RunEvent{{ID: "cancel", Type: "run.cancelled", Timestamp: now}},
		ExecutionContext: domain.TelemetryContext{
			ProjectID: profile.ProjectID, ExecutionMode: domain.ExecutionModeRunner,
			ExecutionRunnerID: runner.ID, WorkflowRunnerPinned: true,
			RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared,
		},
		Nodes: map[string]*domain.NodeRun{"step": {NodeID: "step", Status: "cancelled"}},
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	script := domain.RunnerTask{
		ID: "rt-cancelled-direct-step", RunID: run.ID, RunnerID: runner.ID, NodeID: "step",
		Provider: "terminal", Status: domain.RunnerTaskCanceled, Attempt: 1, MaxAttempts: 1,
	}
	if err := store.PutRunnerTask(script); err != nil {
		t.Fatal(err)
	}
	next := domain.Run{ID: "next-direct", WorkflowID: workflow.ID, WorkflowSnapshot: workflow,
		ExecutionContext: run.ExecutionContext, Status: "running", Nodes: map[string]*domain.NodeRun{}}
	if err := store.PutRun(next); err != nil {
		t.Fatal(err)
	}
	assertLoad := func(want domain.RunnerLoad) {
		t.Helper()
		loads, err := store.RunnerLoadSnapshots([]string{runner.ID})
		if err != nil || loads[runner.ID] != want {
			t.Fatalf("machine load = %v, want %v, err=%v", loads, want, err)
		}
	}
	assertLoad(domain.RunnerLoad{OccupiedRuns: 1, QueuedRuns: 1})
	workspace := t.TempDir()
	const fixture = "files left by the cancelled script"
	if err := os.WriteFile(filepath.Join(workspace, "marker.txt"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	var transfer runtime.CheckpointTransfers
	t.Cleanup(transfer.Close)
	denyCheckpoint := true
	var requests, notifications []string
	e.WorkspaceCheckpointTransport = func(ctx context.Context, target domain.Run, request domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		if target.ID != run.ID || e.defaultExecutionRunner(target) != runner.ID ||
			request.RunID != run.ID || request.WorkspaceLayout != domain.RunnerWorkspaceLayoutShared {
			t.Fatalf("checkpoint lost the frozen run or Runner binding: %+v", request)
		}
		requests = append(requests, request.Operation)
		if denyCheckpoint {
			return domain.RunnerWorkspaceResponse{
				Status: http.StatusForbidden, Error: "workspace operations unavailable on the Windows controller",
			}, nil
		}
		return transfer.Handle(ctx, workspace, request), nil
	}
	e.SetRunnerDispatchNotify(func(provider string) {
		notifications = append(notifications, provider)
		meta, ok := store.WorkspaceCheckpoint(run.ID)
		if !ok || meta.SavedAt == nil || meta.ArchiveID == "" || meta.Error != "" {
			t.Error("cleanup was dispatched before a complete checkpoint was saved")
		}
	})

	e.reconcileTerminalWorkspaceCleanup()
	e.reconcileTerminalWorkspaceCleanup()
	settled, err := store.RunWithNodes(run.ID)
	if err != nil || settled.ID != run.ID || settled.Status != "cancelled" ||
		!settled.WorkspaceCleanedAt.IsZero() || settled.AdmissionState != "held" {
		t.Fatalf("forbidden checkpoint changed the cancelled run: status=%s admission=%s cleaned=%v err=%v",
			settled.Status, settled.AdmissionState, settled.WorkspaceCleanedAt, err)
	}
	failed, exists := store.WorkspaceCheckpoint(run.ID)
	if !exists || failed.Error == "" || failed.SavedAt != nil || failed.SaveRetryAt == nil || !failed.SaveRetryAt.After(now) {
		t.Fatalf("forbidden checkpoint was not recorded for retry: %+v", failed)
	}
	if tasks := store.RunnerTasks(); len(tasks) != 1 || tasks[0].ID != script.ID || tasks[0].Status != script.Status || tasks[0].Attempt != 1 {
		t.Fatalf("expected only the original cancelled script task, got %+v", tasks)
	}
	if !slices.Equal(requests, []string{domain.RunnerWorkspaceOperationCheckpointExport}) || len(notifications) != 0 {
		t.Fatalf("checkpoint denial duplicated a request or dispatched a task: requests=%v notifications=%v", requests, notifications)
	}

	// The controller's 403 is retryable. Only the third failure frees the
	// machine slot, without authorizing deletion or replaying the script.
	const denied = "workspace checkpoint request failed (HTTP 403): workspace operations unavailable on the Windows controller"
	for attempt, want := range []string{"held", "held", "released"} {
		if attempt > 0 {
			e.cleanupWorkspace(settled, *failed.SaveRetryAt)
			e.reconcileTerminalWorkspaceCleanup()
			settled, _ = store.RunState(run.ID)
			failed, _ = store.WorkspaceCheckpoint(run.ID)
		}
		if failed.Error != denied || failed.SaveFailures != attempt+1 || failed.SaveRetryAt == nil || failed.SavedAt != nil ||
			len(requests) != attempt+1 || requests[attempt] != domain.RunnerWorkspaceOperationCheckpointExport {
			t.Fatalf("attempt %d: requests=%v checkpoint=%+v", attempt+1, requests, failed)
		}
		if settled.AdmissionState != want || settled.Status != "cancelled" || !settled.WorkspaceCleanedAt.IsZero() {
			t.Fatalf("attempt %d: admission=%q want %q, status=%q cleaned=%v", attempt+1, settled.AdmissionState, want, settled.Status, settled.WorkspaceCleanedAt)
		}
		if want == "held" {
			if promoted, err := store.PromoteQueuedRuns(); err != nil || len(promoted) != 0 {
				t.Fatalf("premature promotion: %v, err=%v", promoted, err)
			}
		}
	}
	assertLoad(domain.RunnerLoad{QueuedRuns: 1})
	if promoted, err := store.PromoteQueuedRuns(); err != nil || !slices.Equal(promoted, []string{next.ID}) {
		t.Fatalf("same-machine promotion: %v, err=%v", promoted, err)
	}
	assertLoad(domain.RunnerLoad{RunningRuns: 1, OccupiedRuns: 1})
	if len(settled.Events) != 2 || settled.Events[0].ID != "cancel" || settled.Events[1].Type != "admission.released" {
		t.Fatalf("expected original history and one release event, got %+v", settled.Events)
	}
	if tasks := store.RunnerTasks(); len(tasks) != 1 || tasks[0].ID != script.ID || tasks[0].Status != script.Status ||
		tasks[0].Attempt != 1 || len(notifications) != 0 {
		t.Fatalf("unexpected dispatch after release: tasks=%v notifications=%v", tasks, notifications)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "marker.txt")); err != nil || string(data) != fixture {
		t.Fatalf("unsaved workspace changed: %q, %v", data, err)
	}

	denyCheckpoint = false
	e.cleanupWorkspace(settled, failed.SaveRetryAt.Add(time.Second))
	e.reconcileTerminalWorkspaceCleanup()
	cleanupID := "rt-cleanup-" + run.ID
	cleanup, exists := store.RunnerTask(cleanupID)
	if !exists || cleanup.Action != domain.RunnerTaskActionCleanupRun || cleanup.RunID != run.ID ||
		cleanup.RunnerID != runner.ID || cleanup.Status != domain.RunnerTaskQueued ||
		cleanup.Workspace != "runs/"+run.ID || cleanup.Sandbox == nil || cleanup.Sandbox.Profile.ID != profile.ID {
		t.Fatalf("missing cleanup for the original Runner workspace: %+v", cleanup)
	}
	if tasks := store.RunnerTasks(); len(tasks) != 2 || !slices.Equal(notifications, []string{"terminal"}) {
		t.Fatalf("cleanup was not queued and notified exactly once: task count=%d notifications=%v", len(tasks), notifications)
	}
	wantRequests := []string{
		domain.RunnerWorkspaceOperationCheckpointExport, domain.RunnerWorkspaceOperationCheckpointExport,
		domain.RunnerWorkspaceOperationCheckpointExport, domain.RunnerWorkspaceOperationCheckpointExport,
		domain.RunnerWorkspaceOperationCheckpointRead, domain.RunnerWorkspaceOperationCheckpointClose,
	}
	if !slices.Equal(requests, wantRequests) {
		t.Fatalf("checkpoint transfer was incomplete or repeated: got %v, want %v", requests, wantRequests)
	}
	archive, err := store.WorkspaceCheckpointArchive(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	if err := runtime.RestoreWorkspaceCheckpoint(restored, archive); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(restored, "marker.txt"))
	if err != nil || string(content) != fixture {
		t.Fatalf("saved checkpoint did not restore the fixture: %q, %v", content, err)
	}
}

func TestRetryCancelsQueuedRunnerCleanupAndAllowsLaterCleanup(t *testing.T) {
	t.Parallel()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	e := New(store, runtime.NewManager(t.TempDir()))
	e.executeRuns = false
	runner := domain.Runner{ID: "runner-replay", Name: "replay runner", Status: domain.RunnerStatusOnline, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline}}}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "replay-remote", Nodes: []domain.WorkflowNode{{ID: "work", Type: "command"}}}
	run := domain.Run{ID: "run-replay-remote", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "cancelled", WorkspaceCleanedAt: time.Now().UTC(), ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: runner.ID}, Nodes: map[string]*domain.NodeRun{"work": {NodeID: "work", Status: "cancelled"}}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	cleanupID := "rt-cleanup-" + run.ID
	if err := store.PutRunnerTask(domain.RunnerTask{ID: cleanupID, RunnerID: runner.ID, Provider: "terminal", Action: domain.RunnerTaskActionCleanupRun, RunID: run.ID, Status: domain.RunnerTaskQueued}); err != nil {
		t.Fatal(err)
	}
	// A Main Bot attempt on a legacy runner can leave a row without an archive.
	token, err := e.BeginConversationWorkspaceUse(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EndConversationWorkspaceUse(context.Background(), run.ID, token); err != nil {
		t.Fatal(err)
	}
	e.WorkspaceCheckpointTransport = func(context.Context, domain.Run, domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		t.Fatal("legacy retry attempted a snapshot RPC without a saved archive")
		return domain.RunnerWorkspaceResponse{}, nil
	}
	if err := e.Retry(run.ID, "work", "重跑", "补充上下文"); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Run(run.ID)
	task, _ := store.RunnerTask(cleanupID)
	if got.Status != "running" || !got.WorkspaceCleanedAt.IsZero() || task.Status != domain.RunnerTaskCanceled {
		t.Fatalf("replayed run = %+v, cleanup = %+v", got, task)
	}
	// A previous completed cleanup must not suppress cleanup after this replay.
	task.Status = domain.RunnerTaskSuccess
	if err := store.PutRunnerTask(task); err != nil {
		t.Fatal(err)
	}
	if err := e.queueRunnerRunCleanup(got); err != nil {
		t.Fatal(err)
	}
	task, _ = store.RunnerTask(cleanupID)
	if task.Status != domain.RunnerTaskQueued {
		t.Fatalf("later cleanup = %+v", task)
	}
}

func TestFailedWorkspaceIsNeverCleanedAutomatically(t *testing.T) {
	t.Parallel()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	engine := New(store, runtime.NewManager(t.TempDir()))
	run := domain.Run{ID: "failed-cleanup", Status: "failed", Nodes: map[string]*domain.NodeRun{}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}

	engine.reconcileTerminalWorkspaceCleanup()

	kept, _ := store.Run(run.ID)
	if !kept.WorkspaceCleanedAt.IsZero() {
		t.Fatal("failed workspace was cleaned automatically")
	}
}

func TestCompletedConversationSavesBeforeReclamationEvenWhenNotArchived(t *testing.T) {
	t.Parallel()
	e, s := newRecoveryEngine(t)
	r := domain.Run{ID: "conversation-workspace", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: "platform"}, Nodes: map[string]*domain.NodeRun{}}
	if err := s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	session, err := s.EnsureRunAssistantSession(r.ID, "platform", "Follow-up edits", 1)
	if err != nil {
		t.Fatal(err)
	}
	e.reconcileTerminalWorkspaceCleanup()
	got, _ := s.RunState(r.ID)
	if got.WorkspaceCleanedAt.IsZero() {
		t.Fatal("completed LOOP workspace was not reclaimed")
	}
	kept := false
	for _, id := range e.liveSandboxRunIDs() {
		if id == r.ID {
			kept = true
		}
	}
	if kept {
		t.Fatal("reclaimed workspace was retained by background sweep")
	}
	if _, err = s.WorkspaceCheckpointArchive(r.ID); err != nil {
		t.Fatal("reclaimed without durable snapshot", err)
	}
	if err = s.SetAssistantSessionArchived(session.UserID, session.ID, true); err != nil {
		t.Fatal(err)
	}
	e.reconcileTerminalWorkspaceCleanup()
	got, _ = s.RunState(r.ID)
	if got.WorkspaceCleanedAt.IsZero() {
		t.Fatal("archived workspace was never reclaimed")
	}
}
