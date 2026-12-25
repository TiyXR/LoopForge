package runtime

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"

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

// Preserve the task error and expose only a local reason code to telemetry.
type windowsEvidenceError struct {
	error
	detail string
}

func (e windowsEvidenceError) Unwrap() error { return e.error }

var (
	errWindowsCommandOrder = windowsEvidenceError{errWindowsRead, "command_order"}
	errWindowsUsageFields  = windowsEvidenceError{errWindowsUsage, "missing_fields"}
)

// Never forward the CLI transcript. The observer is local and has no
// requested model, so it cannot fill a missing actual model with the request.
type windowsTurn struct {
	observer                     *ProtocolObserver
	sink                         EventSink
	role                         *windowsRoleTurn
	input                        *windowsRoleInput
	decision                     string
	material, path, thread, gate string
	home, command                string
	execID, commandID, gateID    string
	started, finished, read      bool
	execOpen, gateDone, answered bool
	cliSucceeded                 bool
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

var (
	windowsPwsh      = regexp.MustCompile(`(?i)^"[a-z]:\\[^"\r\n]+\\pwsh\.exe" -NoProfile -Command `)
	windowsCodexUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)
)

func (t *windowsTurn) matchesOutput(command, output string) bool {
	want := normalizedMaterial(t.material)
	if normalizedMaterial(output) == want {
		return true
	}
	body, ok := t.stripTempWarning(command, output)
	return ok && normalizedMaterial(body) == want
}

