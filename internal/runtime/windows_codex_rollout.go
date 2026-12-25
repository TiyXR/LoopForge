package runtime

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"agentflow/internal/domain"
)

const (
	windowsCLIContext  = "codex/turn_context"
	windowsServerUsage = "account/usage/read"
)

type windowsCodexEvidence struct {
	model, effort, source string
}

// The five counters shared by exec --json and the 0.179.0 rollout. A
// missing counter is not a reported zero. Only the rollout has total_tokens.
func windowsTokenCounts(raw json.RawMessage) (counts [5]int64, ok bool) {
	var fields map[string]*int64
	if json.Unmarshal(raw, &fields) != nil {
		return counts, false
	}
	for i, key := range [...]string{"input_tokens", "output_tokens", "cached_input_tokens", "cache_write_input_tokens", "reasoning_output_tokens"} {
		n := fields[key]
		if n == nil || *n < 0 {
			return counts, false
		}
		counts[i] = *n
	}
	return counts, true
}

// Read only this exec thread in its disposable HOME, after the CLI exits
// and before cleanup. Never return file names, transcript text or parse errors.
func (t *windowsTurn) checkRollout(expected domain.WindowsCodexSelection) (windowsCodexEvidence, error) {
	var none windowsCodexEvidence
	missing := windowsEvidenceError{errWindowsUsage, "rollout_file"}
	if !windowsCodexUUID.MatchString(t.thread) || !filepath.IsAbs(t.home) {
		return none, missing
	}
	root, err := os.OpenRoot(t.home)
	if err != nil {
		return none, missing
	}
	defer root.Close()
	paths, err := fs.Glob(root.FS(), ".codex/sessions/????/??/??/rollout-*-"+t.thread+".jsonl")
	if err != nil || len(paths) != 1 {
		return none, missing
	}
	path := filepath.FromSlash(paths[0])
	if rejectWorkspaceSymlinks(root, path) != nil {
		return none, missing
	}
	file, err := root.Open(path)
	if err != nil {
		return none, missing
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 4<<20)
	invalid := windowsEvidenceError{errWindowsUsage, "rollout_invalid"}
	inconsistent := windowsEvidenceError{errWindowsUsage, "rollout_usage"}
	var proof windowsCodexEvidence
	var turn string
	var meta, settings, complete bool
	seen := make(map[string]bool)
	var sum [5]int64
	for scanner.Scan() {
		var row struct {
			Type    string
			Payload json.RawMessage
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil || row.Type == "" || len(row.Payload) == 0 || row.Payload[0] != '{' {
			return none, invalid
		}
		if !meta && row.Type != "session_meta" || complete {
			return none, invalid
		}
		// Ignore model content and tool data. Only the CLI's typed records
		// can establish the execution context and its response attribution.
		switch row.Type {
		case "response_item", "world_state", "retained_context", "security_risk_score", "dynamic_tools_updated":
			continue
		case "session_meta", "event_msg", "turn_context", "token_usage_record":
		default:
			return none, invalid
		}
		var p struct {
			Type, ID, Source, Model, Effort string
			Version                         string `json:"cli_version"`
			Session                         string `json:"session_id"`
			Thread                          string `json:"thread_id"`
			Turn                            string `json:"turn_id"`
			Root                            string `json:"root_turn_id"`
			Response                        string `json:"response_id"`
			Answer                          string `json:"last_agent_message"`
			Settings                        struct {
				Model  string
				Effort string `json:"reasoning_effort"`
			} `json:"thread_settings"`
			Error, Usage json.RawMessage
			TurnUsage    json.RawMessage `json:"turn_token_usage"`
			ThreadUsage  json.RawMessage `json:"thread_token_usage"`
		}
		if json.Unmarshal(row.Payload, &p) != nil {
			return none, invalid
		}
		switch row.Type {
		case "session_meta":
			if meta || p.ID != t.thread || p.Session != t.thread || p.Source != "exec" || p.Version != windowsCodexVersion {
				return none, windowsEvidenceError{errWindowsUsage, "rollout_session"}
			}
			meta = true
		case "event_msg":
			switch p.Type {
			case "task_started":
				if turn != "" || strings.TrimSpace(p.Turn) == "" || p.Root != p.Turn {
					return none, invalid
				}
				turn = p.Turn
			case "task_complete":
				answer := t.gate
				if t.role != nil {
					answer = t.role.answer
				}
				if turn == "" || p.Turn != turn || p.Root != turn || len(seen) == 0 || len(p.Error) > 0 && string(p.Error) != "null" ||
					answer == "" || strings.TrimRight(p.Answer, "\r\n") != answer {
					return none, windowsEvidenceError{errWindowsUsage, "rollout_completion"}
				}
				complete = true
			case "model_reroute":
				return none, errWindowsRerouted
			case "thread_settings_applied":
				// A durable settings checkpoint can expose a change, but it
				// cannot supply a missing per-turn model or effort.
				if settings || p.Thread != t.thread || proof.model == "" {
					return none, invalid
				}
				if p.Settings.Model != proof.model || p.Settings.Effort != proof.effort {
					return none, windowsEvidenceError{errWindowsModel, "rollout_settings_mismatch"}
				}
				settings = true
			case "item_completed":
				if turn == "" || p.Thread != t.thread || p.Turn != turn {
					return none, invalid
				}
			case "patch_apply_end":
				if t.role == nil || t.role.Key != "development" || len(t.role.writable) == 0 {
					return none, invalid
				}
			case "web_search_end":
				if t.role == nil || len(t.role.searches) == 0 {
					return none, invalid
				}
			case "token_count", "agent_message", "user_message", "agent_reasoning", "agent_reasoning_raw_content", "mcp_tool_call_end":
			default:
				return none, invalid
			}
		case "turn_context":
			if turn == "" || p.Turn != turn || p.Root != turn || proof.model != "" || p.Model == "" || p.Effort == "" {
				return none, windowsEvidenceError{errWindowsUsage, "rollout_context"}
			}
			if p.Model != expected.Model || p.Effort != expected.Effort {
				return none, windowsEvidenceError{errWindowsModel, "rollout_context_mismatch"}
			}
			proof = windowsCodexEvidence{model: p.Model, effort: p.Effort, source: windowsCLIContext}
		case "token_usage_record":
			if proof.model == "" || p.Thread != t.thread || p.Session != t.thread || p.Turn != turn || p.Root != turn ||
				strings.TrimSpace(p.Response) == "" || seen[p.Response] || p.Model == "" {
				return none, windowsEvidenceError{errWindowsUsage, "rollout_response"}
			}
			if p.Model != proof.model {
				return none, windowsEvidenceError{errWindowsModel, "rollout_model_mismatch"}
			}
			seen[p.Response] = true
			usage, ok := windowsTokenCounts(p.Usage)
			cumulative, turnOK := windowsTokenCounts(p.TurnUsage)
			total, threadOK := windowsTokenCounts(p.ThreadUsage)
			if !ok || !turnOK || !threadOK || cumulative != total {
				return none, inconsistent
			}
			for i, n := range usage {
				if cumulative[i]-sum[i] != n {
					return none, inconsistent
				}
			}
			sum = cumulative
		}
	}
	if scanner.Err() != nil || !complete {
		return none, invalid
	}
	if sum != [5]int64{t.usage.InputTokens, t.usage.OutputTokens, t.usage.CacheReadTokens, t.usage.CacheWriteTokens, t.usage.ReasoningTokens} {
		return none, inconsistent
	}
	return proof, nil
}
