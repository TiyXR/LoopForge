package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
)

// The API owns the run but no worker starts. Only the machine inventory and
// example contracts are synthetic. Exercise the normal private catalog API.
func windowsRolesFixture(t *testing.T) (cvBHTTPFixture, domain.WorkflowDefinition, map[string]string) {
	t.Helper()
	f, single, headers := windowsCodexVersionFixture(t, domain.RunnerVersionWindowsRoles, false)
	f.e.ConfigureExecution("control", "control", time.Minute, false)
	runner := single.Nodes[0].ExecutionRunnerID
	catalog := windowsTestCatalog()
	catalog.Models = append(catalog.Models, domain.CLIModel{ID: "gpt-6.3-astra", DiscoveredReasoningEfforts: &[]string{"high"}})
	if err := f.s.BeginWindowsCatalogProbe(runner, f.user.ID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.FinishWindowsCatalogProbe(runner, f.user.ID, "fixture", catalog); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "private-flow", Name: "Roles", ProjectID: single.ProjectID, SandboxProfileID: single.SandboxProfileID, Status: "draft"}
	if err := f.s.PutRepository(domain.Repository{ID: "local-app", ProjectID: wf.ProjectID, Name: "Example", DefaultBranch: "main", CloneURL: "https://example.invalid/unused.git"}); err != nil {
		t.Fatal(err)
	}
	const version = "aaaabbbbccccddddeeeeffff0000111122223333"
	rule := domain.RuleDefinition{ID: "common", ProjectID: wf.ProjectID, Name: "Common", Content: "rule " + version + "\nconstraints", Priority: 100}
	if res := cvBRequest(t, f, "PUT", "/api/rules", rule, true); res.Code != 200 {
		t.Fatalf("save rule: %d %s", res.Code, res.Body.String())
	}
	for i, name := range []string{"requirement", "design", "change", "review", "test-report"} {
		a := domain.AgentDefinition{ID: "private-" + name, Name: name, Version: i + 1, ProjectID: wf.ProjectID,
			ExecutionRunnerID: runner, ExecutorID: "codex", Model: "gpt-6.3-astra", Effort: "high", Prompt: name + " " + version, Rules: []string{rule.ID},
			ArtifactOutputs: []domain.ArtifactContract{{Name: name, Path: name + ".json", MediaType: "application/json", Required: true}}}
		a.WindowsOutputSchema = repo.TestWindowsOutputSchema(domain.WindowsRoleKey(a))
		if res := cvBRequest(t, f, "PUT", "/api/agents", a, true); res.Code != 200 {
			t.Fatalf("save %s: %d %s", name, res.Code, res.Body.String())
		}
		var stored domain.AgentDefinition
		res := cvBRequest(t, f, "GET", "/api/agents/"+a.ID, nil, true)
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &stored) != nil || stored.WindowsOutputSchema != a.WindowsOutputSchema ||
			stored.Version != a.Version || stored.ID != a.ID || stored.ProjectID != wf.ProjectID || stored.Shared {
			t.Fatalf("role did not round trip: %s", a.ID)
		}
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: "step-" + name, Name: name, Type: "agent", AgentID: a.ID, ExecutionRunnerID: runner, MaxAttempts: 1, OnFailure: "fail"})
	}
	wf.Nodes[0].NodePrompt = fmt.Sprintf(`{"ruleId":"common","ruleSha256":"%x","ruleVersion":"%s","requirementId":"R","revision":2,"repository":"local-app","baselineSha":"1111111111222222222233333333334444444444","taskBranch":"codex/reader","configuration":"delimiter=;","service":"reader","goal":"read","acceptanceIds":["A"],"allowedFiles":["reader.go"],"dependencies":[],"removeDependencies":[]}`, sha256.Sum256([]byte(rule.Content)), version)
	wf.Nodes[1].DefaultTarget = "step-review"
	wf.Nodes[3].JoinRule = "none_failed_min_one_success"
	wf.Edges = []domain.WorkflowEdge{
		{Source: "step-requirement", Target: "step-design"},
		{Source: "step-design", Target: "step-change", ID: "implement", Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: "design", Pointer: "/decision", Equals: json.RawMessage(`"implement"`)}},
		{Source: "step-design", Target: "step-review", ID: "reuse"},
		{Source: "step-change", Target: "step-review"},
		{Source: "step-review", Target: "step-test-report"},
	}
	// The requirements node need not be first on the canvas.
	wf.Nodes[0], wf.Nodes[4] = wf.Nodes[4], wf.Nodes[0]
	if res := cvBRequest(t, f, "PUT", "/api/workflows", wf, true); res.Code != 200 {
		t.Fatalf("save workflow: %d %s", res.Code, res.Body.String())
	}
	res := cvBRequest(t, f, "POST", "/api/workflows/"+wf.ID+"/publish", nil, true)
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &wf) != nil || wf.PublishedRevision < 1 {
		t.Fatalf("publish workflow: %d %s", res.Code, res.Body.String())
	}
	return f, wf, headers
}

