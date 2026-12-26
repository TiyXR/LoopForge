package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
)

const windowsTestBrief = "Read 材料 A/库存.txt once. Call submit_gate_result and return its reason."

func windowsCodexFixture(t *testing.T, verified bool) (cvBHTTPFixture, domain.WorkflowDefinition, map[string]string) {
	t.Helper()
	return windowsCodexVersionFixture(t, domain.RunnerVersionWindowsCodex, verified)
}

func windowsCodexVersionFixture(t *testing.T, version string, verified bool) (cvBHTTPFixture, domain.WorkflowDefinition, map[string]string) {
	t.Helper()
	f := cvBNewHTTPFixture(t)
	rt := domain.RunnerRuntime{Provider: "codex", BinaryPath: "codex.exe", Status: domain.RuntimeStatusOffline, AuthMode: domain.RuntimeAuthLocal}
	bind := cvBRequest(t, f, http.MethodPost, "/api/runners/bind-codes", map[string]any{}, true)
	var issued struct{ Code string }
	if bind.Code != http.StatusOK || json.Unmarshal(bind.Body.Bytes(), &issued) != nil || issued.Code == "" {
		t.Fatalf("bind status %d", bind.Code)
	}
	reg := requestWithHeaders(t, f.h, http.MethodPost, "/api/runners/register", map[string]any{
		"name": "personal", "os": "windows", "arch": "amd64", "version": version,
		"maxConcurrency": 5, "runtimes": []domain.RunnerRuntime{rt},
	}, map[string]string{"X-Bootstrap-Token": issued.Code})
	var bound struct {
		RunnerID, SessionToken string
		RunLimit               int
	}
	expected := 1
	if version == domain.RunnerVersionWindowsParallel {
		expected = 5
	}
	if reg.Code != http.StatusOK || json.Unmarshal(reg.Body.Bytes(), &bound) != nil || bound.RunLimit != expected || bound.SessionToken == "" {
		t.Fatalf("register status %d", reg.Code)
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if verified {
		check(f.s.BeginWindowsCatalogProbe(bound.RunnerID, f.user.ID, "fixture"))
		check(f.s.FinishWindowsCatalogProbe(bound.RunnerID, f.user.ID, "fixture", windowsTestCatalog()))
	}
	project := domain.Project{ID: "personal-windows", OwnerID: f.user.ID, Members: []domain.ProjectMember{{UserID: 602, Role: domain.ProjectRoleMember}}}
	check(f.s.PutUser(domain.User{ID: 602, LoginName: "other-member"}))
	check(f.s.PutProject(project))
	check(f.s.SetRunnerSharedProjects(bound.RunnerID, f.user.ID, []string{project.ID}))
	role := domain.AgentDefinition{ID: "windows-review", Version: 1, ProjectID: project.ID, Name: "Review", ExecutionRunnerID: bound.RunnerID, ExecutorID: "codex", Model: "live", Effort: "high", Prompt: windowsTestBrief, WindowsMaterialPath: "材料 A/库存.txt"}
	check(f.s.PutAgent(role))
	check(f.s.PutSandbox(domain.SandboxProfile{ID: "native-read", Name: "Native", Driver: "native", ProjectID: project.ID}))
	wf := domain.WorkflowDefinition{
		ID: "single-node", ProjectID: project.ID, Name: "Single node", Status: "published", SandboxProfileID: "native-read",
		Nodes: []domain.WorkflowNode{{ID: "review", Name: "Review", Type: "agent", AgentID: role.ID, ExecutionRunnerID: bound.RunnerID, MaxAttempts: 1, OnFailure: "fail"}},
	}
	check(f.s.PutWorkflow(wf))
	wf, _ = f.s.Workflow(wf.ID)
	return f, wf, map[string]string{"Authorization": "Bearer " + bound.SessionToken}
}

// Exercise the real workflow defaults, frozen run, dispatch, queue and HTTP
// lease. No daemon is running. Stop the synthetic task before Start.
func claimWindowsTestRun(t *testing.T, f cvBHTTPFixture, wf domain.WorkflowDefinition, headers map[string]string, worker bool) (domain.Run, domain.RunnerTask) {
	t.Helper()
	f.e.ConfigureExecution("test", "test", 30*time.Second, !worker)
	request := map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID, "materialSHA256": strings.Repeat("a", 64)}
	pre := cvBRequest(t, f, http.MethodPost, "/api/runs/preflight", request, true)
	var check engine.SOPRunPreflight
	if pre.Code != http.StatusOK || json.Unmarshal(pre.Body.Bytes(), &check) != nil || check.Blocker != "" || check.WindowsCodex == nil {
		t.Fatalf("preflight %d %s", pre.Code, pre.Body.String())
	}
	delete(request, "materialSHA256")
	request["windowsCodex"] = check.WindowsCodex
	created := cvBRequest(t, f, http.MethodPost, "/api/runs", request, true)
	var run domain.Run
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &run) != nil || run.ID == "" {
		t.Fatalf("start %d %s", created.Code, created.Body.String())
	}
	if worker {
		f.e.ConfigureExecution("worker", "test", 30*time.Second, true)
		f.e.ResumeInterruptedRuns()
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.e.Drain(ctx); err != nil {
			t.Error(err)
		}
	})
	machine := wf.Nodes[0].ExecutionRunnerID
	for deadline := time.Now().Add(5 * time.Second); ; {
		available, err := f.s.RunnerTaskAvailable(machine, []string{"codex"})
		if err != nil {
			t.Fatal(err)
		}
		if available {
			break
		}
		current, _ := f.s.Run(run.ID)
		if domain.TerminalRunStatus(current.Status) || time.Now().After(deadline) {
			t.Fatalf("dispatch %s, node %+v", current.Status, current.Nodes["review"])
		}
		time.Sleep(20 * time.Millisecond)
	}
	claim := requestWithHeaders(t, f.h, http.MethodPost, "/api/runners/tasks/claim", map[string]any{
		"capacity": 1, "availableRuntimes": []string{"codex"}, "noWait": true,
	}, headers)
	var result struct{ Task domain.RunnerTask }
	if claim.Code != http.StatusOK || json.Unmarshal(claim.Body.Bytes(), &result) != nil || result.Task.LeaseOwner != machine || result.Task.RunID != run.ID {
		t.Fatalf("claim status %d", claim.Code)
	}
	runner, _ := f.s.Runner(machine)
	if err := runner.CheckWindowsCodexDispatch(result.Task); err != nil {
		t.Fatal(err)
	}
	if result.Task.Prompt != windowsTestBrief || *result.Task.Invocation.WindowsCodex != *check.WindowsCodex {
		t.Fatal("unexpected prompt or selection changed after preflight")
	}
	return run, result.Task
}

