package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWindowsDirectClaim(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	e := engine.New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("", "", 0, false)
	h := New(s, e, tracker.NewService(), "", "")
	p := domain.Project{ID: "p", OwnerID: 801}
	must(s.PutProject(p))
	token, hash, err := newRunnerSessionToken()
	must(err)
	expires := time.Now().Add(time.Hour)
	r := domain.Runner{ID: "win", Name: "win", OwnerUserID: p.OwnerID, OS: "windows", SessionTokenHash: hash, SessionExpiresAt: &expires, Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionDockerExit, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{"terminal", "windows-direct-v1"}}}}
	must(s.PutRunner(r))
	share := func() { must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID})) }
	share()
	profile := domain.SandboxProfile{ID: "windows-direct-p-win", DirectRunnerID: r.ID, Name: "Windows direct", ProjectID: p.ID, Driver: "windows-direct"}
	must(s.PutSandbox(profile))
	wf := domain.WorkflowDefinition{ID: "wf", Name: "wf", ProjectID: p.ID, SandboxProfileID: profile.ID, DirectRunnerID: r.ID, Nodes: []domain.WorkflowNode{{ID: "step", Type: "script", Script: "echo ok", ExecutionRunnerID: r.ID}}}
	must(s.PutWorkflow(wf))
	run, err := e.StartWithRepositories(t.Context(), wf.ID, "", nil, domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID})
	must(err)
	task := domain.RunnerTask{RunID: run.ID, NodeID: "step", RunnerID: r.ID, Provider: "terminal", Command: "echo ok", Workspace: "runs/" + run.ID + "/workspace", Sandbox: run.WorkflowSnapshot.SandboxSnapshot, Invocation: &domain.RunnerInvocation{RunID: run.ID, NodeID: "step", DirectScriptLanguage: "powershell"}}
	claim := func(id string, want int) {
		t.Helper()
		rec := requestWithHeaders(t, h, http.MethodPost, "/api/runners/tasks/claim", map[string]any{"availableRuntimes": []string{"terminal", domain.WindowsDesktopProvider}, "noWait": true}, map[string]string{"Authorization": "Bearer " + token})
		if rec.Code != want {
			t.Errorf("%s claim HTTP %d, want %d", id, rec.Code, want)
			return
		}
		if want == http.StatusOK {
			var body struct{ Task domain.RunnerTask }
			must(json.Unmarshal(rec.Body.Bytes(), &body))
			if body.Task.ID != id || body.Task.Action != task.Action {
				t.Errorf("claim %s got %s", id, body.Task.ID)
			}
		} else if saved, _ := s.RunnerTask(id); saved.Status != domain.RunnerTaskFailed {
			t.Errorf("%s status %s", id, saved.Status)
		}
	}
	task.ID = "revoked"
	must(s.PutRunnerTask(task))
	must(s.SetRunnerSharedProjects(r.ID, p.OwnerID, nil))
	claim(task.ID, 204)
	share()
	task.ID = "disabled"
	must(s.PutRunnerTask(task))
	disabled := r
	disabled.Runtimes = nil
	must(s.PutRunner(disabled))
	claim(task.ID, 204)
	must(s.PutRunner(r))
	task.ID = "mismatch"
	wrong := task
	wrong.RunID = "absent"
	must(s.PutRunnerTask(wrong))
	claim(task.ID, 204)
	task.ID = "changed"
	changed := task
	changed.Sandbox = domain.RunnerSandbox(profile)
	changed.Sandbox.Profile.Environment = map[string]string{"EXTRA": "1"}
	must(s.PutRunnerTask(changed))
	claim(task.ID, 204)
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.ID = "no-selection"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.ID = "no-profile"
	task.Sandbox = nil
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Sandbox = run.WorkflowSnapshot.SandboxSnapshot
	task.Action = ""
	task.ID = "ok"
	must(s.PutRunnerTask(task))
	claim(task.ID, 200)

	system := r
	system.Runtimes = []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline, Capabilities: []string{domain.WindowsDirectCapability, domain.WindowsSystemCapability}}}
	must(s.PutRunner(system))
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.ID = "capability-without-selection"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Action = ""
	wf, _ = s.Workflow(wf.ID)
	wf.Nodes[0].WindowsExecution = domain.WindowsExecutionSystem
	must(s.PutWorkflow(wf))
	run, err = e.StartWithRepositories(t.Context(), wf.ID, "", nil, domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID})
	must(err)
	task.RunID, task.Invocation.RunID = run.ID, run.ID
	task.Workspace, task.Sandbox = "runs/"+run.ID+"/workspace", run.WorkflowSnapshot.SandboxSnapshot
	task.ID = "missing-action"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Action = domain.RunnerTaskActionWindowsSystemScript
	task.ID = "system-disabled"
	must(s.PutRunnerTask(task))
	must(s.PutRunner(r))
	claim(task.ID, 204)
	must(s.PutRunner(system))
	task.ID = "system-retry"
	task.MaxAttempts = 2
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.MaxAttempts = 1
	task.ID = "modified"
	task.Command = "echo changed"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.ID = "system-ok"
	task.Command = "echo ok"
	must(s.PutRunnerTask(task))
	claim(task.ID, 200)

	system.Runtimes = append(system.Runtimes, domain.RunnerRuntime{Provider: domain.WindowsDesktopProvider, Status: domain.RuntimeStatusOnline})
	must(s.PutRunner(system))
	task.ID, task.Provider, task.Action = "wrong-provider", domain.WindowsDesktopProvider, ""
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	wf, _ = s.Workflow(wf.ID)
	wf.Nodes[0].WindowsExecution = domain.WindowsExecutionDesktop
	wf.Nodes[0].ArtifactOutputs = []domain.ArtifactContract{{Name: "window", Path: "window.png", Required: true}}
	must(s.PutWorkflow(wf))
	run, err = e.StartWithRepositories(t.Context(), wf.ID, "", nil, domain.TelemetryContext{ProjectID: p.ID, ResponsibleUserID: p.OwnerID})
	must(err)
	task.RunID, task.Invocation.RunID = run.ID, run.ID
	task.Workspace, task.Sandbox = "runs/"+run.ID+"/workspace", run.WorkflowSnapshot.SandboxSnapshot
	task.Invocation.ArtifactTransfer, task.Invocation.ReportOutputs = true, true
	task.Invocation.OutputFiles = []string{"other.png"}
	task.Invocation.FreshOutputFiles = task.Invocation.OutputFiles
	task.ID = "wrong-window"
	must(s.PutRunnerTask(task))
	claim(task.ID, 204)
	task.Invocation.OutputFiles = []string{"window.png"}
	task.Invocation.FreshOutputFiles = task.Invocation.OutputFiles
	task.ID = "screen"
	must(s.PutRunnerTask(task))
	claim(task.ID, 200)
	checkDesktopTransfer(t, h, s, token, task)
}

