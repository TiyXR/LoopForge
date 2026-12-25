package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWindowsDesignRejectGraph(t *testing.T) {
	for name, change := range map[string]func(*domain.WorkflowDefinition){
		"no-design":                 func(w *domain.WorkflowDefinition) { w.Nodes = append(w.Nodes[:1], w.Nodes[2:]...) },
		"default-development":       func(w *domain.WorkflowDefinition) { w.Nodes[1].DefaultTarget = "n2" },
		"unconditional-development": func(w *domain.WorkflowDefinition) { w.Edges[1].Condition = nil },
		"other-decision":            func(w *domain.WorkflowDefinition) { w.Edges[1].Condition.Equals = json.RawMessage(`"reuse"`) },
		"wrong-pointer":             func(w *domain.WorkflowDefinition) { w.Edges[1].Condition.Pointer = "/approved" },
		"second-entry":              func(w *domain.WorkflowDefinition) { w.Edges[2].Target = "n2" },
		"duplicate-edge-id":         func(w *domain.WorkflowDefinition) { w.Edges[2].ID = w.Edges[1].ID },
		"skip-review":               func(w *domain.WorkflowDefinition) { w.Nodes[3].JoinRule = "all_success" },
		"skip-test":                 func(w *domain.WorkflowDefinition) { w.Edges[4].Target = "n2" },
		"renamed-role":              func(w *domain.WorkflowDefinition) { w.Nodes[2].AgentID = w.Nodes[4].AgentID },
		"override-output": func(w *domain.WorkflowDefinition) {
			w.Nodes[1].ArtifactOutputs = []domain.ArtifactContract{{Name: "design", Path: "other"}}
		},
		"per-repository": func(w *domain.WorkflowDefinition) { w.Nodes[1].ExecutionScope = domain.ExecutionScopeRepositories },
		"other-machine":  func(w *domain.WorkflowDefinition) { w.Nodes[4].ExecutionRunnerID = "other" },
		"changed-scope": func(w *domain.WorkflowDefinition) {
			w.Nodes[0].NodePrompt = strings.Replace(w.Nodes[0].NodePrompt, "core/reader.go", "../outside", 1)
		},
		"no-brief": func(w *domain.WorkflowDefinition) { w.Nodes[0].NodePrompt = "{}" },
		"draft":    func(w *domain.WorkflowDefinition) { w.Revision++ },
	} {
		t.Run(name, func(t *testing.T) {
			f := designCase(t, designTestRequirement, designTestOutput)
			change(&f.Workflow)
			if _, err := domain.CheckWindowsDesignWorkflow(f.Workflow, f.Agents); err == nil {
				t.Fatal("invalid workflow accepted")
			}
		})
	}
}

