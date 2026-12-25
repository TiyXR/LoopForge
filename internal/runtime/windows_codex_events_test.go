package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsCodexTurnEvidence(t *testing.T) {
	const thread = "11111111-2222-4333-8444-555555555555"
	const started = `{"type":"thread.started","thread_id":"` + thread + `"}`
	const turn = `{"type":"turn.started"}`
	const read = `{"type":"item.completed","item":{"type":"command_execution","status":"completed","command":"private command '材料 A\\内容.txt'","aggregated_output":"private test material\r\n","exit_code":0}}`
	const gate = `{"type":"item.completed","item":{"type":"mcp_tool_call","server":"agentflow-gate","tool":"submit_gate_result","arguments":{"decision":"pass","reason":"item|4"},"result":{"content":[]},"status":"completed"}}`
	const answer = `{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"item|4"}}`
	const end = `{"type":"turn.completed","usage":{"input_tokens":45,"cached_input_tokens":5,"output_tokens":8,"reasoning_output_tokens":2}}`
	run := func(events ...string) *windowsTurn {
		result := newWindowsTurn("private test material\n", "材料 A/内容.txt", func(e domain.TelemetryEvent) {
			raw, _ := json.Marshal(e)
			if strings.Contains(string(raw), "private") || e.Name == "process.stdout" || e.Name == "process.stderr" || e.Model != "" {
				t.Fatal("unverified output leaked")
			}
		})
		result.observe(domain.TelemetryEvent{Name: "process.stderr", Message: "private path"})
		for _, line := range events {
			result.observe(domain.TelemetryEvent{Name: "process.stdout", Message: line})
		}
		return result
	}
	proof := run(started, turn, read, gate, answer, end)
	if result, err := proof.result(); err != nil || result != "item|4" || proof.usage.TotalTokens != 53 || proof.usage.ReasoningTokens != 2 || proof.thread != thread {
		t.Fatalf("missing result or usage: %v", err)
	}
	for name, events := range map[string][]string{
		"missing-read":     {started, turn, gate, answer, end},
		"other-path":       {started, turn, strings.ReplaceAll(read, "内容.txt", "other.txt"), gate, answer, end},
		"other-read":       {started, turn, strings.ReplaceAll(read, "test material", "other material"), gate, answer, end},
		"nonzero-read":     {started, turn, strings.ReplaceAll(read, "\"exit_code\":0", "\"exit_code\":1"), gate, answer, end},
		"different-result": {started, turn, read, gate, strings.ReplaceAll(answer, "item|4", "item|5"), end},
		"missing-gate":     {started, turn, read, answer, end},
		"duplicate-gate":   {started, turn, read, gate, gate, answer, end},
		"other-server":     {started, turn, read, strings.ReplaceAll(gate, "agentflow-gate", "other"), answer, end},
		"missing-usage":    {started, turn, read, gate, answer, `{"type":"turn.completed"}`},
		"failed":           {started, turn, read, gate, answer, `{"type":"turn.failed","error":{"message":"private"}}`},
		"raw-error":        {started, turn, read, `{"type":"error","message":"private"}`, gate, answer, end},
		"repeated-end":     {started, turn, read, gate, answer, end, end},
		"second-thread":    {started, turn, read, started, gate, answer, end},
		"missing-end":      {started, turn, read, gate, answer},
	} {
		t.Run(name, func(t *testing.T) {
			if line, err := run(events...).result(); err == nil || line != "" {
				t.Fatal("incomplete or inconsistent transcript accepted")
			}
		})
	}
	rerouted := run(started, turn, `{"type":"item.completed","item":{"type":"error","message":"model rerouted: one -> two (private)"}}`, read, gate, answer, end)
	if _, err := rerouted.result(); !errors.Is(err, errWindowsRerouted) {
		t.Fatal("reroute not rejected")
	}
}

func TestWindowsCodexUsageProof(t *testing.T) {
	expected := domain.WindowsCodexSelection{Model: "requested", Effort: "high"}
	const record = `{"threadUsage":{"threadId":"one","groups":[{"model":"requested","reasoningEffort":"high"}]}}`
	a, requests := syntheticAppServer(record)
	if _, err := a.checkUsage("", expected); err == nil || requests.Len() != 0 {
		t.Fatal("empty thread triggered global usage")
	}
	if actual, err := a.checkUsage("one", expected); err != nil || actual != "requested" || !strings.Contains(requests.String(), `"threadId":"one"`) {
		t.Fatal("missing verified model")
	}
	for _, record := range []string{
		`{"threadUsage":null,"model":"requested"}`,
		strings.ReplaceAll(record, "one", "other"),
		strings.ReplaceAll(record, "requested", "other"),
		strings.ReplaceAll(record, "requested", ""),
		strings.ReplaceAll(record, "high", "low"),
		strings.ReplaceAll(record, "]", `,{"model":"other","reasoningEffort":"high"}]`),
	} {
		a, _ := syntheticAppServer(record)
		if model, err := a.checkUsage("one", expected); err == nil || model != "" {
			t.Fatal("unverified model or effort")
		}
	}
}

func TestWindowsCodexMaterialVersion(t *testing.T) {
	s := WindowsCodex{workspace: t.TempDir()}
	if _, err := s.material(); err == nil {
		t.Fatal("empty selection accepted")
	}
	const material = "synthetic\n"
	s.selection.MaterialPath = "输入 数据.txt"
	s.selection.MaterialSHA256 = WorkspaceContentSHA(material)
	path := filepath.Join(s.workspace, s.selection.MaterialPath)
	if err := os.WriteFile(path, []byte(material), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.material(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.material(); err == nil {
		t.Fatal("input replacement accepted")
	}
}
