package httpapi

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunProjectsCompletedWindowsJobObservations(t *testing.T) {
	store, client, _, viewer := platformSettingsFixture(t)
	runnerID, token := registerTestRunner(t, client.h)
	runner, _ := store.Runner(runnerID)
	runner.OS = "windows"
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	const projectID, nodeID = "exit-project", "check-2"
	owner, _ := store.UserByLoginName("owner")
	project := domain.Project{ID: projectID, Name: "Private exit test", OwnerID: owner.ID}
	if err := store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	profile := domain.SandboxProfile{ID: "windows-direct-" + projectID + "-" + runnerID,
		Driver: domain.SandboxDriverWindowsDirect, ProjectID: projectID, DirectRunnerID: runnerID}
	createRun := func(id, mode, status string) domain.Run {
		t.Helper()
		run := domain.Run{ID: id, Status: status, WorkflowID: "fixture", Revision: 9,
			WorkflowSnapshot: domain.WorkflowDefinition{ID: "fixture", ProjectID: projectID,
				DirectRunnerID: runnerID, SandboxSnapshot: &domain.RunnerSandboxSpec{Profile: profile}},
			ExecutionContext: domain.TelemetryContext{ProjectID: projectID, ExecutionMode: mode,
				ExecutionRunnerID: runnerID, WorkflowRunnerPinned: true},
			Nodes: map[string]*domain.NodeRun{nodeID: {NodeID: nodeID, Attempt: 4, Status: status}},
		}
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
		saved, ok := store.RunView(id)
		if !ok {
			t.Fatal("run was not persisted")
		}
		return saved
	}
	complete := func(runID, taskID, invocationID, invocationRunID, taskStatus string, claim, observation int) {
		t.Helper()
		task := domain.RunnerTask{ID: taskID, RunnerID: runnerID, Provider: "codex", RunID: runID, NodeID: nodeID,
			Prompt: "private-fixture-prompt", Workspace: "D:/private-fixture-workspace", Attempt: claim - 1, MaxAttempts: claim,
			Invocation: &domain.RunnerInvocation{RunID: invocationRunID, NodeID: nodeID,
				InvocationID: invocationID, CredentialSource: domain.RuntimeAuthLocal},
			Sandbox: &domain.RunnerSandboxSpec{Profile: profile}}
		now := time.Now().UTC()
		if err := store.PutRunnerTask(task); err != nil {
			t.Fatal(err)
		}
		claimed, ok, err := store.ClaimRunnerTask(runnerID, []string{"codex"}, now, time.Minute)
		if err != nil || !ok || claimed.ID != taskID || claimed.Attempt != claim {
			t.Fatalf("claim %q: got task=%q attempt=%d: %v", taskID, claimed.ID, claimed.Attempt, err)
		}
		if err := store.StartRunnerTask(taskID, runnerID, now); err != nil {
			t.Fatal(err)
		}
		if taskStatus == domain.RunnerTaskRunning {
			return
		}
		body := map[string]any{"status": taskStatus, "result": "private-fixture-result",
			"outputs": map[string]any{"files": map[string]string{"gate.json": `{"processTreeExitedAttempt":9}`}}}
		if observation > 0 {
			body["processTreeExitedAttempt"] = observation
		}
		response := requestWithHeaders(t, client.h, http.MethodPost, "/runners/tasks/"+taskID+"/complete", body,
			map[string]string{"Authorization": "Bearer " + token})
		if response.Code != http.StatusOK {
			t.Fatalf("complete %q: %d %s", taskID, response.Code, response.Body.String())
		}
	}
	assertView := func(run domain.Run, expected []domain.RunnerProcessTreeExitObservation) {
		t.Helper()
		response := client.call(viewer, http.MethodGet, "/api/runs/"+run.ID, "", "")
		var view struct {
			Revision                    int
			Status                      string
			ProcessTreeExitObservations []domain.RunnerProcessTreeExitObservation
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil ||
			view.Revision != run.Revision || view.Status != run.Status || !reflect.DeepEqual(expected, view.ProcessTreeExitObservations) {
			t.Fatalf("GET %q: status=%d run=%q revision=%d observations=%+v", run.ID, response.Code, view.Status, view.Revision, view.ProcessTreeExitObservations)
		}
		if strings.Contains(response.Body.String(), "private-fixture-") ||
			(len(expected) == 0 && strings.Contains(response.Body.String(), `"processTreeExitObservations"`)) {
			t.Fatalf("unexpected data in GET %q", run.ID)
		}
	}

	run := createRun("run-exit", domain.ExecutionModeRunner, "cancelled")
	complete(run.ID, "rt-first", "check-2-4-1", run.ID, domain.RunnerTaskSuccess, 1, 1)
	complete(run.ID, "rt-second", "check-2-4-2", run.ID, domain.RunnerTaskCanceled, 1, 1)
	complete(run.ID, "rt-historical", "check-2-3-1", run.ID, domain.RunnerTaskSuccess, 1, 1)
	if response := client.call(viewer, http.MethodGet, "/api/runs/"+run.ID, "", ""); response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "rt-first") {
		t.Fatalf("outsider response: %d", response.Code)
	}
	viewerUser, _ := store.UserByLoginName("member")
	project, _ = store.Project(projectID)
	project.Members = []domain.ProjectMember{{UserID: viewerUser.ID, Role: "viewer"}}
	if err := store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	partial := createRun("run-partial", domain.ExecutionModeRunner, "succeeded")
	complete(partial.ID, "rt-partial-observed", "check-2-4-1", partial.ID, domain.RunnerTaskSuccess, 1, 1)
	complete(partial.ID, "rt-partial-unobserved", "check-2-4-2", partial.ID, domain.RunnerTaskSuccess, 1, 0)
	assertView(partial, nil)

	assertView(run, []domain.RunnerProcessTreeExitObservation{
		{TaskID: "rt-first", RunnerID: runnerID, NodeID: nodeID, NodeAttempt: 4, ProcessTreeExitedAttempt: 1},
		{TaskID: "rt-historical", RunnerID: runnerID, NodeID: nodeID, NodeAttempt: 3, ProcessTreeExitedAttempt: 1},
		{TaskID: "rt-second", RunnerID: runnerID, NodeID: nodeID, NodeAttempt: 4, ProcessTreeExitedAttempt: 1},
	})
	if err := store.TryAcquireRunLease(run.ID, "fixture-scheduler", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	assertView(run, nil)

	for _, tc := range []struct {
		name, status, invocation, taskStatus string
		claim, observed                      int
	}{
		{"ambiguous", "succeeded", "check-2-4-1", domain.RunnerTaskSuccess, 1, 1},
		{"historical-unobserved", "succeeded", "check-2-3-1", domain.RunnerTaskSuccess, 1, 0},
		{"malformed", "succeeded", "check-2-04-1", domain.RunnerTaskSuccess, 1, 1},
		{"reclaimed", "succeeded", "check-2-4-2", domain.RunnerTaskSuccess, 2, 2},
		{"progress", "running", "check-2-4-2", domain.RunnerTaskSuccess, 1, 1},
		{"active-task", "succeeded", "check-2-4-2", domain.RunnerTaskRunning, 1, 0},
	} {
		run := createRun("run-"+tc.name, domain.ExecutionModeRunner, tc.status)
		complete(run.ID, "rt-"+tc.name+"-first", "check-2-4-1", run.ID, domain.RunnerTaskSuccess, 1, 1)
		complete(run.ID, "rt-"+tc.name+"-second", tc.invocation, run.ID, tc.taskStatus, tc.claim, tc.observed)
		assertView(run, nil)
	}

	other := createRun("run-other-task", domain.ExecutionModeRunner, "succeeded")
	complete(other.ID, "rt-other-first", "check-2-4-1", other.ID, domain.RunnerTaskSuccess, 1, 1)
	if err := store.PutRunnerTask(domain.RunnerTask{ID: "rt-other-cleanup", RunID: other.ID, RunnerID: "another-machine",
		Provider: "terminal", Action: domain.RunnerTaskActionCleanupRun, Status: domain.RunnerTaskQueued}); err != nil {
		t.Fatal(err)
	}
	assertView(other, nil)

	conflict := createRun("run-conflicting-link", domain.ExecutionModeRunner, "succeeded")
	complete(conflict.ID, "rt-linked-first", "check-2-4-1", conflict.ID, domain.RunnerTaskSuccess, 1, 1)
	complete("different-run", "rt-linked-second", "check-2-4-2", conflict.ID, domain.RunnerTaskSuccess, 1, 1)
	assertView(conflict, nil)
}
