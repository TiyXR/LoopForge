package engine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// These fixtures start at the RunnerTask boundary. CLI event parsing, Gate
// creation and the account probe are tested by the runtime package.
const designTestRule = "aaaaaaaaaabbbbbbbbbbccccccccccdddddddddd"
const designTestGoal = `"requirementId":"R","revision":3,"repository":"app","baselineSha":"1111111111222222222233333333334444444444","service":"reports","goal":"read tabular data","ruleVersion":"` + designTestRule + `","acceptanceIds":["A"]`
const designTestScope = `"allowedFiles":["core/reader.go"],"dependencies":[],"removeDependencies":[]`
const designTestRequirement = `{` + designTestGoal + `,"role":"requirements","roleVersion":2,"summary":"ready","nonGoals":[],"materials":[],"exclusions":[],"superseded":[],"relatedTasks":[],"openQuestions":[],"criteria":[{"id":"A","expected":"table"}]}`
const designTestOutput = `{` + designTestGoal + `,` + designTestScope + `,"role":"design","roleVersion":3,"summary":"ready","decision":"implement","coverage":"partial","alternatives":["standard library"],"rationale":"missing adapter","scope":"reader","searchQueries":["csv parser"],"sources":[{"url":"https://example.org/csv#api","version":"1","license":"MIT","maintenance":"active","compatibility":"Go","cost":"none","findings":"reads CSV"}],"removals":[],"preserve":["header"],"verification":["read and reject"],"riskAndRollback":"revert","exceptionIds":[]}`

type windowsDesignCase struct {
	domain.WindowsDesignFacts
	dev domain.RunnerTask
}

