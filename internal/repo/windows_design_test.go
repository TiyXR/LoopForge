package repo

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Exercise the real lease, queue, event and artifact stores with a synthetic
// Windows machine. No daemon, account or model is used.
const queueRuleVersion = "1234567890123456789012345678901234567890"
const queueGoal = `"requirementId":"Q","revision":1,"repository":"repo","baselineSha":"2222222222222222222222222222222222222222","service":"reader","goal":"read","acceptanceIds":["A"],"ruleVersion":"` + queueRuleVersion + `"`
const queueScope = `"allowedFiles":["reader.go"],"dependencies":[],"removeDependencies":[]`
const queueRequirements = `{` + queueGoal + `,"role":"requirements","roleVersion":1,"summary":"ready","nonGoals":[],"materials":[],"exclusions":[],"superseded":[],"relatedTasks":[],"openQuestions":[],"criteria":[{"id":"A","expected":"read"}]}`
const queueDesign = `{` + queueGoal + `,` + queueScope + `,"role":"design","roleVersion":1,"summary":"ready","decision":"implement","coverage":"partial","alternatives":["library"],"rationale":"adapter","scope":"reader","searchQueries":["parser"],"sources":[{"url":"https://example.org/parser","version":"1","license":"MIT","maintenance":"active","compatibility":"Go","cost":"free","findings":"parses"}],"removals":[],"preserve":["reader"],"verification":["unit"],"riskAndRollback":"revert","exceptionIds":[]}`

type windowsQueue struct {
	*Store
	t       *testing.T
	run     domain.Run
	machine domain.Runner
	profile domain.SandboxProfile
	rule    domain.RuleDefinition
}

func (q *windowsQueue) check(err error) {
	q.t.Helper()
	if err != nil {
		q.t.Fatal(err)
	}
}

func queueDigest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func newWindowsQueue(t *testing.T) *windowsQueue {
	return newWindowsQueueForVersion(t, domain.RunnerVersionWindowsRoles)
}

