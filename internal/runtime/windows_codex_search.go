package runtime

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
)

const windowsMissingResearch windowsEventFailure = "missing_search_evidence"

type windowsSearchItem struct {
	CallID string `json:"call_id"`
	Query  string
	Action struct {
		Type, Query string
		Queries     []string
	}
	Results []struct {
		URL   string
		Error json.RawMessage
	}
}

// Code Mode attempts are wrappers only. The paired typed search event,
// never a model-authored list of queries, supplies the evidence.
func (t *windowsTurn) roleTool(event, kind, id, tool string, item windowsSearchItem, at time.Time) error {
	r := t.role
	if r == nil || kind == "tool_call" && tool != "exec" {
		return windowsUnsupportedItem
	}
	if t.gateID != "" || strings.TrimSpace(id) == "" || kind == "web_search" && strings.TrimSpace(item.CallID) == "" {
		return windowsEventOrder
	}
	key := kind + ":" + item.CallID
	previous, seen := r.tools[id]
	if event == "item.started" && !seen {
		r.tools[id] = key
		return nil
	}
	if event != "item.completed" || previous != key {
		return windowsEventOrder
	}
	r.tools[id] = ""
	if kind != "web_search" {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	observation := domain.WindowsCodexSearch{Action: item.Action.Type, At: at, CallSHA256: WorkspaceContentSHA(item.CallID)}
	if slices.ContainsFunc(r.searches, func(s domain.WindowsCodexSearch) bool { return s.CallSHA256 == observation.CallSHA256 }) {
		return windowsEventOrder
	}
	switch item.Action.Type {
	case "search":
		query := strings.TrimSpace(item.Query)
		if query == "" {
			query = strings.TrimSpace(item.Action.Query)
		}
		if query == "" {
			query = strings.TrimSpace(strings.Join(item.Action.Queries, "\n"))
		}
		if query == "" {
			return windowsInvalidFrame
		}
		observation.QuerySHA256 = WorkspaceContentSHA(query)
	case "open_page", "find_in_page":
	case "other":
		// 0.179.0 can emit an additional unclassified action. It does
		// not establish a search or a successful visit to a source.
		return nil
	default:
		return windowsUnsupportedItem
	}
	for _, result := range item.Results {
		if len(result.Error) != 0 && string(result.Error) != "null" {
			continue
		}
		digest := domain.WindowsCodexSourceSHA256(result.URL)
		if digest != "" && !slices.Contains(observation.SourceSHA256, digest) {
			observation.SourceSHA256 = append(observation.SourceSHA256, digest)
		}
	}
	r.searches = append(r.searches, observation)
	t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.web_search", Phase: "finish", Timestamp: at, Attributes: map[string]any{"search": observation}})
	return nil
}

func (r *windowsRoleTurn) readyForGate(id string) bool {
	if _, seen := r.tools[id]; seen {
		return false
	}
	for _, active := range r.tools {
		if active != "" {
			return false
		}
	}
	return true
}