func windowsRolePreflight(t *testing.T, f cvBHTTPFixture, wf domain.WorkflowDefinition) domain.WindowsCodexSelection {
	t.Helper()
	req := map[string]string{"projectId": wf.ProjectID, "workflowId": wf.ID, "repositoryId": ""}
	res := cvBRequest(t, f, "POST", "/api/runs/preflight", req, true)
	var out engine.SOPRunPreflight
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &out) != nil || out.Blocker != "" || out.WindowsCodex == nil ||
		len(out.Repositories) != 0 || len(out.Executors) != 1 || out.Executors[0].CredentialSource != domain.RuntimeAuthLocal {
		t.Fatalf("preflight: %d %s", res.Code, res.Body.String())
	}
	return *out.WindowsCodex
}

func TestWindowsRevisionCancelOwner(t *testing.T) {
	f, wf, _ := windowsRolesFixture(t)
	s := windowsRolePreflight(t, f, wf)
	wf.Nodes[4].NodePrompt = strings.Replace(wf.Nodes[4].NodePrompt, "{", `{"focus":{"version":1,"nonGoals":["N"],"stopWhen":["S"],"supersedes":[],"references":[]},`, 1)
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	wf, err := f.s.PublishWorkflow(wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.RequirementID, s.RequirementRevision, s.WorkflowRevision = "R", 2, wf.Revision
	run := domain.Run{ID: "cancel-focus", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running",
		ExecutionContext: domain.TelemetryContext{ProjectID: wf.ProjectID, ResponsibleUserID: f.user.ID, ExecutionRunnerID: s.RunnerID, WindowsCodex: &s}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	run, _ = f.s.RunState(run.ID)
	url := "/api/runs/" + run.ID + "/cancel"
	request := func(rev int) domain.HumanDecision {
		return domain.HumanDecision{Expected: &domain.NodeDecisionExpectation{Revision: rev}}
	}
	member := f
	member.user, _ = f.s.User(602)
	for _, tc := range []struct {
		caller cvBHTTPFixture
		input  any
	}{{f, nil}, {member, request(run.Revision)}, {f, request(run.Revision + 1)}} {
		res := cvBRequest(t, tc.caller, "POST", url, tc.input, true)
		if res.Code != http.StatusConflict && res.Code != http.StatusForbidden {
			t.Fatalf("unexpected cancel response %d", res.Code)
		}
	}
	if cur, _ := f.s.RunState(run.ID); cur.Revision != run.Revision || cur.CancelRequested || cur.Status != "running" {
		t.Fatal("refusal changed run")
	}
	for _, want := range []int{http.StatusOK, http.StatusConflict} {
		if res := cvBRequest(t, f, "POST", url, request(run.Revision), true); res.Code != want {
			t.Fatalf("owner cancel returned %d, want %d", res.Code, want)
		}
	}
}

func TestWindowsRolesManualStart(t *testing.T) {
	f, wf, _ := windowsRolesFixture(t)
	s := windowsRolePreflight(t, f, wf)
	if s.RunnerVersion != domain.RunnerVersionWindowsRoles || s.NodeID != "step-requirement" || s.AgentID != "private-requirement" ||
		s.AgentVersion != 1 || s.GateResultPath != ".agentflow/gate-results/step-requirement/attempt-1.json" ||
		s.WorkflowRevision != wf.PublishedRevision || s.RepositoryID != "local-app" || s.TaskBranch != "codex/reader" ||
		s.Service != "reader" || s.BaselineSHA != "1111111111222222222233333333334444444444" ||
		s.MaterialPath != "" || s.MaterialSHA256 != "" || len(s.RoleSetSHA256) != 64 || s.Model != "gpt-6.3-astra" || s.Effort != "high" {
		t.Fatal("incomplete or unbound role selection")
	}
	for i, key := range []string{"requirements", "design", "development", "review", "test"} {
		entry := s.Roles[i]
		if entry.Key != key || entry.AgentVersion != i+1 || entry.AgentID == "" || entry.NodeID == "" {
			t.Fatalf("role summary %d: %+v", i, entry)
		}
	}
	if s != windowsRolePreflight(t, f, wf) {
		t.Fatal("unstable preflight")
	}
	req := map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID, "windowsCodex": s}
	res := cvBRequest(t, f, "POST", "/api/runs", req, true)
	var run domain.Run
	if res.Code != http.StatusCreated || json.Unmarshal(res.Body.Bytes(), &run) != nil || run.ID == "" {
		t.Fatalf("start: %d %s", res.Code, res.Body.String())
	}
	stored, ok := f.s.RunState(run.ID)
	if !ok || stored.ExecutionContext.WindowsCodex == nil || *stored.ExecutionContext.WindowsCodex != s ||
		stored.Repository != (domain.RepositoryContext{}) || len(stored.Repositories)+len(stored.WorkflowSnapshot.ExecutorDefaults)+len(f.s.RunnerTasks()) != 0 {
		t.Fatal("unexpected checkout, fallback, task or selection change")
	}
	facts, err := f.s.WindowsDesignFacts(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if actual, err := facts.FreezeRoleSelection(s); err != nil || actual != s {
		t.Fatalf("catalog and run disagree: %v", err)
	}
}

func TestWindowsRolesStartRefusals(t *testing.T) {
	f, wf, _ := windowsRolesFixture(t)
	s := windowsRolePreflight(t, f, wf)
	req := map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID}
	reject := func(name string, caller cvBHTTPFixture) {
		t.Helper()
		res := cvBRequest(t, caller, "POST", "/api/runs", req, true)
		if res.Code != http.StatusConflict && res.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, res.Code, res.Body.String())
		}
	}
	reject("no confirmed selection", f)
	if rec := cvBRequest(t, f, "POST", "/api/runners/tasks", map[string]any{"runnerId": s.RunnerID, "provider": "codex", "prompt": "manual"}, true); rec.Code != http.StatusConflict {
		t.Fatalf("raw runner call: %d", rec.Code)
	}
	for name, change := range map[string]func(*domain.WindowsCodexSelection){
		"original protocol": func(v *domain.WindowsCodexSelection) { v.RunnerVersion = domain.RunnerVersionWindowsCodex },
		"material": func(v *domain.WindowsCodexSelection) {
			v.MaterialPath = "inputs/review.txt"
			v.MaterialSHA256 = strings.Repeat("a", 64)
		},
		"missing digest": func(v *domain.WindowsCodexSelection) { v.RoleSetSHA256 = "" },
		"later role":     func(v *domain.WindowsCodexSelection) { v.Roles[4].AgentVersion++ },
		"alias":          func(v *domain.WindowsCodexSelection) { v.Identity.AccountAlias = strings.Repeat("c", 24) },
		"default branch": func(v *domain.WindowsCodexSelection) { v.TaskBranch = "main" },
		"repository":     func(v *domain.WindowsCodexSelection) { v.RepositoryID = "other" },
		"project":        func(v *domain.WindowsCodexSelection) { v.ProjectID = "other" },
	} {
		choice := s
		change(&choice)
		req["windowsCodex"] = choice
		reject(name, f)
	}
	req["windowsCodex"] = s
	if _, err := f.e.StartWithRepositories(t.Context(), wf.ID, "", nil, domain.TelemetryContext{ProjectID: wf.ProjectID, ResponsibleUserID: f.user.ID, WindowsCodex: &s}); err == nil {
		t.Fatal("a background dispatch used the owner's selection")
	}
	source, _ := f.s.Repository(s.RepositoryID)
	changed := source
	changed.CloneURL = "https://example.invalid/different.git"
	if err := f.s.PutRepository(changed); err != nil {
		t.Fatal(err)
	}
	reject("repository retargeted", f)
	if err := f.s.PutRepository(source); err != nil {
		t.Fatal(err)
	}
	if windowsRolePreflight(t, f, wf) != s {
		t.Fatal("registration restoration changed selection")
	}
	member := f
	member.user, _ = f.s.User(602)
	reject("other member", member)
	for key, value := range map[string]string{"input": "extra", "repositoryId": "local-app"} {
		req[key] = value
		reject(key, f)
		delete(req, key)
	}
	a, _ := f.s.Agent(s.Roles[3].AgentID)
	for name, change := range map[string]func(*domain.AgentDefinition){
		"missing schema":         func(v *domain.AgentDefinition) { v.WindowsOutputSchema = "" },
		"changed schema":         func(v *domain.AgentDefinition) { v.WindowsOutputSchema += " " },
		"same-version prompt":    func(v *domain.AgentDefinition) { v.Prompt += " edited" },
		"another verified model": func(v *domain.AgentDefinition) { v.Model = "live" },
		"removed binding":        func(v *domain.AgentDefinition) { v.ExecutionRunnerID = "" },
	} {
		edited := a
		change(&edited)
		if err := f.s.PutAgent(edited); err != nil {
			t.Fatal(err)
		}
		reject(name, f)
	}
	if err := f.s.PutAgent(a); err != nil {
		t.Fatal(err)
	}
	rule, _ := f.s.Rule("common")
	rule.Priority++
	if err := f.s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	reject("priority", f)
	if fresh := windowsRolePreflight(t, f, wf); fresh.RoleSetSHA256 == s.RoleSetSHA256 {
		t.Fatal("priority not frozen")
	}
	rule.Content += " changed"
	if err := f.s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	reject("rule body", f)
	if len(f.s.RunnerTasks()) != 0 {
		t.Fatal("unexpected tasks")
	}
}

