package domain

import (
	"encoding/json"
	"reflect"
	"slices"
)

// ValidWindowsOutputSchema checks the project's closed contract against the
// same types used to read the artifacts. Keep the original schema for the CLI
// and the frozen selection, including its field order and whitespace.
func (a AgentDefinition) ValidWindowsOutputSchema() bool {
	key := WindowsRoleKey(a)
	var schema map[string]any
	return key != "" && decodeWindowsReport(a.WindowsOutputSchema, &schema) &&
		windowsOutputObject(schema, windowsRoleArtifacts[key].output, key)
}

func windowsOutputObject(schema map[string]any, t reflect.Type, role string) bool {
	props, ok := schema["properties"].(map[string]any)
	required, listed := schema["required"].([]any)
	if len(schema) != 4 || schema["type"] != "object" || schema["additionalProperties"] != false ||
		!ok || !listed || len(required) != len(props) {
		return false
	}
	for _, field := range reflect.VisibleFields(t) {
		if !field.IsExported() {
			continue // VisibleFields also returns the embedded structs themselves.
		}
		name := field.Tag.Get("json")
		p, _ := props[name].(map[string]any)
		if name == "" || !slices.Contains(required, any(name)) || !windowsOutputField(p, field.Type, name, role) {
			return false
		}
		delete(props, name)
	}
	return len(props) == 0
}

// The only sets in these contracts contain distinct strings and JSON null.
func windowsOutputSet(raw any, want ...any) bool {
	got, ok := raw.([]any)
	if !ok || len(got) != len(want) {
		return false
	}
	for _, value := range want {
		if !slices.Contains(got, value) {
			return false
		}
	}
	return true
}

func windowsOutputField(p map[string]any, t reflect.Type, name, role string) bool {
	// A blocked design can report null. A passing design still requires
	// a concrete decision in checkResult.
	switch name {
	case "role":
		return len(p) == 2 && p["type"] == "string" && windowsOutputSet(p["enum"], role)
	case "decision":
		return len(p) == 2 && windowsOutputSet(p["type"], "string", "null") &&
			windowsOutputSet(p["enum"], "reuse", "configure", "implement", nil)
	case "verdict":
		return len(p) == 2 && p["type"] == "string" && windowsOutputSet(p["enum"], "PASS", "FAIL", "BLOCKED")
	case "status":
		return len(p) == 2 && p["type"] == "string" && windowsOutputSet(p["enum"], "PASS", "FAIL", "SKIPPED", "NOT_RUN", "BLOCKED")
	}
	// The report readers use RawMessage to distinguish a required null
	// (candidateSha, configurationDigest, counterexample) from an absent key.
	switch t {
	case reflect.TypeFor[json.RawMessage]():
		return len(p) == 1 && windowsOutputSet(p["type"], "string", "null")
	case reflect.TypeFor[*int]():
		return len(p) == 1 && windowsOutputSet(p["type"], "integer", "null")
	}
	switch t.Kind() {
	case reflect.String:
		return len(p) == 1 && p["type"] == "string"
	case reflect.Int:
		return len(p) == 1 && p["type"] == "integer"
	case reflect.Slice:
		items, _ := p["items"].(map[string]any)
		return len(p) == 2 && p["type"] == "array" && windowsOutputField(items, t.Elem(), "", role)
	case reflect.Struct:
		return windowsOutputObject(p, t, role)
	}
	return false
}