func newWindowsQueueForVersion(t *testing.T, version string) *windowsQueue {
	t.Helper()
	q := &windowsQueue{Store: newTestRunner(t), t: t}
	q.check(q.PutProject(domain.Project{ID: "proj", Name: "Example", OwnerID: 1}))
	repository := domain.Repository{ID: "repo", Name: "Example", ProjectID: "proj", DefaultBranch: "main"}
	q.check(q.PutRepository(repository))
	q.profile = domain.SandboxProfile{ID: "box", Name: "Project native", Driver: domain.SandboxDriverNative, ProjectID: "proj"}
	q.check(q.PutSandbox(q.profile))
	c := domain.WindowsCodexCatalog{Identity: domain.WindowsCodexIdentity{AccountAlias: strings.Repeat("2", 24), WorkspaceAlias: strings.Repeat("3", 24)},
		Version: domain.WindowsCodexVersion, Models: []domain.CLIModel{{ID: "gpt-6.3-astra", DiscoveredReasoningEfforts: &[]string{"high"}}}}
	q.check(q.RegisterRunner(domain.Runner{ID: "pc", OwnerUserID: 1, OS: "windows", Arch: "amd64", Status: domain.RunnerStatusOnline,
		RunnerVersion: version, Runtimes: []domain.RunnerRuntime{domain.WindowsCodexCatalog{}.Runtime("codex.exe")}}, false))
	q.check(q.BeginWindowsCatalogProbe("pc", 1, "owner"))
	q.check(q.FinishWindowsCatalogProbe("pc", 1, "owner", c))
	q.check(q.SetRunnerSharedProjects("pc", 1, []string{"proj"}))
	q.machine, _ = q.Runner("pc")
	q.rule = domain.RuleDefinition{ID: "common", ProjectID: "proj", Priority: 10, Content: "policy " + queueRuleVersion + "\nconstraints"}
	q.check(q.PutRule(q.rule))
	wf := domain.WorkflowDefinition{ID: "roles", Name: "Roles", ProjectID: "proj", SandboxProfileID: q.profile.ID, Status: "draft"}
	nodes := make(map[string]*domain.NodeRun)
	agents := make(map[string]domain.AgentDefinition)
	for _, name := range []string{"requirement", "design", "change", "review", "test-report"} {
		a := domain.AgentDefinition{ID: "role-" + name, Name: name, ProjectID: "proj", Version: 1, ExecutionRunnerID: "pc", ExecutorID: "codex",
			Prompt: name + " " + queueRuleVersion, Model: c.Models[0].ID, Effort: "high", Rules: []string{q.rule.ID},
			ArtifactOutputs: []domain.ArtifactContract{{Name: name, Path: name + ".json", Required: true, MediaType: "application/json"}}}
		a.WindowsOutputSchema = TestWindowsOutputSchema(domain.WindowsRoleKey(a))
		q.check(q.PutAgent(a))
		agents[a.ID] = a
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: name, Name: name, Type: "agent", AgentID: a.ID, ExecutionRunnerID: "pc", MaxAttempts: 1, OnFailure: "fail"})
		nodes[name] = &domain.NodeRun{NodeID: name, Status: "pending"}
	}
	wf.Nodes[0].NodePrompt = `{"taskBranch":"codex/reader","ruleId":"common","ruleSha256":"` + queueDigest(q.rule.Content) + `",` + queueGoal + `,` + queueScope + `}`
	wf.Nodes[1].DefaultTarget, wf.Nodes[3].JoinRule = "review", "none_failed_min_one_success"
	wf.Edges = []domain.WorkflowEdge{
		{Source: "requirement", Target: "design"},
		{Source: "design", Target: "change", ID: "develop", Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: "design", Pointer: "/decision", Equals: []byte(`"implement"`)}},
		{Source: "design", Target: "review", ID: "direct"}, {Source: "change", Target: "review"}, {Source: "review", Target: "test-report"}}
	q.check(q.PutWorkflow(wf))
	wf, err := q.PublishWorkflow(wf.ID)
	q.check(err)
	facts := domain.WindowsDesignFacts{Workflow: wf, Agents: agents, Rules: []domain.RuleDefinition{q.rule}, Repository: repository}
	sel, err := facts.FreezeRoleSelection(domain.WindowsCodexSelection{RunnerVersion: q.machine.RunnerVersion, AuthMode: domain.RuntimeAuthLocal,
		Identity: c.Identity, RunnerID: "pc", OwnerUserID: 1, CLIVersion: c.Version})
	q.check(err)
	q.run = domain.Run{ID: "work", WorkflowID: wf.ID, WorkflowSnapshot: wf, Nodes: nodes, Status: "running", ExecutionContext: domain.TelemetryContext{ProjectID: "proj", ResponsibleUserID: 1,
		ExecutionRunnerID: "pc", ExecutionMode: domain.ExecutionModeRunner, WorkflowRunnerPinned: true, WindowsCodex: &sel}}
	q.check(q.PutRun(q.run))
	q.check(q.TryAcquireRunLease(q.run.ID, "engine", 0, time.Minute))
	q.run.Generation = 1
	return q
}

