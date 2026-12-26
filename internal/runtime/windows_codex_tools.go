package runtime

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"agentflow/internal/domain"
)

// Only observe the CLI's typed tool events. Never run the command here,
// forward a transcript, or count a model tool as the host's required test.
func (t *windowsTurn) roleCommand(event, id, command, status string, exit *int, output *string) error {
	r := t.role
	if t.gateID != "" || strings.TrimSpace(id) == "" || strings.TrimSpace(command) == "" {
		return windowsEventOrder
	}
	digest := WorkspaceContentSHA(command)
	key := "command_execution:" + digest
	previous, seen := r.tools[id]
	if event == "item.started" && !seen && status == "in_progress" && exit == nil {
		r.commandStarted = true
		r.tools[id] = key
		return nil
	}
	if event != "item.completed" || previous != key || exit == nil || *exit < 0 || output == nil ||
		!(*exit == 0 && status == "completed" || *exit != 0 && status == "failed") {
		return windowsInvalidFrame
	}
	r.tools[id] = ""
	attrs := map[string]any{
		"commandSHA256": digest, "callSHA256": WorkspaceContentSHA(t.thread + "\x00" + id), "exitCode": *exit,
		"outputSHA256": WorkspaceContentSHA(*output), "outputBytes": len(*output),
	}
	if r.read != nil && *exit == 0 {
		t.verifyRead(command, *output, attrs)
	}
	t.emit(domain.TelemetryEvent{Category: "tool", Name: "codex.command", Phase: "finish", Attributes: attrs})
	return nil
}

// The selector is relative to the bound service. Only the exact command
// (optionally quoted by the CLI's pwsh wrapper) proves its path and range.
func (t *windowsTurn) verifyRead(command, output string, attrs map[string]any) {
	r := t.role
	if command != r.readCommand {
		prefix := windowsPwsh.FindString(command)
		if prefix == "" || command != prefix+"\""+r.readCommand+"\"" {
			return
		}
	}
	if body, ok := t.stripTempWarning(command, output); ok {
		output = body
	}
	text, ok := windowsReadText(output, r.read.EndLine-r.read.StartLine+1)
	if !ok || WorkspaceContentSHA(text) != r.read.SHA256 {
		return
	}
	r.readVerified = true
	attrs["readPathSHA256"] = WorkspaceContentSHA(r.read.Path)
	attrs["readStartLine"], attrs["readEndLine"] = r.read.StartLine, r.read.EndLine
	attrs["readBytes"], attrs["readSHA256"] = len(text), r.read.SHA256
}

// Only the shell's line terminator is optional. Each element represents
// exactly one selected line. Decode into pointers to distinguish null from "".
func windowsReadText(output string, count int) (string, bool) {
	if line, ok := strings.CutSuffix(output, "\n"); ok {
		output = strings.TrimSuffix(line, "\r")
	}
	if strings.TrimSpace(output) != output {
		return "", false
	}
	for _, c := range output {
		if c < ' ' || c > unicode.MaxASCII {
			return "", false
		}
	}
	var lines []*string
	if json.Unmarshal([]byte(output), &lines) != nil || len(lines) != count {
		return "", false
	}
	var b strings.Builder
	for i, line := range lines {
		if line == nil || strings.ContainsAny(*line, "\r\n") {
			return "", false
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(*line)
	}
	text := b.String()
	return text, strings.TrimSpace(text) != ""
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
