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
	if r == nil || kind == "tool_call" && tool != "exec" && tool != "update_plan" {
		return windowsUnsupportedItem
	}
	if t.gateID != "" || strings.TrimSpace(id) == "" || kind == "web_search" && strings.TrimSpace(item.CallID) == "" {
		return windowsEventOrder
	}
	key := kind + ":" + tool + ":" + item.CallID
	previous, seen := r.tools[id]
	// CLI 0.179.0 emits a bare completed item for a raw function
	// without a typed item. A plan is progress only, never evidence.
	if !seen && kind == "tool_call" && tool == "update_plan" && event == "item.completed" {
		r.tools[id] = ""
		return nil
	}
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
	if r.calls == nil {
		r.calls = make(map[string]bool)
	}
	if r.calls[observation.CallSHA256] {
		return windowsEventOrder
	}
	r.calls[observation.CallSHA256] = true
	switch item.Action.Type {
	case "search":
		// The top-level query may be a display label for a batch.
		queries := item.Action.Queries
		if len(queries) == 0 {
			queries = []string{item.Action.Query}
			if strings.TrimSpace(queries[0]) == "" {
				queries[0] = item.Query
			}
		}
		for _, q := range queries {
			if strings.TrimSpace(q) == "" {
				return windowsInvalidFrame
			}
			observation.QuerySHA256 = append(observation.QuerySHA256, WorkspaceContentSHA(strings.TrimSpace(q)))
		}
		// A list of search hits is not a visit. Do not forward those URLs.
		item.Results = nil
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