func (q *windowsQueue) next(node string) domain.RunnerTask {
	q.t.Helper()
	n := q.run.Nodes[node]
	n.Status, n.Attempt = "running", n.Attempt+1
	q.check(q.PutRun(q.run))
	a, _ := q.Agent("role-" + node)
	s := *q.run.ExecutionContext.WindowsCodex
	s.NodeID, s.AgentID, s.AgentVersion, s.AgentPromptHash = node, a.ID, a.Version, domain.ContentHash(a.Prompt)
	s.GateResultPath = fmt.Sprintf(".agentflow/gate-results/%s/attempt-%d.json", node, n.Attempt)
	id := fmt.Sprintf("task-%s-%d", node, n.Attempt)
	inv := &domain.RunnerInvocation{NodeAttempt: n.Attempt, RunID: q.run.ID, NodeID: node, InvocationID: "inv-" + id, WindowsCodex: &s, CredentialSource: domain.RuntimeAuthLocal,
		Agent: a, Assets: domain.AgentAssetBundle{Rules: []domain.RuleDefinition{q.rule}}, DisableBrowser: true, ReportOutputs: true, GateResultPath: s.GateResultPath,
		Executor: domain.ExecutorDefinition{ID: "codex", Kind: "codex", Protocol: "jsonl", Model: s.Model, Effort: s.Effort}, OutputFiles: []string{a.ArtifactOutputs[0].Path, s.GateResultPath}}
	inv.WindowsCandidateSHA = s.BaselineSHA
	for _, art := range q.run.Artifacts {
		if art.Name == "change" {
			inv.WindowsCandidateSHA = queueCandidate
		}
		if node == "test-report" && (art.Name == "review" || art.Name == "change") {
			continue
		}
		if art.NodeID != node && art.Attempt == q.run.Nodes[art.NodeID].Attempt {
			inv.Inputs = append(inv.Inputs, domain.RunnerInputFile{ArtifactID: art.ID, SHA256: art.SHA256, Path: ".agentflow/inputs/" + art.NodeID + "/" + art.Path})
		}
	}
	task := domain.RunnerTask{ID: id, RunID: q.run.ID, NodeID: node, RunnerID: "pc", Provider: "codex", Status: domain.RunnerTaskQueued, MaxAttempts: 1,
		Sandbox: &domain.RunnerSandboxSpec{Profile: q.profile}, Workspace: domain.WindowsRoleWorkspace(q.run.ID, node, n.Attempt), Invocation: inv, Prompt: q.run.WorkflowSnapshot.Nodes[0].NodePrompt}
	q.freeze(task)
	return task
}

func (q *windowsQueue) freeze(task domain.RunnerTask) {
	role, err := domain.FreezeWindowsCodexRole(task, domain.WindowsRoleKey(task.Invocation.Agent), queueRuleVersion, task.Invocation.Agent.WindowsOutputSchema)
	q.check(err)
	task.Invocation.WindowsRole = &role
}

func (q *windowsQueue) enqueue(task domain.RunnerTask) error {
	return q.QueueRunnerTaskAtLease(task, "engine", q.run.Generation)
}

func (q *windowsQueue) claim(id string) {
	q.t.Helper()
	got, ok, err := q.ClaimRunnerTask("pc", []string{"codex"}, time.Now().UTC(), time.Minute)
	q.check(err)
	if !ok || got.ID != id || got.LeaseOwner != "pc" || got.Attempt != 1 {
		failed, _ := q.RunnerTask(id)
		q.t.Fatalf("claim %s: got %s, status=%s error=%s", id, got.ID, failed.Status, failed.Error)
	}
}

