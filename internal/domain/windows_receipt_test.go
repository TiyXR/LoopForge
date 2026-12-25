package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWindowsFocusReceipt(t *testing.T) {
	role := &WindowsCodexRole{Key: "test", SHA256: "role", Schema: "schema"}
	inv := &RunnerInvocation{WindowsRole: role}
	probe := WindowsFocusRead{Role: "test", Path: "sample.csv", StartLine: 2, EndLine: 2, SHA256: windowsDigest("甲")}
	brief := WindowsDesignBrief{Goal: "current", TaskBranch: "codex/check", RuleID: "rule", RuleSHA256: focusRuleDigest, windowsGoal: windowsGoal{
		RequirementID: "R", Repository: "repo", Service: "example", Revision: 3, BaselineSHA: strings.Repeat("a", 40), RuleVersion: focusRules, AcceptanceIDs: []string{"A"}},
		windowsScope: windowsScope{AllowedFiles: []string{}, Dependencies: []string{}, RemoveDependencies: []string{}},
		Focus:        &WindowsFocus{Version: 1, NonGoals: []string{"other"}, StopWhen: []string{"done"}, Supersedes: []string{}, References: []string{}, Read: &probe}}
	raw, err := json.Marshal(brief)
	if err != nil {
		t.Fatal(err)
	}
	result := &WindowsTestExecution{SHA256: "proof", Stdout: "实际输出"}
	task := RunnerTask{Prompt: string(raw), Invocation: inv, Outputs: &RunnerTaskOutputs{WindowsTest: result}}
	host, _ := WindowsTestInput(result)
	instructions := role.Instructions(task)
	zero := 0
	command := windowsCommandReceipt{CommandSHA256: windowsDigest("cmd"), CallSHA256: windowsDigest("1"), OutputSHA256: windowsDigest("甲\n"),
		ExitCode: &zero, OutputBytes: 4, ReadBytes: 3, ReadPathSHA256: windowsDigest(probe.Path), ReadSHA256: probe.SHA256, ReadStartLine: 2, ReadEndLine: 2}
	v := windowsInputReceipt{InstructionsSHA256: windowsDigest(instructions), InstructionsBytes: len(instructions), PromptSHA256: windowsDigest(task.Prompt),
		PromptBytes: len(task.Prompt), LocalContextBytes: 1, LocalContextSHA256: windowsDigest("L"), TestInputSHA256: windowsDigest(host),
		TestInputBytes: len(host), StdinSHA256: windowsDigest(task.Prompt + "L" + host), StdinBytes: len(task.Prompt) + 1 + len(host)}
	ev := WindowsRoleEvidence{Task: task}
	add := func(name, category, phase string, attrs map[string]any) {
		raw, _ := json.Marshal(TelemetryEvent{Name: name, Category: category, Phase: phase, Timestamp: time.Now(), Attributes: attrs})
		ev.Events = append(ev.Events, RunnerTaskEvent{Type: "observation", Seq: int64(len(ev.Events) + 1), Data: string(raw)})
	}
	data := func(src any) map[string]any {
		buf, _ := json.Marshal(src)
		var dst map[string]any
		json.Unmarshal(buf, &dst)
		return dst
	}
	for _, stage := range []string{"isolation", "test", "codex"} {
		add("process.started", "process", "start", map[string]any{"pid": 3, "windowsStage": stage})
		if stage == "codex" {
			add("codex.command", "tool", "finish", data(command))
		}
		add("process.finished", "process", "finish", map[string]any{"pid": 3, "windowsStage": stage, "exitCode": 0, "testSHA256": "proof"})
	}
	fields := data(v)
	fields["role"], fields["roleSHA256"], fields["schemaSHA256"], fields["artifactSHA256"], fields["gateDecision"] = "test", "role", windowsDigest("schema"), "artifact", "pass"
	add("agent.completed", "lifecycle", "finish", fields)
	a := &Artifact{SHA256: "artifact"}
	if _, err := ev.checkTrace(a); err != nil {
		t.Fatal("complete trace", err)
	}
	for _, tc := range []struct {
		index int
		field string
		bad   any
	}{
		{5, "OutputBytes", 0}, {5, "ReadEndLine", 3}, {5, "ReadSHA256", windowsDigest("乙")}, {5, "CallSHA256", ""},
		{7, "PromptSHA256", windowsDigest("preview")}, {7, "StdinBytes", len(raw)}, {7, "InstructionsSHA256", ""}, {7, "TestInputBytes", 0},
	} {
		old := ev.Events[tc.index].Data
		var doc map[string]any
		json.Unmarshal([]byte(old), &doc)
		doc["attributes"].(map[string]any)[tc.field] = tc.bad
		buf, _ := json.Marshal(doc)
		ev.Events[tc.index].Data = string(buf)
		if _, err := ev.checkTrace(a); err == nil {
			t.Error("accepted incorrect", tc.field)
		}
		ev.Events[tc.index].Data = old
	}
	ev.Events[5].Type = "system"
	if _, err := ev.checkTrace(a); err == nil {
		t.Fatal("accepted missing read")
	}
}
