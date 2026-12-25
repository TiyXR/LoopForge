package domain

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"
)

// The caller reads Events by the exact task ID. Never supply run-wide
// telemetry, which can include earlier attempts or parallel roles.
type WindowsRoleEvidence struct {
	Task   RunnerTask
	Events []RunnerTaskEvent
}

// WindowsDesignFacts is an in-memory view of existing records. Load these
// again in the dispatch/claim transaction, including current artifact bodies.
type WindowsDesignFacts struct {
	Run                                             Run
	Workflow                                        WorkflowDefinition
	Repository                                      Repository
	Agents                                          map[string]AgentDefinition
	Rules                                           []RuleDefinition
	Requirements, Design, Development, Review, Test WindowsRoleEvidence
	PreviousCandidateSHA                            string
	PreviousCandidateInputs                         []RunnerInputFile
}

func (f WindowsDesignFacts) currentFlow() (WindowsDesignFlow, error) {
	r, wf, snapshot := f.Run, f.Workflow, f.Run.WorkflowSnapshot
	if r.ID == "" || r.WorkflowID != wf.ID || snapshot.ID != wf.ID || snapshot.ProjectID != wf.ProjectID ||
		snapshot.Version != wf.Version || snapshot.Status != wf.Status || snapshot.Revision != wf.Revision ||
		snapshot.PublishedRevision != wf.PublishedRevision || !sameWindowsRoleNodes(r, wf.Nodes) ||
		!reflect.DeepEqual(snapshot.Edges, wf.Edges) {
		return WindowsDesignFlow{}, errDesignBrief
	}
	ctx := r.ExecutionContext
	base := ctx.WindowsCodex
	if base == nil || r.Repository != (RepositoryContext{}) || len(r.Repositories) != 0 || r.Input != "" ||
		ctx.ExecutionMode != ExecutionModeRunner || ctx.ExecutionPinned || ctx.ExecutionPool != "" ||
		ctx.ParentRunID != "" || ctx.WorkspaceRunID != "" || ctx.IssueID != "" || ctx.IssueRunnerID != "" ||
		ctx.BotOriginID != "" || ctx.ScheduleJobID != "" || ctx.SharedScheduleID != "" || ctx.IsEvolutionReplay() ||
		len(ctx.EvolutionCanaryIDs) != 0 || ctx.ClarificationInput != nil || ctx.KnowledgeRefs != nil && len(*ctx.KnowledgeRefs) != 0 ||
		snapshot.SandboxProfileID != wf.SandboxProfileID || len(snapshot.ExecutorDefaults) != 0 ||
		snapshot.AutoSelectSandbox || snapshot.BrowserVerification || snapshot.Preview != nil ||
		len(snapshot.ProjectCredentialIDs)+len(snapshot.Requirements) != 0 {
		return WindowsDesignFlow{}, errWindowsRole
	}
	flow, err := CheckWindowsDesignWorkflow(wf, f.Agents)
	if err != nil {
		return WindowsDesignFlow{}, err
	}
	if want, err := f.roleSelection(flow, *base); err != nil || want != *base {
		return WindowsDesignFlow{}, errWindowsRole
	}
	return flow, nil
}

// A manual retry adds one attempt to the run snapshot, leaving the published
// nodes alone. It does not authorize any change to the role or its inputs.
func sameWindowsRoleNodes(run Run, published []WorkflowNode) bool {
	nodes := run.WorkflowSnapshot.Nodes
	if len(published) != len(nodes) {
		return false
	}
	for i, n := range nodes {
		if n.MaxAttempts > published[i].MaxAttempts {
			current := run.Nodes[n.ID]
			if current == nil || n.MaxAttempts > current.Attempt || !slices.ContainsFunc(run.Events, func(e RunEvent) bool {
				return e.RunID == run.ID && e.NodeID == n.ID && e.Type == "node.retry_requested"
			}) {
				return false
			}
			n.MaxAttempts = published[i].MaxAttempts
		}
		if !reflect.DeepEqual(n, published[i]) {
			return false
		}
	}
	return true
}

// CheckRole validates a single current attempt and its complete handoff.
func (f WindowsDesignFacts) CheckRole(task RunnerTask) error {
	_, err := f.checkedInput(task)
	return err
}