func (q *windowsQueue) complete(node, body string) {
	q.t.Helper()
	task := q.next(node)
	q.check(q.enqueue(task))
	q.claim(task.ID)
	now := time.Now().UTC()
	q.check(q.StartRunnerTask(task.ID, "pc", now))
	inv := task.Invocation
	art := domain.Artifact{ID: "art-" + task.ID, RunID: task.RunID, NodeID: node, Attempt: inv.NodeAttempt, Name: node, Path: node + ".json", MediaType: "application/json",
		Content: body, Size: int64(len(body)), SHA256: queueDigest(body)}
	var events []domain.RunnerTaskEvent
	emit := func(category, name, phase string, attrs map[string]any) {
		ev := domain.TelemetryEvent{RunID: task.RunID, NodeID: node, Timestamp: now, Category: category, Name: name, Phase: phase, Attributes: attrs}
		events = append(events, domain.RunnerTaskEvent{Seq: int64(len(events) + 1), Type: "observation", Data: string(mustJSON(ev)), Ts: now})
	}
	stages := []string{"isolation", "codex"}
	if node == "test-report" {
		stages = []string{"isolation", "test", "codex"}
	}
	for i, stage := range stages {
		emit("process", "process.started", "start", map[string]any{"windowsStage": stage, "pid": i + 21})
		finish := map[string]any{"windowsStage": stage, "pid": i + 21, "exitCode": 0}
		if stage == "test" {
			finish["testSHA256"] = queueDigest(queueStdout)
		}
		emit("process", "process.finished", "finish", finish)
	}
	role := inv.WindowsRole
	attrs := map[string]any{"role": role.Key, "roleSHA256": role.SHA256, "schemaSHA256": queueDigest(role.Schema), "artifactSHA256": art.SHA256, "gateDecision": "pass"}
	if node == "design" {
		attrs["webSearch"] = []domain.WindowsCodexSearch{
			{Action: "search", At: now, CallSHA256: queueDigest("query"), QuerySHA256: []string{queueDigest("parser")}},
			{Action: "open_page", At: now, CallSHA256: queueDigest("open"), SourceSHA256: []string{domain.WindowsCodexSourceSHA256("https://example.org/parser")}}}
	}
	emit("lifecycle", "agent.completed", "finish", attrs)
	_, err := q.AppendRunnerTaskEvents(task.ID, events)
	q.check(err)
	gate := &domain.GateResult{Decision: "pass", Reason: "ready"}
	outputs := &domain.RunnerTaskOutputs{Files: map[string]string{art.Path: body, inv.GateResultPath: string(mustJSON(gate))}, FreshOutputFiles: []string{art.Path}}
	switch node {
	case "change":
		outputs.WindowsCandidate = &domain.WindowsCandidate{TaskID: task.ID, Branch: inv.WindowsCodex.TaskBranch, BaselineSHA: inv.WindowsCodex.BaselineSHA, ParentSHA: inv.WindowsCandidateSHA, SHA: queueCandidate, TreeSHA: strings.Repeat("d", 40), Files: []string{"reader.go"}, ArtifactSHA256: art.SHA256}
	case "test-report":
		outputs.WindowsTest = &domain.WindowsTestExecution{TaskID: task.ID, CandidateSHA: inv.WindowsCandidateSHA, ExitCode: new(int), Command: "python -I -S -B test-entry", Stdout: queueStdout, SHA256: queueDigest(queueStdout)}
	}
	q.check(q.CompleteRunnerTask(task.ID, "pc", domain.RunnerTaskSuccess, new(int), "ready", "", nil, outputs, now))
	n := q.run.Nodes[node]
	n.GateResult = gate
	facts, err := q.WindowsDesignFacts(q.run.ID)
	q.check(err)
	facts.Run.Nodes[node].GateResult = gate
	q.check(facts.CheckRoleResult(node, n.Attempt, []domain.Artifact{art}))
	if node == "design" {
		d, err := facts.CheckDesignResult(art)
		q.check(err)
		n.RouteDecision = &domain.RouteDecision{EdgeKeyVersion: 1, SelectedEdges: map[string]bool{"id:develop": d.Decision == "implement"}}
		if d.Decision != "implement" {
			n.RouteDecision.SelectedEdges["id:direct"] = true
		}
	}
	q.run.Artifacts = append(q.run.Artifacts, art)
	n.Status = "succeeded"
	q.check(q.PutRun(q.run))
}

func TestWindowsRoleQueue(t *testing.T) {
	q := newWindowsQueue(t)
	q.complete("requirement", queueRequirements)
	q.complete("design", queueDesign)
	dev := q.next("change")
	q.check(q.enqueue(dev))
	q.claim(dev.ID)
}

func (q *windowsQueue) rejectEnqueue(task domain.RunnerTask) {
	q.t.Helper()
	if err := q.enqueue(task); err == nil {
		q.t.Fatal("invalid task enqueued")
	}
	if _, ok := q.RunnerTask(task.ID); ok {
		q.t.Fatal("invalid dispatch persisted")
	}
}