func designCase(t *testing.T, requirement, design string) *windowsDesignCase {
	return designCaseWithConfig(t, requirement, design, "")
}
func designCaseWithConfig(t *testing.T, requirement, design, config string) *windowsDesignCase {
	t.Helper()
	wf := domain.WorkflowDefinition{ID: "flow", Version: 1, Revision: 7, PublishedRevision: 7, Status: "published", ProjectID: "project", SandboxProfileID: "profile"}
	machine := domain.WindowsCodexSelection{Model: "gpt-6.3-astra", Effort: "high", RunnerVersion: domain.RunnerVersionWindowsRoles, ProjectID: wf.ProjectID, WorkflowID: wf.ID, WorkflowRevision: wf.Revision, OwnerUserID: 42, RunnerID: "runner",
		Identity: domain.WindowsCodexIdentity{AccountAlias: strings.Repeat("1", 24), WorkspaceAlias: strings.Repeat("2", 24)},
		AuthMode: domain.RuntimeAuthLocal, CLIVersion: domain.WindowsCodexVersion, SandboxProfileID: wf.SandboxProfileID}
	f := &windowsDesignCase{}
	f.Run = domain.Run{ID: "run", WorkflowID: wf.ID, Status: "running", Nodes: map[string]*domain.NodeRun{},
		ExecutionContext: domain.TelemetryContext{WindowsCodex: &machine, ProjectID: wf.ProjectID, ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: machine.RunnerID, WorkflowRunnerPinned: true, ResponsibleUserID: machine.OwnerUserID}}
	f.Repository = domain.Repository{ID: "app", ProjectID: wf.ProjectID, DefaultBranch: "main"}
	f.Rules = []domain.RuleDefinition{{ID: "policy", ProjectID: wf.ProjectID, Priority: 100, Content: "common " + designTestRule + "\nconstraints"}}
	f.Agents = map[string]domain.AgentDefinition{}
	for i, name := range []string{"requirement", "design", "change", "review", "test-report"} {
		agent := domain.AgentDefinition{ID: "project-" + name, Version: i + 2, ProjectID: wf.ProjectID, Prompt: name + " " + designTestRule, ExecutorID: "codex",
			Model: machine.Model, Effort: machine.Effort, ExecutionRunnerID: machine.RunnerID, Rules: []string{"policy"},
			ArtifactOutputs: []domain.ArtifactContract{{Name: name, Path: name + ".json", Required: true, MediaType: "application/json"}}}
		agent.WindowsOutputSchema = repo.TestWindowsOutputSchema(domain.WindowsRoleKey(agent))
		f.Agents[agent.ID] = agent
		node := domain.WorkflowNode{ID: fmt.Sprintf("n%d", i), Name: name, Type: "agent", AgentID: agent.ID, ExecutionRunnerID: machine.RunnerID, MaxAttempts: 1, OnFailure: "fail"}
		wf.Nodes = append(wf.Nodes, node)
		f.Run.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
	}
	wf.Nodes[0].NodePrompt = `{"taskBranch":"codex/reader","ruleId":"policy","ruleSha256":"ebe111ba53d67de7be56fd0e74251e45639ddf189387a62c161e5f4751f93c16",` + designTestGoal + `,` + designTestScope + `}`
	if config != "" {
		wf.Nodes[0].NodePrompt = strings.Replace(wf.Nodes[0].NodePrompt, "{", fmt.Sprintf(`{"configuration":%q,`, config), 1)
	}
	wf.Nodes[1].DefaultTarget = "n3"
	wf.Nodes[3].JoinRule = "none_failed_min_one_success"
	wf.Edges = []domain.WorkflowEdge{
		{Source: "n0", Target: "n1"},
		{ID: "build", Source: "n1", Target: "n2", Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: "design", Pointer: "/decision", Equals: json.RawMessage(`"implement"`)}},
		{ID: "skip", Source: "n1", Target: "n3"},
		{Source: "n2", Target: "n3"},
		{Source: "n3", Target: "n4"},
	}
	f.Workflow, f.Run.WorkflowSnapshot = wf, wf
	var err error
	machine, err = f.FreezeRoleSelection(machine)
	if err != nil {
		t.Fatal(err)
	}
	f.Run.WorkflowSnapshot.Nodes = slices.Clone(wf.Nodes)
	f.Run.WorkflowSnapshot.Edges = slices.Clone(wf.Edges)
	f.Requirements = f.complete(t, 0, requirement)
	f.Design = f.complete(t, 1, design)
	f.dev = f.task(t, 2)
	return f
}

func (f *windowsDesignCase) task(t *testing.T, i int) domain.RunnerTask {
	t.Helper()
	n := f.Workflow.Nodes[i]
	a := f.Agents[n.AgentID]
	s := *f.Run.ExecutionContext.WindowsCodex
	s.NodeID, s.AgentID, s.AgentVersion, s.AgentPromptHash = n.ID, a.ID, a.Version, domain.ContentHash(a.Prompt)
	s.Model, s.Effort, s.GateResultPath = a.Model, a.Effort, gateResultPath(n.ID, 2)
	inv := &domain.RunnerInvocation{RunID: f.Run.ID, NodeID: n.ID, NodeAttempt: 2, InvocationID: "inv-" + n.ID, WindowsCodex: &s, WindowsCandidateSHA: s.BaselineSHA,
		GateResultPath: s.GateResultPath, Agent: a, Assets: domain.AgentAssetBundle{Rules: slices.Clone(f.Rules)},
		Executor: domain.ExecutorDefinition{ID: "codex", Kind: "codex", Protocol: "jsonl", Model: a.Model, Effort: a.Effort}}
	for _, art := range f.Run.Artifacts {
		inv.Inputs = append(inv.Inputs, runnerInputFile(art, artifactInputRelPath(f.Run, art), true))
	}
	task := domain.RunnerTask{ID: "task-" + n.ID, RunID: f.Run.ID, NodeID: n.ID, RunnerID: s.RunnerID, Provider: "codex", Invocation: inv,
		Prompt: f.Workflow.Nodes[0].NodePrompt, Status: domain.RunnerTaskQueued}
	role, err := domain.FreezeWindowsCodexRole(task, domain.WindowsRoleKey(a), designTestRule, a.WindowsOutputSchema)
	if err != nil {
		t.Fatal(err)
	}
	inv.WindowsRole = &role
	return task
}