func TestWindowsCodexManualDispatch(t *testing.T) {
	f, wf, headers := windowsCodexFixture(t, true)
	run, task := claimWindowsTestRun(t, f, wf, headers, false)
	runner, _ := f.s.Runner(task.RunnerID)
	checkWindowsCodexQueue(t, f, runner, task, headers)
	if err := f.s.CompleteRunnerTask(task.ID, task.RunnerID, domain.RunnerTaskFailed, nil, "", "synthetic stop", nil, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	stopped := waitRunStatus(t, f.s, run.ID, "failed")
	member := f
	member.user, _ = f.s.User(602)
	for _, action := range []string{"retry", "resume"} {
		rec := cvBRequest(t, member, http.MethodPost, "/api/runs/"+run.ID+"/"+action, map[string]string{"nodeId": "review"}, true)
		if rec.Code != http.StatusConflict {
			t.Errorf("member %s status %d", action, rec.Code)
		}
	}
	current, _ := f.s.RunState(run.ID)
	if current.Status != stopped.Status || current.Nodes["review"].Attempt != stopped.Nodes["review"].Attempt {
		t.Fatal("another project member reactivated the owner's Windows run")
	}
}

func checkWindowsCodexQueue(t *testing.T, f cvBHTTPFixture, runner domain.Runner, task domain.RunnerTask, headers map[string]string) {
	t.Helper()
	task.Status, task.LeaseOwner, task.LeaseUntil, task.Attempt = domain.RunnerTaskQueued, "", nil, 0
	task.ID = "stale-model"
	if err := f.s.PutRunnerTask(task); err != nil {
		t.Fatal(err)
	}
	if available, err := f.s.RunnerTaskAvailable(runner.ID, []string{"codex"}); err != nil || available {
		t.Fatalf("busy machine offered another task, err=%v", err)
	}
	if _, granted, err := f.s.ClaimRunnerTask(runner.ID, []string{"codex"}, time.Now(), time.Minute); err != nil || granted {
		t.Fatalf("duplicate claim, err=%v", err)
	}
	assertFailed := func() {
		t.Helper()
		record, ok := f.s.RunnerTask(task.ID)
		if !ok || record.Status != domain.RunnerTaskFailed || record.Error == "" || record.LeaseOwner != "" || record.StartedAt != nil || record.Attempt != 0 || record.CompletedAt == nil {
			t.Fatalf("task %s not settled before lease, status %s", task.ID, record.Status)
		}
	}
	if err := f.s.SetRunnerLoginModels(runner.ID, f.user.ID, "codex", nil); err != nil {
		t.Fatal(err)
	}
	assertFailed()
	if err := f.s.SetRunnerLoginModels(runner.ID, f.user.ID, "codex", runner.LoginModels["codex"]); err != nil {
		t.Fatal(err)
	}
	assertFailed()
	task.ID = "stale-capability"
	if err := f.s.PutRunnerTask(task); err != nil {
		t.Fatal(err)
	}
	heartbeat := func(runtimes []domain.RunnerRuntime) {
		t.Helper()
		rec := requestWithHeaders(t, f.h, http.MethodPost, "/api/runners/heartbeat", domain.RunnerHeartbeat{Version: runner.RunnerVersion, Runtimes: runtimes}, headers)
		if rec.Code != http.StatusOK {
			t.Fatalf("heartbeat status %d", rec.Code)
		}
	}
	heartbeat(nil)
	if current, _ := f.s.Runner(runner.ID); current.Status != domain.RunnerStatusOnline || current.WindowsCodexReady() {
		t.Fatal("machine must remain connected without a verified runtime")
	}
	assertFailed()
	heartbeat([]domain.RunnerRuntime{windowsTestCatalog().Runtime("codex.exe")})
	assertFailed()
	// Changing a task after preflight must not enable the generic CLI path.
	for name, mutate := range map[string]func(*domain.RunnerInvocation){
		"identity": func(i *domain.RunnerInvocation) {
			selection := *i.WindowsCodex
			selection.Identity.AccountAlias = "333333333333333333333333"
			i.WindowsCodex = &selection
		},
		"model":     func(i *domain.RunnerInvocation) { i.Executor.Model = "default" },
		"args":      func(i *domain.RunnerInvocation) { i.Executor.Args = []string{"--help"} },
		"hook":      func(i *domain.RunnerInvocation) { i.Agent.Hooks = []domain.AgentHook{{ID: "a"}} },
		"rules":     func(i *domain.RunnerInvocation) { i.Agent.Rules = []string{"a"} },
		"skills":    func(i *domain.RunnerInvocation) { i.Agent.Skills = []string{"a"} },
		"mcp":       func(i *domain.RunnerInvocation) { i.Agent.MCPServers = []string{"a"} },
		"platform":  func(i *domain.RunnerInvocation) { i.Agent.PlatformMCP = true },
		"knowledge": func(i *domain.RunnerInvocation) { i.Agent.KnowledgeBase = true },
		"gate": func(i *domain.RunnerInvocation) {
			i.GateResultPath = ".agentflow/gate-results/other.json"
			i.OutputFiles = []string{i.GateResultPath}
		},
		"resume": func(i *domain.RunnerInvocation) { i.ResumeSessionID = "other" },
	} {
		bad, inv := task, *task.Invocation
		mutate(&inv)
		bad.Invocation, bad.ID = &inv, name
		if err := bad.CheckWindowsCodexTask(runner.ID, runner.Runtimes); err == nil {
			t.Errorf("runner accepted %s", name)
		}
		if err := f.s.PutRunnerTask(bad); err == nil {
			t.Errorf("platform queued %s", name)
		}
	}
}

func TestWindowsCodexUnverified(t *testing.T) {
	f, wf, headers := windowsCodexFixture(t, false)
	f.e.ConfigureExecution("", "", 0, false)
	id := wf.Nodes[0].ExecutionRunnerID
	runner, _ := f.s.Runner(id)
	if runner.OwnerUserID != f.user.ID || runner.WindowsCodexReady() || runner.MaxConcurrency != 1 || runner.RunLimit != 1 ||
		runner.SupportsConversationCLI() || runner.NativeSandboxAvailable || f.s.CanUseRunner(runner, wf.ProjectID, 602) {
		t.Fatal("incorrect Windows ownership, capacity or capability")
	}
	for _, attempt := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPost, "/api/runners/tasks", map[string]any{"runnerId": id, "provider": "terminal", "prompt": "test"}},
		{http.MethodPost, "/api/runners/tasks", map[string]any{"runnerId": id, "provider": "codex", "prompt": "test"}},
		{http.MethodPut, "/api/runners/" + id + "/run-limit", map[string]any{"runLimit": 2}},
		{http.MethodPut, "/api/runners/runtimes", map[string]any{"runnerId": id, "provider": "codex", "status": "online"}},
		{http.MethodPost, "/api/runs", map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID, "input": "local fixture"}},
	} {
		resp := cvBRequest(t, f, attempt.method, attempt.path, attempt.body, true)
		if resp.Code != http.StatusConflict {
			t.Errorf("expected conflict for %s, got %d", attempt.path, resp.Code)
		}
	}
	if len(f.s.RunnerTasks()) != 0 {
		t.Fatal("unsupported direct request queued a task")
	}
	for _, providers := range [][]string{{"terminal"}, {"codex"}} {
		rec := requestWithHeaders(t, f.h, http.MethodPost, "/api/runners/tasks/claim", map[string]any{"capacity": 1, "availableRuntimes": providers, "noWait": true}, headers)
		if rec.Code != http.StatusConflict {
			t.Errorf("unverified claim %d", rec.Code)
		}
	}
	if err := f.s.PutRunnerTask(domain.RunnerTask{ID: "unassigned", Provider: "codex"}); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := f.s.ClaimRunnerTask(id, []string{"codex"}, time.Now(), time.Minute); err != nil || claimed {
		t.Fatal("Windows received automatic work")
	}
	if task, claimed, err := f.s.ClaimRunnerTask("linux", []string{"codex"}, time.Now(), time.Minute); err != nil || !claimed || task.ID != "unassigned" {
		t.Fatal("generic work did not reach the original queue")
	}
	for _, bad := range []domain.RunnerHeartbeat{
		{Version: "0.13.9", Runtimes: []domain.RunnerRuntime{windowsTestCatalog().Runtime("codex.exe")}},
		{Version: domain.RunnerVersionDockerExit},
		{Version: runner.RunnerVersion, NativeSandboxAvailable: true},
		{Version: runner.RunnerVersion, Runtimes: []domain.RunnerRuntime{{Provider: "terminal"}}},
		{Version: runner.RunnerVersion, Runtimes: []domain.RunnerRuntime{{Provider: "codex", Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal, Capabilities: []string{"unknown"}}}},
	} {
		rec := requestWithHeaders(t, f.h, http.MethodPost, "/api/runners/heartbeat", bad, headers)
		if rec.Code != http.StatusConflict {
			t.Errorf("legacy or unknown capabilities accepted, status %d", rec.Code)
		}
	}
}