func (q *windowsQueue) rejectClaim(task domain.RunnerTask) {
	q.t.Helper()
	_, granted, err := q.ClaimRunnerTask("pc", []string{"codex"}, time.Now().UTC(), time.Minute)
	q.check(err)
	got, ok := q.RunnerTask(task.ID)
	if granted || !ok || got.Status != domain.RunnerTaskFailed || got.Error == "" || got.CompletedAt == nil ||
		got.Attempt != 0 || got.StartedAt != nil || got.LeaseOwner != "" || got.LeaseUntil != nil {
		q.t.Fatalf("stale task granted=%t status=%q attempts=%d", granted, got.Status, got.Attempt)
	}
	if err := q.StartRunnerTask(task.ID, "pc", time.Now().UTC()); err != ErrRunnerTaskLeaseLost {
		q.t.Fatalf("start after refusal: %v", err)
	}
}

func TestWindowsRoleQueueRechecks(t *testing.T) {
	for name, change := range map[string]func(*windowsQueue){
		"later-review-role": func(q *windowsQueue) {
			a, _ := q.Agent("role-review")
			a.Prompt += " changed"
			q.check(q.PutAgent(a))
		},
		"later-test-schema": func(q *windowsQueue) {
			a, _ := q.Agent("role-test-report")
			a.WindowsOutputSchema += " "
			q.check(q.PutAgent(a))
		},
		"rule-priority": func(q *windowsQueue) {
			q.rule.Priority++
			q.check(q.PutRule(q.rule))
		},
		"same-id-repository-change": func(q *windowsQueue) {
			r, _ := q.Repository("repo")
			r.CloneURL = "https://example.invalid/other.git"
			q.check(q.PutRepository(r))
		},
		"repository-moved": func(q *windowsQueue) {
			q.check(q.PutProject(domain.Project{ID: "elsewhere", Name: "Elsewhere", OwnerID: 1}))
			r, _ := q.Repository("repo")
			r.ProjectID = "elsewhere"
			q.check(q.PutRepository(r))
		},
		"run-repository-injected": func(q *windowsQueue) {
			q.run.Repository.RepositoryID = "repo"
			q.check(q.PutRun(q.run))
		},
		"legacy-unfrozen-selection": func(q *windowsQueue) {
			q.run.ExecutionContext.WindowsCodex.RoleSetSHA256 = ""
			q.check(q.PutRun(q.run))
		},
		"shared-sandbox": func(q *windowsQueue) {
			q.profile.Shared = true
			q.check(q.PutSandbox(q.profile))
		},
		"agent-edited": func(q *windowsQueue) {
			a, _ := q.Agent("role-change")
			a.Prompt += " updated"
			q.check(q.PutAgent(a))
		},
		"design-role-revised": func(q *windowsQueue) {
			a, _ := q.Agent("role-design")
			a.Version++
			q.check(q.PutAgent(a))
		},
		"rule-replaced": func(q *windowsQueue) {
			q.rule.Content += " changed"
			q.check(q.PutRule(q.rule))
		},
		"global-added": func(q *windowsQueue) {
			q.check(q.PutRule(domain.RuleDefinition{ID: "extra", ProjectID: "proj", Global: true, WorkflowIDs: []string{q.run.WorkflowID}, Content: "extra"}))
		},
		"workflow-republished": func(q *windowsQueue) {
			wf, _ := q.Workflow(q.run.WorkflowID)
			wf.Nodes[0].NodePrompt = strings.Replace(wf.Nodes[0].NodePrompt, `"revision":1`, `"revision":2`, 1)
			q.check(q.PutWorkflow(wf))
			_, err := q.PublishWorkflow(wf.ID)
			q.check(err)
		},
		"design-retried": func(q *windowsQueue) {
			q.run.Nodes["design"].Attempt++
			q.check(q.PutRun(q.run))
		},
		"candidate-retried": func(q *windowsQueue) {
			q.run.Nodes["change"].Attempt++
			q.check(q.PutRun(q.run))
		},
		"manual-decision": func(q *windowsQueue) {
			q.run.Artifacts = append(q.run.Artifacts, domain.Artifact{ID: "manual", Name: "decision", NodeID: "design", Attempt: 1})
			q.check(q.PutRun(q.run))
		},
		"wrong-task-events": func(q *windowsQueue) {
			q.check(q.DB.Model(&runnerTaskEventRow{}).Where("task_id = ?", "task-design-1").Update("task_id", "different-attempt").Error)
		},
		"ambiguous-result": func(q *windowsQueue) {
			events := q.RunnerTaskEvents("task-design-1")
			ev := events[len(events)-1]
			ev.Seq++
			_, err := q.AppendRunnerTaskEvents("task-design-1", []domain.RunnerTaskEvent{ev})
			q.check(err)
		},
		"artifact-altered": func(q *windowsQueue) {
			q.check(q.DB.Model(&runArtifactRow{}).Where("run_id = ? AND node_id = ?", q.run.ID, "design").Update("content", "{}").Error)
		},
		"task-cancelled": func(q *windowsQueue) {
			task, _ := q.Task("job")
			task.Status = "cancelled"
			q.check(q.PutTask(task))
		},
		"run-lease-lost": func(q *windowsQueue) { q.check(q.ReleaseRunLease(q.run.ID, "engine", 1)) },
		"takeover":       (*windowsQueue).takeOver,
		"target-linux": func(q *windowsQueue) {
			q.machine.OS = "linux"
			q.check(q.PutRunner(q.machine))
		},
		"target-v1": func(q *windowsQueue) {
			q.machine.RunnerVersion = domain.RunnerVersionWindowsCodex
			q.machine.Runtimes[0].Capabilities = []string{domain.RuntimeCapabilityWindowsCodex}
			q.check(q.PutRunner(q.machine))
		},
	} {
		for _, phase := range []string{"enqueue", "claim", "start"} {
			t.Run(name+"/"+phase, func(t *testing.T) {
				q := newWindowsQueue(t)
				q.run.ExecutionContext.TaskID = "job"
				q.check(q.PutTask(domain.Task{ID: "job", RunID: q.run.ID, WorkflowID: q.run.WorkflowID, Status: "running"}))
				q.complete("requirement", queueRequirements)
				q.complete("design", queueDesign)
				dev := q.next("change")
				if phase == "enqueue" {
					change(q)
					q.rejectEnqueue(dev)
					return
				}
				q.check(q.enqueue(dev))
				if phase == "start" {
					q.claim(dev.ID)
					change(q)
					q.rejectStart(dev.ID, time.Now().UTC())
					return
				}
				change(q)
				q.rejectClaim(dev)
			})
		}
	}
}