func TestWindowsRolesPreflightRefusals(t *testing.T) {
	f, wf, _ := windowsRolesFixture(t)
	s := windowsRolePreflight(t, f, wf)
	req := map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID}
	blocked := func(name string) {
		t.Helper()
		res := cvBRequest(t, f, "POST", "/api/runs/preflight", req, true)
		var out engine.SOPRunPreflight
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &out) != nil || out.Blocker == "" || out.WindowsCodex != nil {
			t.Fatalf("%s: expected blocker, got %d %s", name, res.Code, res.Body.String())
		}
	}
	for key, value := range map[string]any{"materialSHA256": strings.Repeat("b", 64), "draft": wf, "repositoryId": "local-app"} {
		req[key] = value
		blocked(key)
		delete(req, key)
	}
	r, _ := f.s.Repository(s.RepositoryID)
	r.DefaultBranch = "refs/heads/" + s.TaskBranch
	if err := f.s.PutRepository(r); err != nil {
		t.Fatal(err)
	}
	blocked("branch is default")
	r.DefaultBranch = "main"
	if err := f.s.PutRepository(r); err != nil {
		t.Fatal(err)
	}
	a, _ := f.s.Agent(s.Roles[4].AgentID)
	for _, schema := range []string{repo.TestWindowsOutputSchema("review"), `{"type":"object"}`, strings.Replace(a.WindowsOutputSchema, `"additionalProperties":false`, `"additionalProperties":true`, 1)} {
		bad := a
		bad.WindowsOutputSchema = schema
		if res := cvBRequest(t, f, "PUT", "/api/agents", bad, true); res.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid contract: %d", res.Code)
		}
	}
	bad := a
	bad.WindowsOutputSchema = ""
	if err := f.s.PutAgent(bad); err != nil {
		t.Fatal(err)
	}
	blocked("role without schema")
	if err := f.s.PutAgent(a); err != nil {
		t.Fatal(err)
	}
	wf.Nodes[4].NodePrompt = strings.Replace(wf.Nodes[4].NodePrompt, `"revision":2`, `"revision":3`, 1)
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	blocked("unpublished revision")
	if _, err := f.s.PublishWorkflow(wf.ID); err != nil {
		t.Fatal(err)
	}
	req["windowsCodex"] = s
	if res := cvBRequest(t, f, "POST", "/api/runs", req, true); res.Code != http.StatusConflict {
		t.Fatalf("old selection survived republication: %d", res.Code)
	}
	if len(f.s.RunnerTasks()) != 0 {
		t.Fatal("preflight created a task")
	}
}