func (f *windowsDesignCase) complete(t *testing.T, i int, raw string) domain.WindowsRoleEvidence {
	t.Helper()
	task := f.task(t, i)
	inv := task.Invocation
	contract := inv.Agent.ArtifactOutputs[0]
	art := newArtifact(task.RunID, task.NodeID, inv.NodeAttempt, contract.Name, contract.Path, contract.MediaType, []byte(raw))
	f.Run.Artifacts = append(f.Run.Artifacts, art)
	n := f.Run.Nodes[task.NodeID]
	n.Status, n.Attempt, n.GateResult = "succeeded", inv.NodeAttempt, &domain.GateResult{Decision: "pass", Reason: "ready"}
	now := time.Now().UTC()
	task.Status, task.Result, task.ExitCode, task.StartedAt, task.CompletedAt, task.Attempt = domain.RunnerTaskSuccess, "ready", new(int), &now, &now, 1
	task.Outputs = &domain.RunnerTaskOutputs{Files: map[string]string{art.Path: raw, inv.GateResultPath: `{"decision":"pass","reason":"ready"}`}, FreshOutputFiles: []string{art.Path}}
	role := inv.WindowsRole
	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	attrs := map[string]any{"role": role.Key, "roleSHA256": role.SHA256, "schemaSHA256": digest(role.Schema), "artifactSHA256": art.SHA256, "gateDecision": "pass"}
	if i == 1 {
		attrs["webSearch"] = []domain.WindowsCodexSearch{
			{Action: "search", At: now, CallSHA256: digest("call1"), QuerySHA256: []string{digest("csv parser")}},
			{Action: "open_page", At: now, CallSHA256: digest("call2"), SourceSHA256: []string{domain.WindowsCodexSourceSHA256("https://example.org/csv")}},
		}
	}
	event, _ := json.Marshal(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.completed", Phase: "finish", Attributes: attrs})
	var events []domain.RunnerTaskEvent
	for _, stage := range []string{"isolation", "codex"} {
		for _, p := range []struct{ name, phase string }{{"process.started", "start"}, {"process.finished", "finish"}} {
			raw, _ := json.Marshal(domain.TelemetryEvent{Name: p.name, Phase: p.phase, Category: "process", Timestamp: now, Attributes: map[string]any{"windowsStage": stage, "pid": len(stage), "exitCode": 0}})
			events = append(events, domain.RunnerTaskEvent{Seq: int64(len(events) + 1), Type: "observation", Data: string(raw)})
		}
	}
	return domain.WindowsRoleEvidence{Task: task, Events: append(events, domain.RunnerTaskEvent{Seq: 5, Type: "observation", Data: string(event)})}
}

func (f *windowsDesignCase) route(t *testing.T) {
	t.Helper()
	node := f.Workflow.Nodes[1]
	decision, err := decideRoute(f.Workflow, node, nil, routingArtifactsForNode(f.Run, node.ID))
	if err != nil {
		t.Fatal(err)
	}
	f.Run.Nodes[node.ID].RouteDecision = decision
	propagateSkipped(f.Workflow, &f.Run)
}

func TestWindowsDesignNativeRouting(t *testing.T) {
	for _, value := range []string{"implement", "reuse", "configure"} {
		t.Run(value, func(t *testing.T) {
			raw := strings.Replace(designTestOutput, `"implement"`, `"`+value+`"`, 1)
			if value != "implement" {
				raw = strings.Replace(raw, `["core/reader.go"]`, "[]", 1)
			}
			config := ""
			if value == "configure" {
				config = "tab"
			}
			f := designCaseWithConfig(t, designTestRequirement, raw, config)
			node := f.Run.Nodes["n1"]
			node.Status = "running"
			artifact := f.Run.Artifacts[1]
			f.Run.Artifacts = f.Run.Artifacts[:1]
			if d, err := f.CheckDesignResult(artifact); err != nil || d.Decision != value {
				t.Fatalf("before route %v: %v", d, err)
			}
			f.Run.Artifacts = append(f.Run.Artifacts, artifact)
			node.Status = "succeeded"
			f.route(t)
			t.Logf("native route %v", node.RouteDecision.SelectedEdges)
			if d, err := f.CheckDesign(); err != nil || d.DesignArtifactID != artifact.ID || d.DesignSHA256 != artifact.SHA256 {
				t.Fatal(d, err)
			}
			dev := f.Run.Nodes["n2"]
			if value == "implement" {
				if ready := readyNodes(f.Workflow, f.Run); len(ready) != 1 || ready[0].ID != "n2" {
					t.Fatal("unexpected developer readiness")
				}
				dev.Attempt, dev.Status = 2, "running"
				if d, err := f.CheckDevelopment(f.dev); err != nil || !slices.Equal(d.AllowedFiles, []string{"core/reader.go"}) {
					t.Fatal(d, err)
				}
				dev.Status = "succeeded"
			} else {
				if dev.Status != "skipped" || dev.Attempt != 0 {
					t.Fatal("developer was not skipped")
				}
				dev.Status, dev.Attempt = "running", 2
				if _, err := f.CheckDevelopment(f.dev); err == nil {
					t.Fatal("manual entry allowed")
				}
				dev.Status, dev.Attempt = "skipped", 0
			}
			if ready := readyNodes(f.Workflow, f.Run); len(ready) != 1 || ready[0].ID != "n3" {
				t.Fatal("review bypassed")
			}
			f.Run.Nodes["n3"].Status = "succeeded"
			if ready := readyNodes(f.Workflow, f.Run); len(ready) != 1 || ready[0].ID != "n4" {
				t.Fatal("test bypassed")
			}
		})
	}
}

func TestWindowsDesignRoleRoundTrip(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	f.route(t)
	f.Run.Nodes["n2"].Status, f.Run.Nodes["n2"].Attempt = "running", 2
	encoded, err := json.Marshal(f.dev)
	if err != nil {
		t.Fatal(err)
	}
	var dev domain.RunnerTask
	if err := json.Unmarshal(encoded, &dev); err != nil {
		t.Fatal(err)
	}
	if _, err := f.CheckDevelopment(dev); err != nil {
		t.Fatal(err)
	}
	inv := dev.Invocation
	dev.Attempt++ // A delivery count is not a new node attempt.
	if err := inv.WindowsRole.Check(dev); err != nil {
		t.Fatal(err)
	}
	inv.NodeAttempt++
	if inv.WindowsRole.Check(dev) == nil {
		t.Fatal("node attempt was not frozen")
	}
	inv.NodeAttempt--
	inv.Inputs[1].ArtifactID = "different-attempt"
	if inv.WindowsRole.Check(dev) == nil {
		t.Fatal("artifact ID was not frozen")
	}
}

func TestWindowsDesignConfigurationScope(t *testing.T) {
	for _, c := range []struct {
		decision, config string
		files            bool
	}{{"configure", "", false}, {"reuse", "tab", false}, {"configure", "tab", true}} {
		raw := strings.Replace(designTestOutput, `"implement"`, `"`+c.decision+`"`, 1)
		if !c.files {
			raw = strings.Replace(raw, `["core/reader.go"]`, "[]", 1)
		}
		f := designCaseWithConfig(t, designTestRequirement, raw, c.config)
		f.Run.Nodes["n1"].Status = "running"
		if _, err := f.CheckDesignResult(f.Run.Artifacts[1]); err == nil {
			t.Fatal("accepted inconsistent configuration before routing")
		}
	}
}