func (q *windowsQueue) takeOver() {
	q.check(q.ReleaseRunLease(q.run.ID, "engine", 1))
	q.check(q.TryAcquireRunLease(q.run.ID, "other-engine", 1, time.Minute))
}

func (q *windowsQueue) rejectStart(id string, now time.Time) {
	q.t.Helper()
	if err := q.StartRunnerTask(id, "pc", now); err != ErrRunnerTaskLeaseLost {
		q.t.Fatalf("stale lease allowed to start: %v", err)
	}
	task, ok := q.RunnerTask(id)
	if !ok || task.Status != domain.RunnerTaskFailed || task.Error == "" || task.StartedAt != nil ||
		task.CompletedAt == nil || task.LeaseOwner != "" || task.LeaseUntil != nil || task.Attempt != 1 {
		q.t.Fatalf("unsettled lease: %s", task.Status)
	}
}

func TestWindowsRoleQueueExpiredStart(t *testing.T) {
	q := newWindowsQueue(t)
	task := q.next("requirement")
	q.check(q.enqueue(task))
	now := time.Now().UTC()
	leased, ok, err := q.ClaimRunnerTask("pc", []string{"codex"}, now, time.Second)
	q.check(err)
	if !ok {
		t.Fatal("missing initial lease")
	}
	if _, err := q.RenewRunnerTaskLease(task.ID, "pc", time.Minute, *leased.LeaseUntil); err != ErrRunnerTaskLeaseLost {
		t.Fatalf("expired lease renewal: %v", err)
	}
	q.rejectStart(task.ID, leased.LeaseUntil.Add(time.Second))
}

