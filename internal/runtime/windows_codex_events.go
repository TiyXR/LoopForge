package runtime

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"agentflow/internal/domain"
)

var (
	errWindowsEvents   = errors.New("Windows Codex 未收到唯一有效的回合终态")
	errWindowsRerouted = errors.New("Windows Codex 模型已改道，拒绝继续")
	errWindowsRead     = errors.New("Windows Codex 未证实成功读取本轮材料")
	errWindowsGate     = errors.New("Windows Codex 内置 Gate 提交缺失、重复或与结果不一致")
	errWindowsUsage    = errors.New("Windows Codex 缺少同线程的实际模型或推理等级证据（BLOCKED）")
	errWindowsModel    = errors.New("Windows Codex 实际模型或推理等级与选择不符")
	errWindowsMaterial = errors.New("Windows Codex 输入材料未冻结或已发生变化")
)

// Never forward the CLI transcript. The observer is local and has no
// requested model, so it cannot fill a missing actual model with the request.
type windowsTurn struct {
	observer                     *ProtocolObserver
	sink                         EventSink
	material, path, thread, gate string
	started, finished, read      bool
	usage                        domain.TokenUsage
	failure                      error
}

func newWindowsTurn(material, path string, sink EventSink) *windowsTurn {
	return &windowsTurn{material: material, path: normalizedWindowsPath(path), sink: sink, observer: NewProtocolObserver(domain.ExecutorDefinition{Kind: "codex", Protocol: "jsonl"}, nil)}
}

func normalizedWindowsPath(path string) string {
	return strings.ToLower(strings.ReplaceAll(path, "\\", "/"))
}

func (t *windowsTurn) emit(e domain.TelemetryEvent) {
	if t.sink != nil {
		e.Provider, e.SessionID, e.Message = "codex", t.thread, e.Name
		e.Context.SessionID = t.thread
		t.sink(e)
	}
}

func normalizedMaterial(s string) string {
	return strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\r\n")
}

func (t *windowsTurn) observe(e domain.TelemetryEvent) {
	if e.Name != "process.stdout" {
		if e.Name == "process.finished" && e.Attributes["outputIncomplete"] == true {
			t.failure = errWindowsEvents
		}
		if t.sink != nil && (e.Name == "process.started" || e.Name == "process.finished") {
			e.Message = e.Name
			t.sink(e)
		}
		return
	}
	if t.failure != nil {
		return
	}
	var event struct {
		Type   string
		Thread string `json:"thread_id"`
		Usage  map[string]any
		Item   struct {
			Type, Status, Server, Tool, Message, Phase, Command string
			Exit                                                *int   `json:"exit_code"`
			Output                                              string `json:"aggregated_output"`
			Result                                              *struct{}
			Error                                               *struct{}
			Arguments                                           struct{ Decision, Reason string }
		}
	}
	if json.Unmarshal([]byte(e.Message), &event) != nil || t.finished {
		t.failure = errWindowsEvents
		return
	}
	item := event.Item
	switch event.Type {
	case "thread.started":
		raw, err := hex.DecodeString(strings.ReplaceAll(event.Thread, "-", ""))
		if t.thread != "" || len(event.Thread) != 36 || err != nil || len(raw) != 16 {
			t.failure = errWindowsEvents
			return
		}
		t.thread = event.Thread
		t.emit(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.initialized", Phase: "start"})
	case "turn.started":
		if t.thread == "" || t.started {
			t.failure = errWindowsEvents
			return
		}
		t.started = true
	case "item.started", "item.updated", "item.completed":
		if !t.started {
			t.failure = errWindowsEvents
			return
		}
		if event.Type != "item.completed" {
			return
		}
		switch item.Type {
		case "command_execution":
			if !t.read && item.Status == "completed" && item.Exit != nil && *item.Exit == 0 && t.path != "" && strings.Contains(normalizedWindowsPath(item.Command), t.path) && normalizedMaterial(item.Output) == normalizedMaterial(t.material) {
				t.read = true
				t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.material.read", Phase: "finish", Attributes: map[string]any{"sha256": WorkspaceContentSHA(t.material), "pathMatched": true, "exitCode": 0}})
			}
		case "mcp_tool_call":
			if t.gate != "" || item.Server != gateMCPServerID || item.Tool != "submit_gate_result" || item.Status != "completed" || item.Result == nil || item.Error != nil || item.Arguments.Decision != "pass" || strings.TrimSpace(item.Arguments.Reason) == "" {
				t.failure = errWindowsGate
				return
			}
			t.gate = strings.TrimSpace(item.Arguments.Reason)
		case "agent_message":
			if item.Phase == "" || item.Phase == "final_answer" {
				t.observer.Handle(e)
			}
		case "error":
			t.failure = errWindowsEvents
			if strings.HasPrefix(item.Message, "model rerouted:") {
				t.failure = errWindowsRerouted
			}
		case "file_change", "web_search", "collab_tool_call", "sub_agent_activity":
			t.failure = errWindowsEvents
		}
	case "turn.completed":
		if !t.started {
			t.failure = errWindowsEvents
			return
		}
		t.finished = true
		t.usage = ParseTokenUsage(event.Usage)
		if t.usage.InputTokens <= 0 || t.usage.OutputTokens <= 0 {
			t.failure = errWindowsEvents
		}
	default:
		// Includes turn.failed, top-level error and unknown protocol versions.
		t.failure = errWindowsEvents
	}
}

func (t *windowsTurn) result() (string, error) {
	if t.failure != nil {
		return "", t.failure
	}
	if !t.finished {
		return "", errWindowsEvents
	}
	if !t.read {
		return "", errWindowsRead
	}
	line := t.observer.VisibleOutput()
	if line == "" || len(line) > 4000 || strings.ContainsAny(line, "\r\n\x00") || line != t.gate {
		return "", errWindowsGate
	}
	return line, nil
}

// The billing service's per-thread groups, never a request model or
// a message, provide the actual model and reasoning effort.
func (a *windowsAppServer) checkUsage(thread string, expected domain.WindowsCodexSelection) (string, error) {
	if thread == "" {
		return "", errWindowsUsage
	}
	var response struct {
		ThreadUsage *struct {
			ThreadID string
			Groups   []struct{ Model, ReasoningEffort string }
		}
	}
	if !a.call("account/usage/read", map[string]string{"threadId": thread}, &response) || response.ThreadUsage == nil ||
		response.ThreadUsage.ThreadID != thread || len(response.ThreadUsage.Groups) == 0 {
		return "", errWindowsUsage
	}
	for _, g := range response.ThreadUsage.Groups {
		if g.Model == "" || g.ReasoningEffort == "" {
			return "", errWindowsUsage
		}
		if g.Model != expected.Model || g.ReasoningEffort != expected.Effort {
			return "", errWindowsModel
		}
	}
	return response.ThreadUsage.Groups[0].Model, nil
}