func (f WindowsDesignFacts) checkedInput(task RunnerTask) (WindowsRoleInput, error) {
	var none WindowsRoleInput
	flow, err := f.currentFlow()
	if err != nil {
		return none, err
	}
	if f.Run.Status != "running" || f.Run.CancelRequested || f.Run.PauseRequested {
		return none, errWindowsRole
	}
	if err := f.checkInvocation(flow, task, "running"); err != nil {
		return none, err
	}
	in, err := f.roleInput(flow, task.NodeID)
	if err != nil {
		return none, err
	}
	if !flow.Brief.matchesWindowsHandoff(task, in) {
		return none, errDesignScope
	}
	return in, nil
}

func (f WindowsDesignFacts) checkInvocation(flow WindowsDesignFlow, task RunnerTask, status string) error {
	ctx, inv, node := f.Run.ExecutionContext, task.Invocation, f.Run.Nodes[task.NodeID]
	base := ctx.WindowsCodex
	if inv == nil || inv.WindowsRole == nil || inv.WindowsCodex == nil || base == nil ||
		node == nil || node.Status != status || status != "failed" && ((node.Error != "" && (status != "running" || node.Attempt < 2)) || node.RecoveryState != "") ||
		task.NodeID == flow.Requirements && len(inv.Inputs) != 0 ||
		node.NodeID != task.NodeID || node.Attempt < 1 || node.Attempt != inv.NodeAttempt ||
		task.Provider != "codex" || task.RunID != f.Run.ID || task.RunnerID != ctx.ExecutionRunnerID ||
		!ctx.WorkflowRunnerPinned || ctx.ResponsibleUserID <= 0 || base.OwnerUserID != ctx.ResponsibleUserID ||
		!base.Identity.Valid() || base.ProjectID != ctx.ProjectID || ctx.ProjectID != f.Workflow.ProjectID ||
		base.WorkflowID != f.Workflow.ID || base.WorkflowRevision != f.Workflow.Revision ||
		inv.WindowsRole.RuleVersion != flow.Brief.RuleVersion || inv.WindowsRole.Check(task) != nil {
		return errWindowsRole
	}
	idx := slices.IndexFunc(f.Workflow.Nodes, func(n WorkflowNode) bool { return n.ID == task.NodeID })
	if idx < 0 {
		return errWindowsRole
	}
	agent := f.Agents[f.Workflow.Nodes[idx].AgentID]
	// The platform supplies only the published brief. Per-attempt inputs and
	// feedback must stay separate from the reviewed prompt.
	brief := slices.IndexFunc(f.Workflow.Nodes, func(n WorkflowNode) bool { return n.ID == flow.Requirements })
	if task.Prompt != f.Workflow.Nodes[brief].NodePrompt || base.Model != agent.Model || base.Effort != agent.Effort ||
		inv.Repository != nil || len(inv.Repositories) != 0 || agent.WindowsOutputSchema != inv.WindowsRole.Schema ||
		inv.Agent.WindowsOutputSchema != agent.WindowsOutputSchema {
		return errWindowsRole
	}
	want := *base
	want.NodeID, want.GateResultPath = task.NodeID, inv.GateResultPath
	want.AgentID, want.AgentVersion, want.AgentPromptHash = agent.ID, agent.Version, ContentHash(agent.Prompt)
	if want != *inv.WindowsCodex {
		return errWindowsRole
	}

	// Rebuild against live definitions. A saved role version or common-rule
	// header alone does not rule out an edit to its text or priority.
	live := *inv
	live.Agent = agent
	common, err := f.commonRule(flow.Brief)
	if err != nil || len(inv.Assets.Rules) != 1 || inv.Assets.Rules[0].Global || inv.Assets.Rules[0].Shared {
		return errWindowsRole
	}
	live.Assets.Rules = []RuleDefinition{common}
	task.Invocation = &live
	return inv.WindowsRole.Check(task)
}

func (f WindowsDesignFacts) artifact(nodeID, name string) (Artifact, error) {
	n := f.Run.Nodes[nodeID]
	if n == nil || n.Status != "succeeded" || n.Attempt < 1 {
		return Artifact{}, errDesignEvidence
	}
	var found Artifact
	for _, a := range f.Run.Artifacts {
		if a.NodeID != nodeID || a.Attempt != n.Attempt {
			continue
		}
		if a.Name == "decision" {
			return Artifact{}, errDesignEvidence
		}
		if a.Name == name {
			if found.ID != "" || a.ID == "" {
				return Artifact{}, errDesignEvidence
			}
			found = a
		}
	}
	if found.ID == "" {
		return Artifact{}, errDesignEvidence
	}
	return found, nil
}