func TestWindowsRoleQueueCatalogRevocation(t *testing.T) {
	for _, phase := range []string{"queued", "leased", "running"} {
		t.Run(phase, func(t *testing.T) {
			q := newWindowsQueue(t)
			machine, _ := q.Runner("pc")
			catalog := machine.WindowsCatalog()
			task := q.next("requirement")
			q.check(q.enqueue(task))
			if phase != "queued" {
				q.claim(task.ID)
			}
			if phase == "running" {
				q.check(q.StartRunnerTask(task.ID, "pc", time.Now().UTC()))
			}
			now := time.Now().UTC()
			heartbeat := domain.RunnerHeartbeat{Version: machine.RunnerVersion, Runtimes: machine.Runtimes}
			q.check(q.RunnerHeartbeat("pc", heartbeat, now, now.Add(time.Minute)))
			if got, _ := q.RunnerTask(task.ID); got.Status != phase {
				t.Fatal("matching heartbeat changed the current attempt")
			}
			// A fresh verification of the same account must never revive a
			// queued or unstarted attempt invalidated by the loss of login.
			heartbeat.Runtimes = []domain.RunnerRuntime{domain.WindowsCodexCatalog{}.Runtime("codex.exe")}
			q.check(q.RunnerHeartbeat("pc", heartbeat, now, now.Add(time.Minute)))
			if got, _ := q.RunnerTask(task.ID); phase != "running" && got.Status != domain.RunnerTaskFailed {
				t.Fatalf("revoked attempt is still %s", got.Status)
			}
			q.check(q.BeginWindowsCatalogProbe("pc", 1, "fresh"))
			q.check(q.FinishWindowsCatalogProbe("pc", 1, "fresh", catalog))
			if restored, _ := q.Runner("pc"); !restored.WindowsCatalog().Valid() || restored.RunnerVersion != machine.RunnerVersion {
				t.Fatal("fresh probe did not restore the machine")
			}
			switch phase {
			case "queued":
				q.rejectClaim(task)
			case "leased":
				q.rejectStart(task.ID, time.Now().UTC())
			case "running":
				if got, _ := q.RunnerTask(task.ID); got.Status != domain.RunnerTaskRunning || got.LeaseOwner != "pc" || got.StartedAt == nil {
					t.Fatal("catalog revocation finalized a running process")
				}
			}
		})
	}
}

func TestWindowsRoleQueueDelayedStart(t *testing.T) {
	q := newWindowsQueue(t)
	task := q.next("requirement")
	q.check(q.enqueue(task))
	// Simulate a Start that entered before expiry but only acquired its
	// database lock after the deadline. No wall-clock sleep is needed.
	entered := time.Now().UTC().Add(-3 * time.Second)
	leased, ok, err := q.ClaimRunnerTask("pc", []string{"codex"}, entered, 2*time.Second)
	q.check(err)
	if !ok || leased.LeaseUntil == nil || !leased.LeaseUntil.After(time.Now()) {
		t.Fatal("missing or already expired initial lease")
	}
	q.check(q.DB.Model(&runnerTaskRow{}).Where("id = ?", task.ID).Update("lease_until", entered.Add(2*time.Second)).Error)
	if _, err := q.RenewRunnerTaskLease(task.ID, "pc", time.Minute, entered.Add(time.Second)); err != ErrRunnerTaskLeaseLost {
		t.Fatalf("late renewal with a stale timestamp: %v", err)
	}
	q.rejectStart(task.ID, entered.Add(time.Second))
}

func TestWindowsRoleQueueTimelyRenewal(t *testing.T) {
	q := newWindowsQueue(t)
	task := q.next("requirement")
	q.check(q.enqueue(task))
	now := time.Now().UTC()
	_, ok, err := q.ClaimRunnerTask("pc", []string{"codex"}, now, 2*time.Second)
	q.check(err)
	if !ok {
		t.Fatal("missing initial lease")
	}
	_, err = q.RenewRunnerTaskLease(task.ID, "pc", time.Minute, now.Add(time.Second))
	q.check(err)
	q.check(q.StartRunnerTask(task.ID, "pc", now.Add(3*time.Second)))
}

