package runtime

import (
	"slices"
	"strings"

	"agentflow/internal/domain"
)

// Only observe the CLI's typed tool events. Never run the command here,
// forward a transcript, or count a model tool as the host's required test.
func (t *windowsTurn) roleCommand(event, id, command, status string, exit *int) error {
	r := t.role
	if t.gateID != "" || strings.TrimSpace(id) == "" || strings.TrimSpace(command) == "" {
		return windowsEventOrder
	}
	digest := WorkspaceContentSHA(command)
	key := "command_execution:" + digest
	previous, seen := r.tools[id]
	if event == "item.started" && !seen && status == "in_progress" && exit == nil {
		r.tools[id] = key
		return nil
	}
	if event != "item.completed" || previous != key || exit == nil || *exit < 0 ||
		!(*exit == 0 && status == "completed" || *exit != 0 && status == "failed") {
		return windowsInvalidFrame
	}
	r.tools[id] = ""
	t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.command", Phase: "finish",
		Attributes: map[string]any{"commandSHA256": digest, "exitCode": *exit}})
	return nil
}

type windowsPatchChange struct{ Path, Kind string }

// The CLI can supply a single completed patch or a start/finish pair. The
// authoritative list of changed files is checked separately against Git.
func (t *windowsTurn) rolePatch(event, id, status string, changes []windowsPatchChange) error {
	r := t.role
	if r == nil || r.Key != "development" || len(r.writable) == 0 {
		return windowsUnsupportedItem
	}
	if t.gateID != "" || strings.TrimSpace(id) == "" || len(changes) == 0 {
		return windowsEventOrder
	}
	for _, change := range changes {
		if change.Kind != "update" || !slices.ContainsFunc(r.writable, func(path string) bool {
			return normalizedWindowsPath(path) == normalizedWindowsPath(change.Path)
		}) {
			return windowsUnsupportedItem
		}
	}
	previous, seen := r.tools[id]
	if event == "item.started" && !seen && status == "in_progress" {
		r.tools[id] = "file_change"
		return nil
	}
	if event != "item.completed" || seen && previous != "file_change" || status != "completed" && status != "failed" {
		return windowsInvalidFrame
	}
	r.tools[id] = ""
	t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.file_change", Phase: "finish",
		Attributes: map[string]any{"status": status, "count": len(changes)}})
	return nil
}