// A reworked artifact may have exactly the same bytes as its predecessor.
// Both the ID and the hash must match the handoff frozen into the invocation.
func (b WindowsDesignBrief) matchesWindowsInputs(key string, inputs []RunnerInputFile, artifacts ...Artifact) bool {
	if len(inputs) != len(artifacts) {
		return false
	}
	for _, raw := range artifacts {
		a, err := b.WindowsInput(key, raw)
		if err != nil {
			return false
		}
		if !slices.ContainsFunc(inputs, func(in RunnerInputFile) bool {
			return in.ArtifactID == a.ID && in.SHA256 == a.SHA256 && !in.Restore &&
				SafeWorkspaceRelPath(in.Path) && strings.HasPrefix(in.Path, ".agentflow/inputs/") &&
				strings.HasSuffix(in.Path, "/"+a.Path) && (in.Content == "" || windowsDigest(in.Content) == a.SHA256)
		}) {
			return false
		}
	}
	return true
}

func (f WindowsDesignFacts) verifyResult(flow WindowsDesignFlow, e WindowsRoleEvidence, a Artifact, status string) ([]WindowsCodexSearch, error) {
	t := e.Task
	if err := f.checkInvocation(flow, t, status); err != nil {
		return nil, err
	}
	n, inv, out := f.Run.Nodes[t.NodeID], t.Invocation, t.Outputs
	contract := inv.Agent.ArtifactOutputs[0]
	var gate GateResult
	if t.Status != RunnerTaskSuccess || t.DesiredState != "" || t.ExitCode == nil || *t.ExitCode != 0 || t.Error != "" || out == nil ||
		t.StartedAt == nil || t.CompletedAt == nil || t.CompletedAt.Before(*t.StartedAt) ||
		len(out.Files) != 2 || len(out.FileErrors)+len(out.TooLarge) != 0 || out.RecoveryState != "" ||
		n.GateResult == nil || !n.GateResult.MatchesWindowsCodexResult(t.Result) ||
		json.Unmarshal([]byte(out.Files[inv.GateResultPath]), &gate) != nil || !gate.MatchesWindowsCodexResult(t.Result) ||
		a.ID == "" || a.Stale || a.RunID != t.RunID || a.NodeID != t.NodeID || a.Attempt != inv.NodeAttempt ||
		a.Name != contract.Name || a.Path != contract.Path || a.MediaType != contract.MediaType || a.RepositoryDir != "" ||
		a.Content == "" || len(a.Content) > MaxInlineRunnerArtifactBytes || int64(len(a.Content)) != a.Size ||
		windowsDigest(a.Content) != a.SHA256 || out.Files[a.Path] != a.Content || !slices.Contains(out.FreshOutputFiles, a.Path) {
		return nil, errDesignEvidence
	}
	return e.checkTrace(&a)
}

const WindowsTestStopped = "windows.test_stopped"