func TestWindowsRoleQueueAttempt(t *testing.T) {
	q := newWindowsQueue(t)
	first := q.next("requirement")
	if err := q.PutRunnerTask(first); err == nil {
		t.Fatal("lease bypass")
	}
	generic := first
	generic.RunnerID, generic.Invocation = "other", nil
	if err := q.PutRunnerTask(generic); err == nil {
		t.Fatal("generic task bypass")
	}
	q.rejectEnqueue(generic)
	q.check(q.enqueue(first))
	replace := domain.RunnerTask{ID: first.ID, Provider: "terminal", RunnerID: "linux"}
	if err := q.PutRunnerTask(replace); err == nil {
		t.Fatal("overwrote queued role")
	}
	q.claim(first.ID)
	q.check(q.StartRunnerTask(first.ID, "pc", time.Now()))
	failed := 1
	q.check(q.CompleteRunnerTask(first.ID, "pc", domain.RunnerTaskFailed, &failed, "", "failed", nil, nil, time.Now()))
	if err := q.PutRunnerTask(replace); err == nil {
		t.Fatal("overwrote completed role")
	}
	// The dispatch attempt is older than the entire 200-item management view.
	for i := 0; i < 201; i++ {
		q.check(q.PutRunnerTask(domain.RunnerTask{ID: fmt.Sprintf("unrelated-%d", i), Provider: "other", Status: domain.RunnerTaskSuccess, CreatedAt: time.Now().Add(time.Hour)}))
	}
	again := first
	again.ID = "duplicate"
	q.freeze(again)
	q.rejectEnqueue(again)
	q.run.WorkflowSnapshot.Nodes[0].MaxAttempts = 2
	second := q.next("requirement")
	q.rejectEnqueue(second) // No matching manual retry event.
	q.run.Events = []domain.RunEvent{{RunID: q.run.ID, NodeID: "requirement", Type: "node.retry_requested", Timestamp: time.Now()}}
	q.check(q.PutRun(q.run))
	q.check(q.enqueue(second))
	q.claim(second.ID)
	prior, _ := q.RunnerTask(first.ID)
	if prior.Status != domain.RunnerTaskFailed || prior.Attempt != 1 || prior.Invocation.NodeAttempt != 1 {
		t.Fatal("old attempt was replaced")
	}
}

func TestWindowsRoleQueueUnconfirmed(t *testing.T) {
	q := newWindowsQueue(t)
	first := q.next("requirement")
	q.check(q.enqueue(first))
	q.claim(first.ID)
	q.check(q.StartRunnerTask(first.ID, "pc", time.Now()))
	next := q.next("requirement")
	q.rejectEnqueue(next)
	expired, err := q.ExpireRunnerTasks(time.Now().Add(2 * time.Minute))
	q.check(err)
	if len(expired) != 1 || !expired[0].ExitUnconfirmed() {
		t.Fatal("expected unconfirmed exit")
	}
	q.rejectEnqueue(next)
}

func TestWindowsRoleQueueReview(t *testing.T) {
	q := newWindowsQueue(t)
	q.complete("requirement", queueRequirements)
	raw := strings.Replace(queueDesign, `"implement"`, `"reuse"`, 1)
	q.complete("design", strings.Replace(raw, `["reader.go"]`, `[]`, 1))
	q.rejectEnqueue(q.next("change"))
	q.run.Nodes["change"] = &domain.NodeRun{NodeID: "change", Status: "skipped"}
	q.complete("review", queueReview(q.run.ExecutionContext.WindowsCodex.BaselineSHA))
	test := q.next("test-report")
	q.check(q.enqueue(test))
	q.run.Nodes["design"].RouteDecision = nil
	q.check(q.PutRun(q.run))
	q.rejectClaim(test)
}
