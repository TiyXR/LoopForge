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
	complete(run.ID, "rt-second", "check-2-4-2", run.ID, domain.RunnerTaskCanceled, 2, 2)
	complete(run.ID, "rt-historical", "check-2-3-1", run.ID, domain.RunnerTaskSuccess, 1, 1)
	complete(run.ID, "rt-invalid-id", "check-2-04-1", run.ID, domain.RunnerTaskSuccess, 1, 1)
	complete(run.ID, "rt-wrong-invocation-run", "check-2-4-3", "different-run", domain.RunnerTaskSuccess, 1, 1)
	if response := client.call(viewer, http.MethodGet, "/api/runs/"+run.ID, "", ""); response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "rt-first") {
		t.Fatalf("outsider response: %d", response.Code)
	}
	viewerUser, _ := store.UserByLoginName("member")
	project, _ = store.Project(projectID)
	project.Members = []domain.ProjectMember{{UserID: viewerUser.ID, Role: "viewer"}}
	if err := store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	assertView(run, []domain.RunnerProcessTreeExitObservation{
		{TaskID: "rt-first", RunnerID: runnerID, NodeID: nodeID, NodeAttempt: 4, ProcessTreeExitedAttempt: 1},
		{TaskID: "rt-second", RunnerID: runnerID, NodeID: nodeID, NodeAttempt: 4, ProcessTreeExitedAttempt: 2},
	})
	for _, tc := range []struct{ name, mode string }{
		{"ambiguous", domain.ExecutionModeRunner}, {"legacy", domain.ExecutionModeRunner}, {"ordinary", domain.ExecutionModeCloud},
	} {
		run := createRun("run-"+tc.name, tc.mode, "succeeded")
		observation := 1
		if tc.name == "legacy" {
			observation = 0
		}
		complete(run.ID, "rt-"+tc.name, "check-2-4-1", run.ID, domain.RunnerTaskSuccess, 1, observation)
		if tc.name == "ambiguous" {
			complete(run.ID, "rt-duplicate", "check-2-4-1", run.ID, domain.RunnerTaskSuccess, 1, 0)
		}
		assertView(run, nil)
	}
}