func (t *windowsTurn) stripTempWarning(command, output string) (string, bool) {
	// PowerShell 7 can prepend a misdecoded MXC Temp warning. Match only
	// that exact first line, including this invocation's private HOME.
	line, body, ok := strings.Cut(output, "\r\n")
	if !ok || t.home == "" || !windowsPwsh.MatchString(command) {
		return "", false
	}
	bad := strings.Repeat("\ufffd", 12)
	prefix := "\u05b8" + bad + "\u013f\u00bc \""
	suffix := `}\AC\Temp\" ` + strings.Repeat("\ufffd", 5) + "\u06a3" + bad + "\u013c\ufffd\ufffd\u0421\ufffd"
	path, ok := strings.CutPrefix(line, prefix)
	home, id, found := strings.Cut(path, `\tmp\Packages\sandbox.{`)
	id, end := strings.CutSuffix(id, suffix)
	if !ok || !found || !end || !windowsCodexUUID.MatchString(id) {
		return "", false
	}
	if home != t.home {
		// The CLI decodes GBK output as lossy UTF-8, including the path.
		encoded, err := simplifiedchinese.GBK.NewEncoder().String(t.home)
		if err != nil {
			return "", false
		}
		decoded, err := unicode.UTF8.NewDecoder().String(encoded)
		if err != nil || home != decoded {
			return "", false
		}
	}
	return body, true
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
		if e.Name == "process.finished" {
			t.cliSucceeded = e.Attributes["exitCode"] == 0
			if t.failure == nil && e.Attributes["outputIncomplete"] == true {
				t.failure = windowsOutputIncomplete
			}
		}
		if t.sink != nil && (e.Name == "process.started" || e.Name == "process.finished") {
			if t.role != nil && e.Attributes != nil {
				e.Attributes["windowsStage"] = "codex"
			}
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
		Usage  json.RawMessage
		Item   struct {
			windowsSearchItem
			Changes                                                                 []windowsPatchChange
			ID, Type, Status, Server, Tool, Message, Severity, Phase, Command, Text string
			Exit                                                                    *int    `json:"exit_code"`
			Output                                                                  *string `json:"aggregated_output"`
			Result                                                                  *struct{ IsError bool }
			Error                                                                   *struct{}
			Arguments                                                               domain.GateResult
		}
	}
	if t.finished {
		t.failure = windowsEventOrder
		return
	}
	// encoding/json replaces malformed UTF-8 before returning string fields.
	if t.role != nil && !utf8.ValidString(e.Message) {
		t.failure = windowsInvalidFrame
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
		if t.thread != "" {
			t.failure = windowsEventOrder
			return
		}
		if !windowsCodexUUID.MatchString(event.Thread) {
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
		case "tool_call", "web_search":
			if t.role != nil || item.Type == "web_search" {
				t.failure = t.roleTool(event.Type, item.Type, item.ID, item.Tool, item.windowsSearchItem, e.Timestamp)
				return
			}
			// Code Mode's exec only wraps the one typed command. It cannot
			// provide read evidence or contain a Gate submission.
			if item.Tool != "exec" {
				t.failure = windowsUnsupportedItem
			} else if event.Type == "item.started" && strings.TrimSpace(item.ID) != "" && t.execID == "" && t.commandID == "" {
				t.execID, t.execOpen = item.ID, true
			} else if event.Type == "item.completed" && t.execOpen && item.ID == t.execID && t.read {
				t.execOpen = false
			} else {
				t.failure = windowsEventOrder
			}
		case "file_change":
			t.failure = t.rolePatch(event.Type, item.ID, item.Status, item.Changes)
			return
		case "command_execution":
			if t.role != nil {
				if event.Thread != "" && event.Thread != t.thread {
					t.failure = windowsInvalidThread
					return
				}
				t.failure = t.roleCommand(event.Type, item.ID, item.Command, item.Status, item.Exit, item.Output)
				return
			}
			if event.Type == "item.started" {
				if t.commandID != "" || strings.TrimSpace(item.ID) == "" || item.ID == t.execID || item.Status != "in_progress" {
					t.failure = errWindowsCommandOrder
				} else if !t.matchesMaterial(item.Command) {
					t.failure = windowsEvidenceError{errWindowsRead, "command_path"}
				} else {
					t.commandID, t.command = item.ID, item.Command
				}
				return
			}
			switch {
			case event.Type != "item.completed" || t.read || t.commandID == "" || item.ID != t.commandID:
				t.failure = errWindowsCommandOrder
			case item.Exit != nil && *item.Exit != 0:
				t.failure = windowsEvidenceError{errWindowsRead, "command_exit"}
			case item.Exit == nil || item.Status != "completed":
				t.failure = windowsEvidenceError{errWindowsRead, "command_status"}
			case item.Command != t.command:
				t.failure = windowsEvidenceError{errWindowsRead, "command_changed"}
			case item.Output == nil || !t.matchesOutput(item.Command, *item.Output):
				t.failure = windowsEvidenceError{errWindowsRead, "output_mismatch"}
			default:
				t.read = true
				t.command = ""
				t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.material.read", Phase: "finish", Attributes: map[string]any{"sha256": WorkspaceContentSHA(t.material), "pathMatched": true, "exitCode": 0}})
			}
		case "mcp_tool_call":
			if t.role == nil && (!t.read || t.execOpen) {
				t.failure = windowsEvidenceError{errWindowsRead, "early_gate"}
				return
			}
			decision := item.Arguments.Decision
			if decision == "pass" && t.role != nil && t.role.read != nil && !t.role.readVerified {
				t.failure = errWindowsRead
				return
			}
			valid := decision == "pass" || t.role != nil && (decision == "fail" || decision == "rework")
			if item.Server != gateMCPServerID || item.Tool != "submit_gate_result" || item.Error != nil ||
				!valid || strings.TrimSpace(item.Arguments.Reason) == "" ||
				t.role != nil && (!t.role.readyForGate(item.ID) || !windowsPlainGate(item.Arguments)) {
				t.failure = errWindowsGate
				return
			}
			if event.Type == "item.started" {
				if t.gateID != "" || strings.TrimSpace(item.ID) == "" || item.ID == t.execID || item.ID == t.commandID ||
					item.Status != "in_progress" || item.Result != nil {
					t.failure = errWindowsGate
					return
				}
				t.gateID, t.gate, t.decision = item.ID, item.Arguments.Reason, decision
				return
			}
			if event.Type != "item.completed" || t.gateDone || t.gateID == "" || item.ID != t.gateID ||
				item.Status != "completed" || item.Result == nil || item.Result.IsError ||
				item.Arguments.Reason != t.gate || decision != t.decision {
				t.failure = errWindowsGate
				return
			}
			t.gateDone = true
		case "agent_message":
			if event.Type == "item.completed" && (item.Phase == "" && t.gateDone || item.Phase == "final_answer") {
				answer := strings.TrimRight(item.Text, "\r\n")
				if t.answered || !t.gateDone || t.role == nil && answer != t.gate {
					t.failure = errWindowsGate
					return
				}
				if t.role != nil {
					if err := t.role.acceptAnswer(answer, t.decision, t.gate); err != nil {
						t.failure = err
						return
					}
				} else {
					t.observer.Handle(e)
				}
				t.answered = true
			}
		case "todo_list":
			// The CLI closes progress lists at turn completion, possibly after the Gate.
			// They are neither task results nor proof of a tool execution.
			if t.role == nil {
				t.failure = windowsUnsupportedItem
			}
			return
		case "reasoning":
			return
		default:
			t.failure = windowsUnsupportedItem
		}
	case "turn.completed":
		if !t.started {
			t.failure = windowsEventOrder
			return
		}
		t.finished = true
		usage, ok := windowsTokenCounts(event.Usage)
		if !ok || usage[0] <= 0 || usage[1] <= 0 || usage[0]+usage[1] < 0 {
			t.failure = windowsInvalidUsage
			return
		}
		t.usage = domain.TokenUsage{
			InputTokens: usage[0], OutputTokens: usage[1], TotalTokens: usage[0] + usage[1],
			CacheReadTokens: usage[2], CacheWriteTokens: usage[3], ReasoningTokens: usage[4],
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
	if t.role != nil {
		if !t.cliSucceeded {
			return "", windowsMissingTerminal
		}
		if !t.answered || !t.gateDone || t.role.answer == "" {
			return "", errWindowsGate
		}
		return t.gate, nil
	}
	if !t.read || t.execOpen {
		return "", errWindowsCommandOrder
	}
	line := t.observer.VisibleOutput()
	if !t.answered || line == "" || len(line) > 4000 || strings.ContainsAny(line, "\r\n\x00") || line != t.gate {
		return "", errWindowsGate
	}
	return line, nil
}

// Only an explicit null permits reporting the already verified CLI context
// without server confirmation. Every available group must agree with it.
func (a *windowsAppServer) checkUsage(thread string, proof windowsCodexEvidence) (string, error) {
	if thread == "" || proof.source != windowsCLIContext || proof.model == "" || proof.effort == "" {
		return "", errWindowsUsageFields
	}
	var response map[string]json.RawMessage
	if !a.call(windowsServerUsage, map[string]string{"threadId": thread}, &response) {
		return "", windowsEvidenceError{errWindowsUsage, "rpc_failed"}
	}
	// A successful RPC can explicitly return null. An absent or malformed
	// field is a different failure and cannot establish the actual model.
	var usage *struct {
		ThreadID string
		Groups   []struct{ Model, ReasoningEffort string }
	}
	switch {
	case json.Unmarshal(response["threadUsage"], &usage) != nil:
		return "", errWindowsUsageFields
	case usage == nil:
		return windowsCLIContext, nil
	case usage.ThreadID == "":
		return "", errWindowsUsageFields
	case usage.ThreadID != thread:
		return "", windowsEvidenceError{errWindowsUsage, "thread_mismatch"}
	case usage.Groups == nil:
		return "", errWindowsUsageFields
	case len(usage.Groups) == 0:
		return "", windowsEvidenceError{errWindowsUsage, "empty_groups"}
	}
	for _, g := range usage.Groups {
		if g.Model == "" || g.ReasoningEffort == "" {
			return "", errWindowsUsageFields
		}
		if g.Model != proof.model {
			return "", windowsEvidenceError{errWindowsModel, "model_mismatch"}
		}
		if g.ReasoningEffort != proof.effort {
			return "", windowsEvidenceError{errWindowsModel, "effort_mismatch"}
		}
	}
	return windowsServerUsage, nil
}