// checkTrace validates the Runner's paired process events. A retry only
// needs proof of exit, not a passing result. It may follow an earlier
// nonzero exit, but cannot ignore a missing, partial or unmatched finish.
func (e WindowsRoleEvidence) checkTrace(a *Artifact) ([]WindowsCodexSearch, error) {
	role := e.Task.Invocation.WindowsRole
	var reads windowsReadTrace
	focused := false
	if a != nil {
		b, err := ParseWindowsDesignBrief(e.Task.Prompt)
		if err != nil {
			return nil, err
		}
		focused = b.Focus != nil
		if focused && b.Focus.Read != nil && b.Focus.Read.Role == role.Key {
			reads.expected = b.Focus.Read
		}
	}
	var completed, stopped bool
	var lastExit int
	var seq int64
	step := 0
	stages := []string{"isolation", "isolation", "codex", "codex"}
	if role.Key == "test" {
		stages = []string{"isolation", "isolation", "test", "test", "codex", "codex"}
	}
	var started, ended time.Time
	var pid int
	var searches []WindowsCodexSearch
	for _, record := range e.Events {
		if record.Type != "observation" {
			continue
		}
		var event struct {
			Name, Category, Phase, RunID, NodeID, Level string
			Timestamp                                   time.Time
			Attributes                                  struct {
				windowsInputReceipt
				windowsCommandReceipt
				TaskID, WindowsStage, TestSHA256                             string
				PID                                                          int
				ExitCode                                                     *int
				OutputIncomplete                                             bool
				Role, RoleSHA256, SchemaSHA256, ArtifactSHA256, GateDecision string
				WebSearch                                                    []WindowsCodexSearch
			}
		}
		if json.Unmarshal([]byte(record.Data), &event) != nil {
			return nil, errDesignEvidence
		}
		if stopped {
			return nil, errDesignEvidence
		}
		if event.Name == WindowsTestStopped {
			v := event.Attributes
			if a != nil || completed || role.Key != "test" || step != 4 || record.Seq <= seq || event.Category != "lifecycle" || event.Phase != "finish" ||
				event.Timestamp.Before(ended) || v.TaskID != e.Task.ID || v.Role != role.Key || v.RoleSHA256 != role.SHA256 ||
				event.RunID != "" && event.RunID != e.Task.RunID || event.NodeID != "" && event.NodeID != e.Task.NodeID {
				return nil, errDesignEvidence
			}
			stopped = true
			continue
		}
		if focused && event.Name == "codex.command" {
			c := event.Attributes.windowsCommandReceipt
			c.ExitCode = event.Attributes.ExitCode
			if completed || record.Seq <= seq || step != len(stages)-1 || event.Category != "tool" || event.Phase != "finish" ||
				event.RunID != "" && event.RunID != e.Task.RunID || event.NodeID != "" && event.NodeID != e.Task.NodeID || !reads.observe(c) {
				return nil, errDesignEvidence
			}
			seq = record.Seq
			continue
		}
		if event.Name != "agent.completed" && event.Name != "process.finished" && event.Name != "process.started" {
			continue
		}
		v := event.Attributes
		if completed || record.Seq <= seq || event.Level == "error" && (a != nil || event.Name != "process.finished") ||
			event.RunID != "" && event.RunID != e.Task.RunID || event.NodeID != "" && event.NodeID != e.Task.NodeID {
			return nil, errDesignEvidence
		}
		seq = record.Seq
		if event.Name != "agent.completed" {
			if step >= len(stages) || v.WindowsStage != stages[step] || event.Category != "process" || event.Timestamp.IsZero() {
				return nil, errDesignEvidence
			}
			if step%2 == 0 {
				if event.Name != "process.started" || event.Phase != "start" || v.PID <= 0 || event.Timestamp.Before(ended) {
					return nil, errDesignEvidence
				}
				started, pid = event.Timestamp, v.PID
			} else {
				if event.Name != "process.finished" || event.Phase != "finish" || v.PID != pid || v.ExitCode == nil || *v.ExitCode < 0 || a != nil && *v.ExitCode != 0 || v.OutputIncomplete || event.Timestamp.Before(started) {
					return nil, errDesignEvidence
				}
				lastExit = *v.ExitCode
				if a != nil && v.WindowsStage == "test" && (e.Task.Outputs.WindowsTest == nil || v.TestSHA256 == "" || v.TestSHA256 != e.Task.Outputs.WindowsTest.SHA256) {
					return nil, errWindowsTest
				}
				ended = event.Timestamp
			}
			step++
			continue
		}
		// These timestamps all come from the worker, independent of server skew.
		for _, s := range v.WebSearch {
			if s.At.Before(started) || s.At.After(ended) {
				return nil, errDesignEvidence
			}
		}
		if step != len(stages) || event.Phase != "finish" || event.Category != "lifecycle" || v.Role != role.Key || v.RoleSHA256 != role.SHA256 ||
			v.SchemaSHA256 != windowsDigest(role.Schema) || a != nil && (v.ArtifactSHA256 != a.SHA256 || v.GateDecision != "pass") {
			return nil, errDesignEvidence
		}
		if focused && (!v.windowsInputReceipt.valid(e.Task) || reads.expected != nil && !reads.matched) {
			return nil, errDesignEvidence
		}
		completed, searches = true, v.WebSearch
	}
	if a == nil {
		// Successful isolation alone cannot prove that the CLI exited.
		// A test exit alone also needs an explicit no-turn receipt.
		if !stopped && step != len(stages) && (step != 2 || lastExit == 0) || e.Task.ExitCode == nil || *e.Task.ExitCode != lastExit ||
			e.Task.Status == RunnerTaskSuccess && (!completed || lastExit != 0) {
			return nil, errDesignEvidence
		}
		return nil, nil
	}
	if !completed {
		return nil, errDesignEvidence
	}
	return searches, nil
}