func checkDesktopTransfer(t *testing.T, h http.Handler, s *repo.Store, token string, task domain.RunnerTask) {
	t.Helper()
	headers := map[string]string{"Authorization": "Bearer " + token}
	base := "/api/runners/tasks/" + task.ID + "/"
	var body bytes.Buffer
	if err := png.Encode(&body, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	put := func(path string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, base+"output-file?path="+path, bytes.NewReader(body.Bytes()))
		req.Header.Set("Authorization", headers["Authorization"])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("upload %s got %d want %d %s", path, w.Code, status, w.Body)
		}
		return w.Body.Bytes()
	}
	put("window.png", 409)
	if w := requestWithHeaders(t, h, http.MethodPost, base+"start", nil, headers); w.Code != 200 {
		t.Fatal(w.Code)
	}
	put("other.png", 400)
	body.Bytes()[0] ^= 1
	put("window.png", 400)
	body.Bytes()[0] ^= 1
	var blob domain.ArtifactBlob
	if err := json.Unmarshal(put("window.png", 200), &blob); err != nil {
		t.Fatal(err)
	}
	post := func(out domain.RunnerTaskOutputs, want int) {
		t.Helper()
		w := requestWithHeaders(t, h, http.MethodPost, base+"complete", map[string]any{"status": "success", "exitCode": 0, "outputs": out}, headers)
		if w.Code != want {
			t.Fatalf("complete got %d want %d %s", w.Code, want, w.Body)
		}
	}
	post(domain.RunnerTaskOutputs{Files: map[string]string{"window.png": "inline"}}, 400)
	out := domain.RunnerTaskOutputs{FileBlobs: map[string]domain.ArtifactBlob{"window.png": blob}}
	post(out, 400)
	out.FreshOutputFiles = []string{"window.png"}
	if w := requestWithHeaders(t, h, http.MethodPost, base+"complete", map[string]any{"status": "failed", "exitCode": 23, "outputs": out}, headers); w.Code != 400 {
		t.Fatal("failed attempt published an image", w.Code)
	}
	wrong := blob
	wrong.SHA256 = "wrong"
	out.FileBlobs["window.png"] = wrong
	post(out, 400)
	out.FileBlobs["window.png"] = blob
	post(out, 200)
	saved, _ := s.RunnerTask(task.ID)
	if saved.Outputs == nil || saved.Outputs.FileBlobs["window.png"] != blob {
		t.Fatal("missing transfer")
	}
	_, reader, err := s.OpenArtifactBlob(t.Context(), task.RunID, blob.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(data, body.Bytes()) || fmt.Sprintf("%x", sha256.Sum256(data)) != blob.SHA256 {
		t.Fatal("window PNG mismatch", err)
	}
	t.Logf("synthetic PNG bytes=%d sha256=%s", len(data), blob.SHA256)
}
