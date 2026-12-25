package runtime

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"agentflow/internal/domain"
)

var (
	ErrWindowsEventDelivery = errors.New("Windows Codex 事件未完整送达，无法核验本次调用")
	errWindowsEvents        = errors.New("Windows Codex 未收到唯一有效的回合终态")
	errWindowsRerouted      = errors.New("Windows Codex 模型已改道，拒绝继续")
	errWindowsRead          = errors.New("Windows Codex 未证实成功读取本轮材料")
	errWindowsGate          = errors.New("Windows Codex 内置 Gate 提交缺失、重复或与结果不一致")
	errWindowsUsage         = errors.New("Windows Codex 缺少同线程的实际模型或推理等级证据（BLOCKED）")
	errWindowsModel         = errors.New("Windows Codex 实际模型或推理等级与选择不符")
	errWindowsMaterial      = errors.New("Windows Codex 输入材料未冻结或已发生变化")
)

// Only locally defined categories reach model.error. Keep the existing task
// error and errors.Is contract without retaining the rejected frame.
type windowsEventFailure string

const (
	windowsMalformedJSON    windowsEventFailure = "invalid_json"
	windowsInvalidFrame     windowsEventFailure = "invalid_event_shape"
	windowsInvalidThread    windowsEventFailure = "invalid_thread"
	windowsEventOrder       windowsEventFailure = "event_order"
	windowsTopLevelError    windowsEventFailure = "top_level_error"
	windowsTurnFailed       windowsEventFailure = "turn_failed"
	windowsItemError        windowsEventFailure = "item_error"
	windowsUnknownEvent     windowsEventFailure = "unknown_event"
	windowsUnsupportedItem  windowsEventFailure = "unsupported_item"
	windowsInvalidUsage     windowsEventFailure = "invalid_usage"
	windowsOutputIncomplete windowsEventFailure = "output_incomplete"
	windowsMissingTerminal  windowsEventFailure = "missing_terminal"
)

func (windowsEventFailure) Error() string { return errWindowsEvents.Error() }
func (windowsEventFailure) Unwrap() error { return errWindowsEvents }

// Never forward the CLI transcript. The observer is local and has no
// requested model, so it cannot fill a missing actual model with the request.
type windowsTurn struct {
	observer                     *ProtocolObserver
	sink                         EventSink
	material, path, thread, gate string
	started, finished, read      bool
	commandStarted, answered     bool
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
	return strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

// Require a complete relative path operand. Substrings such as
// backup/<file> or <file>.bak are not read evidence. MXC enforces access.
func (t *windowsTurn) matchesMaterial(command string) bool {
	if t.path == "" {
		return false
	}
	before, after, found := strings.Cut(normalizedWindowsPath(command), t.path)
	before = strings.TrimSuffix(before, "./")
	return found && !strings.Contains(after, t.path) &&
		(before == "" || strings.ContainsAny(before[len(before)-1:], " \t'\"(")) &&
		(after == "" || strings.ContainsAny(after[:1], " \t'\")"))
}

func (t *windowsTurn) observe(e domain.TelemetryEvent) {
	if e.Name != "process.stdout" {
		if e.Name == "process.finished" && t.failure == nil && e.Attributes["outputIncomplete"] == true {
			t.failure = windowsOutputIncomplete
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
			Type, Status, Server, Tool, Message, Severity, Phase, Command, Text string
			Exit                                                                *int   `json:"exit_code"`
			Output                                                              string `json:"aggregated_output"`
			Result                                                              *struct{}
			Error                                                               *struct{}
			Arguments                                                           struct{ Decision, Reason string }
		}
	}
	if t.finished {
		t.failure = windowsEventOrder
		return
	}
	if err := json.Unmarshal([]byte(e.Message), &event); err != nil {
		t.failure = windowsInvalidFrame
		if _, syntax := err.(*json.SyntaxError); syntax {
			t.failure = windowsMalformedJSON
		}
		return
	}
	item := event.Item
	switch event.Type {
	case "thread.started":
		raw, err := hex.DecodeString(strings.ReplaceAll(event.Thread, "-", ""))
		if t.thread != "" {
			t.failure = windowsEventOrder
			return
		}
		if len(event.Thread) != 36 || err != nil || len(raw) != 16 {
			t.failure = windowsInvalidThread
			return
		}
		t.thread = event.Thread
		t.emit(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.initialized", Phase: "start"})
	case "turn.started":
		if t.thread == "" || t.started {
			t.failure = windowsEventOrder
			return
		}
		t.started = true
	case "item.started", "item.updated", "item.completed":
		// Config warnings may precede thread startup. In 0.179.0 only
		// explicit warnings have this severity. A reroute always fails.
		if item.Type == "error" && event.Type == "item.completed" {
			if strings.HasPrefix(item.Message, "model rerouted:") {
				t.failure = errWindowsRerouted
			} else if item.Severity != "warning" {
				t.failure = windowsItemError
			}
			return
		}
		if !t.started {
			t.failure = windowsEventOrder
			return
		}
		switch item.Type {
		case "command_execution", "mcp_tool_call", "agent_message", "reasoning":
		default:
			t.failure = windowsUnsupportedItem
			return
		}
		if event.Type == "item.started" && item.Type == "command_execution" {
			if t.commandStarted || t.read || t.gate != "" {
				t.failure = errWindowsRead
			}
			t.commandStarted = true
		}
		if event.Type != "item.completed" {
			return
		}
		switch item.Type {
		case "command_execution":
			if t.read || item.Status != "completed" || item.Exit == nil || *item.Exit != 0 || !t.matchesMaterial(item.Command) ||
				normalizedMaterial(item.Output) != normalizedMaterial(t.material) {
				t.failure = errWindowsRead
				return
			}
			t.read = true
			t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.material.read", Phase: "finish", Attributes: map[string]any{"sha256": WorkspaceContentSHA(t.material), "pathMatched": true, "exitCode": 0}})
		case "mcp_tool_call":
			if !t.read {
				t.failure = errWindowsRead
				return
			}
			if t.gate != "" || item.Server != gateMCPServerID || item.Tool != "submit_gate_result" || item.Status != "completed" || item.Result == nil || item.Error != nil || item.Arguments.Decision != "pass" || strings.TrimSpace(item.Arguments.Reason) == "" {
				t.failure = errWindowsGate
				return
			}
			t.gate = item.Arguments.Reason
		case "agent_message":
			if item.Phase == "" && t.gate != "" || item.Phase == "final_answer" {
				if t.answered || t.gate == "" || strings.TrimRight(item.Text, "\r\n") != t.gate {
					t.failure = errWindowsGate
					return
				}
				t.answered = true
				t.observer.Handle(e)
			}
		}
	case "turn.completed":
		if !t.started {
			t.failure = windowsEventOrder
			return
		}
		t.finished = true
		t.usage = ParseTokenUsage(event.Usage)
		if t.usage.InputTokens <= 0 || t.usage.OutputTokens <= 0 {
			t.failure = windowsInvalidUsage
		}
	case "error":
		t.failure = windowsTopLevelError
	case "turn.failed":
		t.failure = windowsTurnFailed
	default:
		t.failure = windowsUnknownEvent
	}
}

func (t *windowsTurn) result() (string, error) {
	if t.failure != nil {
		return "", t.failure
	}
	if !t.finished {
		return "", windowsMissingTerminal
	}
	if !t.read {
		return "", errWindowsRead
	}
	line := t.observer.VisibleOutput()
	if !t.answered || line == "" || len(line) > 4000 || strings.ContainsAny(line, "\r\n\x00") || line != t.gate {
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