func TestWindowsCodexManualNodeOnly(t *testing.T) {
	f, wf, _ := windowsCodexFixture(t, true)
	f.e.ConfigureExecution("", "", 0, false)
	owner := domain.TelemetryContext{ProjectID: wf.ProjectID, ResponsibleUserID: f.user.ID, ManualRunUserID: f.user.ID}
	automatic := owner
	automatic.ManualRunUserID = 0
	if _, err := f.e.PreflightSOPDefinition(t.Context(), wf, nil, automatic); err == nil {
		t.Fatal("accepted a background run")
	}
	if _, err := f.e.StartWithRepositories(t.Context(), wf.ID, "background", nil, automatic); err == nil {
		t.Fatal("started a background run")
	}
	wf.Nodes[0] = domain.WorkflowNode{ID: "script", Name: "Script", Type: "script", Script: "unsupported", ScriptLanguage: "shell", ExecutionRunnerID: wf.Nodes[0].ExecutionRunnerID}
	if _, err := f.e.PreflightSOPDefinition(t.Context(), wf, nil, owner); err == nil {
		t.Fatal("preflight accepted a shell script")
	}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	rec := cvBRequest(t, f, http.MethodPost, "/api/runs", map[string]string{"workflowId": wf.ID, "projectId": wf.ProjectID}, true)
	if rec.Code != http.StatusConflict || len(f.s.RunnerTasks()) != 0 {
		t.Fatalf("script status %d, expected conflict and no task", rec.Code)
	}
}