// Mutate the model documents before the runner hashes them. In every case the
// raw document, Gate and runner report still agree with each other.
func TestWindowsDesignRejectDocuments(t *testing.T) {
	for name, edit := range map[string][2]string{
		"absent":             {`"decision":"implement",`, ""},
		"case-folded":        {`"decision":`, `"Decision":`},
		"duplicate":          {`"decision":`, `"decision":"reuse","decision":`},
		"conflict":           {`"implement"`, `["reuse","implement"]`},
		"null":               {`"implement"`, "null"},
		"unknown":            {`"implement"`, `"unknown"`},
		"no-source":          {`"sources"`, `"references"`},
		"query-unobserved":   {"csv parser", "invented"},
		"source-unvisited":   {"example.org", "mismatch.org"},
		"unsupported-source": {"MIT", " "},
		"stale":              {`"revision":3`, `"revision":2`},
		"wrong-id":           {`"R"`, `"Q"`},
		"wrong-base":         {"1111111111", "3333333333"},
		"wrong-role-version": {`"roleVersion":3`, `"roleVersion":4`},
		"wrong-goal":         {"read tabular data", "write data"},
		"wrong-service":      {"reports", "billing"},
		"wrong-acceptance":   {`["A"]`, `["B"]`},
		"expanded-files":     {"core/reader.go", "core/writer.go"},
		"no-files":           {`["core/reader.go"]`, "[]"},
		"added-dependency":   {`"dependencies":[]`, `"dependencies":["extra"]`},
		"removed-dependency": {`"removeDependencies":[]`, `"removeDependencies":["other"]`},
		"missing-cleanup":    {`"removals":[],`, ""},
		"missing-tests":      {`["read and reject"]`, "[]"},
		"exception":          {`"exceptionIds":[]`, `"exceptionIds":["SEC-001"]`},
		"self-approval":      {`"exceptionIds":[]`, `"exceptionIds":["SEC-001"],"approved":true`},
	} {
		t.Run(name, func(t *testing.T) {
			raw := strings.Replace(designTestOutput, edit[0], edit[1], 1)
			if raw == designTestOutput {
				t.Fatal("invalid fixture edit")
			}
			f := designCase(t, designTestRequirement, raw)
			f.Run.Nodes["n1"].Status = "running"
			if _, err := f.CheckDesignResult(f.Run.Artifacts[1]); err == nil {
				t.Fatal("allowed before route")
			}
			f.Run.Nodes["n1"].Status = "succeeded"
			f.route(t)
			if _, err := f.CheckDesign(); err == nil {
				t.Fatal("default or stale route bypassed validation")
			}
		})
	}
	for name, edit := range map[string][2]string{
		"requirement-revised": {`"revision":3`, `"revision":2`},
		"criterion-removed":   {`"id":"A"`, `"id":"B"`},
		"unresolved":          {`"openQuestions":[]`, `"openQuestions":["blocked"]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := designCase(t, strings.Replace(designTestRequirement, edit[0], edit[1], 1), designTestOutput)
			f.route(t)
			if _, err := f.CheckDesign(); err == nil {
				t.Fatal("invalid requirement accepted")
			}
		})
	}
}

func TestWindowsDesignRejectEvidence(t *testing.T) {
	for name, change := range map[string]func(*windowsDesignCase){
		"publication-moved": func(f *windowsDesignCase) { f.Workflow.Revision++; f.Workflow.PublishedRevision++ },
		"edited-brief":      func(f *windowsDesignCase) { f.Workflow.Nodes[0].NodePrompt += " " },
		"same-version-prompt": func(f *windowsDesignCase) {
			a := f.Agents["project-design"]
			a.Prompt += " changed"
			f.Agents[a.ID] = a
		},
		"developer-version": func(f *windowsDesignCase) { a := f.Agents["project-change"]; a.Version++; f.Agents[a.ID] = a },
		"lost-rule":         func(f *windowsDesignCase) { f.Rules = nil },
		"rule-content":      func(f *windowsDesignCase) { f.Rules[0].Content += " edited" },
		"rule-priority":     func(f *windowsDesignCase) { f.Rules[0].Priority++ },
		"new-global": func(f *windowsDesignCase) {
			f.Rules = append(f.Rules, domain.RuleDefinition{ID: "new", ProjectID: "project", Global: true, WorkflowIDs: []string{"flow"}})
		},
		"paused": func(f *windowsDesignCase) { f.Run.PauseRequested = true },
		"wrong-login": func(f *windowsDesignCase) {
			f.Run.ExecutionContext.WindowsCodex.Identity.AccountAlias = strings.Repeat("3", 24)
		},
		"wrong-actor":   func(f *windowsDesignCase) { f.Run.ExecutionContext.ResponsibleUserID++ },
		"missing-route": func(f *windowsDesignCase) { f.Run.Nodes["n1"].RouteDecision = nil },
		"two-routes":    func(f *windowsDesignCase) { f.Run.Nodes["n1"].RouteDecision.SelectedEdges["id:skip"] = true },
		"manual-pass":   func(f *windowsDesignCase) { f.Run.Nodes["n1"].Error = "exit status 19" },
		"manual-decision": func(f *windowsDesignCase) {
			f.Run.Artifacts = append(f.Run.Artifacts, domain.Artifact{NodeID: "n1", Attempt: 2, Name: "decision"})
		},
		"stale-design":    func(f *windowsDesignCase) { f.Run.Nodes["n1"].Attempt++ },
		"stale-node":      func(f *windowsDesignCase) { f.Run.Nodes["n2"].Attempt++ },
		"old-task":        func(f *windowsDesignCase) { f.Design.Task.Invocation.NodeAttempt-- },
		"cross-run":       func(f *windowsDesignCase) { f.Design.Task.RunID = "other" },
		"cross-attempt":   func(f *windowsDesignCase) { f.Design.Events = f.Requirements.Events },
		"duplicate-event": func(f *windowsDesignCase) { f.Design.Events = append(f.Design.Events, f.Design.Events[4]) },
		"no-search": func(f *windowsDesignCase) {
			ev := &f.Design.Events[4]
			ev.Data = strings.Replace(ev.Data, "webSearch", "selfReported", 1)
		},
		"no-open-page": func(f *windowsDesignCase) {
			ev := &f.Design.Events[4]
			ev.Data = strings.Replace(ev.Data, "open_page", "search", 1)
		},
		"wrong-event-digest": func(f *windowsDesignCase) {
			ev := &f.Design.Events[4]
			ev.Data = strings.Replace(ev.Data, f.Run.Artifacts[1].SHA256, "fake", 1)
		},
		"no-probe":            func(f *windowsDesignCase) { f.Design.Events = f.Design.Events[2:] },
		"probe-only":          func(f *windowsDesignCase) { f.Design.Events = append(f.Design.Events[:2], f.Design.Events[4]) },
		"canceled-completion": func(f *windowsDesignCase) { f.Design.Task.DesiredState = "cancel" },
		"wrong-pid": func(f *windowsDesignCase) {
			ev := &f.Design.Events[3]
			ev.Data = strings.Replace(ev.Data, `"pid":5`, `"pid":9`, 1)
		},
		"wrong-stage": func(f *windowsDesignCase) {
			ev := &f.Design.Events[1]
			ev.Data = strings.Replace(ev.Data, "isolation", "codex", 1)
		},
		"duplicate-call": func(f *windowsDesignCase) {
			editDesignSearches(t, f, func(e []domain.WindowsCodexSearch) { e[1].CallSHA256 = e[0].CallSHA256 })
		},
		"old-search": func(f *windowsDesignCase) {
			editDesignSearches(t, f, func(e []domain.WindowsCodexSearch) { e[0].At = e[0].At.Add(-time.Hour) })
		},
		"wrong-gate": func(f *windowsDesignCase) { f.Run.Nodes["n1"].GateResult.Decision = "fail" },
		"no-exit":    func(f *windowsDesignCase) { f.Design.Task.ExitCode = nil },
		"failed-process": func(f *windowsDesignCase) {
			ev := &f.Design.Events[3]
			ev.Data = strings.Replace(ev.Data, `"exitCode":0`, `"exitCode":19`, 1)
		},
		"failed-task": func(f *windowsDesignCase) { *f.Design.Task.ExitCode = 19 },
		"missing-gate-file": func(f *windowsDesignCase) {
			delete(f.Design.Task.Outputs.Files, f.Design.Task.Invocation.GateResultPath)
		},
		"missing-archive":            func(f *windowsDesignCase) { f.Run.Artifacts = f.Run.Artifacts[:1] },
		"withdrawn":                  func(f *windowsDesignCase) { f.Run.Artifacts[1].Stale = true },
		"duplicate-artifact":         func(f *windowsDesignCase) { f.Run.Artifacts = append(f.Run.Artifacts, f.Run.Artifacts[1]) },
		"tampered":                   func(f *windowsDesignCase) { f.Run.Artifacts[1].Content += " " },
		"same-bytes-new-requirement": func(f *windowsDesignCase) { f.Run.Artifacts[0].ID = "new" },
		"same-bytes-new-design":      func(f *windowsDesignCase) { f.Run.Artifacts[1].ID = "new" },
		"no-freshness":               func(f *windowsDesignCase) { f.Design.Task.Outputs.FreshOutputFiles = nil },
		"changed-input":              func(f *windowsDesignCase) { f.dev.Invocation.Inputs[1].Content = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			f := designCase(t, designTestRequirement, designTestOutput)
			f.route(t)
			node := f.Run.Nodes["n2"]
			node.Attempt, node.Status = 2, "running"
			change(f)
			if _, err := f.CheckDevelopment(f.dev); err == nil {
				t.Fatal("unsafe development allowed")
			}
		})
	}
}

func TestWindowsDesignIgnoresUnrelatedCatalogChanges(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	f.route(t)
	f.Rules = append(f.Rules, domain.RuleDefinition{ID: "new", ProjectID: "project", Global: true, WorkflowIDs: []string{"other"}})
	a := f.Agents["project-design"]
	a.Description = "new display text"
	f.Agents[a.ID] = a
	f.Run.Revision++
	f.Run.Nodes["n2"].Status, f.Run.Nodes["n2"].Attempt = "running", 2
	if _, err := f.CheckDevelopment(f.dev); err != nil {
		t.Fatal(err)
	}
}

func editDesignSearches(t *testing.T, f *windowsDesignCase, edit func([]domain.WindowsCodexSearch)) {
	t.Helper()
	ev := &f.Design.Events[4]
	var e domain.TelemetryEvent
	if err := json.Unmarshal([]byte(ev.Data), &e); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(e.Attributes["webSearch"])
	var calls []domain.WindowsCodexSearch
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}
	edit(calls)
	e.Attributes["webSearch"] = calls
	raw, _ = json.Marshal(e)
	ev.Data = string(raw)
}

func TestWindowsDesignReboundInputs(t *testing.T) {
	for name, change := range map[string]func(*windowsDesignCase){
		"empty-body": func(f *windowsDesignCase) { f.Rules[0].Content = "common " + designTestRule },
		"different-rule": func(f *windowsDesignCase) {
			a := f.Agents["project-change"]
			a.Rules = []string{"replacement"}
			f.Agents[a.ID] = a
			f.Rules[0].ID = "replacement"
		},
		"different-effort": func(f *windowsDesignCase) { a := f.Agents["project-change"]; a.Effort = "low"; f.Agents[a.ID] = a },
	} {
		t.Run(name, func(t *testing.T) {
			f := designCase(t, designTestRequirement, designTestOutput)
			f.route(t)
			f.Run.Nodes["n2"].Status, f.Run.Nodes["n2"].Attempt = "running", 2
			change(f)
			task := f.task(t, 2)
			if err := f.CheckRole(task); err == nil {
				t.Fatal("accepted changed role")
			}
		})
	}
}

func TestWindowsDesignMinimalHandoff(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	for _, e := range []domain.WindowsRoleEvidence{f.Requirements, f.Design} {
		task := e.Task
		node := f.Run.Nodes[task.NodeID]
		node.Status = "running"
		if err := f.CheckRole(task); err != nil {
			t.Fatal(err)
		}
		inv := *task.Invocation
		task.Invocation = &inv
		inv.Inputs = append(inv.Inputs, f.Design.Task.Invocation.Inputs[0])
		binding, err := domain.FreezeWindowsCodexRole(task, inv.WindowsRole.Key, designTestRule, inv.WindowsRole.Schema)
		if err != nil {
			t.Fatal(err)
		}
		inv.WindowsRole = &binding
		if f.CheckRole(task) == nil {
			t.Fatal("unrelated input accepted")
		}
		node.Status = "succeeded"
	}
	f.Run.Nodes["n1"].Status = "running"
	f.Run.Artifacts[0].Stale = true
	if f.CheckRole(f.Design.Task) == nil {
		t.Fatal("stale requirement accepted")
	}
}

func TestWindowsDesignRetry(t *testing.T) {
	f := designCase(t, designTestRequirement, designTestOutput)
	f.route(t)
	n := f.Run.Nodes["n2"]
	n.Status, n.Attempt = "running", 2
	f.Run.WorkflowSnapshot.Nodes[2].MaxAttempts = 2
	if _, err := f.CheckDevelopment(f.dev); err == nil {
		t.Fatal("unexplained attempt change")
	}
	f.Run.Events = []domain.RunEvent{{Type: "node.retry_requested", RunID: f.Run.ID, NodeID: n.NodeID}}
	if _, err := f.CheckDevelopment(f.dev); err != nil {
		t.Fatal(err)
	}
	f.Run.WorkflowSnapshot.Nodes[2].MaxAttempts = 1
	n.Error = "previous attempt"
	if _, err := f.CheckDevelopment(f.dev); err != nil {
		t.Fatal(err)
	}
	f.dev.Prompt = "old"
	binding, err := domain.FreezeWindowsCodexRole(f.dev, "development", designTestRule, f.dev.Invocation.WindowsRole.Schema)
	if err != nil {
		t.Fatal(err)
	}
	f.dev.Invocation.WindowsRole = &binding
	if f.CheckRole(f.dev) == nil {
		t.Fatal("wrong brief")
	}
}
