package repo

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestWindowsRoleOutputSchema(t *testing.T) {
	q := newWindowsQueue(t)
	f, err := q.WindowsDesignFacts(q.run.ID)
	q.check(err)
	machine := *q.run.ExecutionContext.WindowsCodex
	_, err = f.FreezeRoleSelection(machine)
	q.check(err)

	reject := func(name, id, schema string) {
		t.Run(name, func(t *testing.T) {
			a := f.Agents[id]
			if !json.Valid([]byte(schema)) || schema == a.WindowsOutputSchema {
				t.Fatal("expected a changed, well-formed schema")
			}
			bad := a
			bad.WindowsOutputSchema = schema
			if err := q.PutAgent(bad); err == nil {
				t.Error("saved an incompatible output contract")
			}
			if got, ok := q.Agent(id); !ok || got.WindowsOutputSchema != a.WindowsOutputSchema {
				t.Error("rejected save changed the stored contract")
			}
			// A legacy record can predate save validation.
			legacy := f
			legacy.Agents = maps.Clone(f.Agents)
			legacy.Agents[id] = bad
			if _, err := legacy.FreezeRoleSelection(machine); err == nil {
				t.Error("preflight accepted the incompatible output contract")
			}
		})
	}
	// A closed schema can still be incomplete, even with every property required.
	for id, a := range f.Agents {
		var root map[string]any
		q.check(json.Unmarshal([]byte(a.WindowsOutputSchema), &root))
		p := root["properties"].(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(p)) {
			value := p[key]
			delete(p, key)
			root["required"] = slices.Sorted(maps.Keys(p))
			reject(id+"/missing-"+key, id, string(mustJSON(root)))
			p[key] = value
		}
		p["extra"] = p["summary"]
		root["required"] = slices.Sorted(maps.Keys(p))
		reject(id+"/extra", id, string(mustJSON(root)))
	}
	for _, c := range []struct{ role, name, from, to string }{
		{"requirement", "revision", `"revision":{"type":"integer"}`, `"revision":{"type":"string"}`},
		{"requirement", "nullable-list", `"type":"array"`, `"type":["array","null"]`},
		{"requirement", "list-items", `"items":{"type":"string"}`, `"items":{"type":"integer"}`},
		{"requirement", "criteria-required", `["expected","id"]`, `["id","id"]`},
		{"requirement", "criteria-extra", `"items":{"additionalProperties":false`, `"items":{"additionalProperties":true`},
		{"design", "source-key", `"license"`, `"licence"`},
		{"design", "source-type", `"url":{"type":"string"}`, `"url":{"type":["string","null"]}`},
		{"design", "decision-type", `["string","null"]`, `"string"`},
		{"design", "decision-null", `"reuse",null`, `"reuse","null"`},
		{"design", "decision-duplicate", `"implement","configure"`, `"configure","configure"`},
		{"change", "candidate", `["string","null"]`, `"string"`},
		{"change", "role", `["development"]`, `["review"]`},
		{"review", "candidate", `"candidateSha":{"type":"string"}`, `"candidateSha":{"type":["string","null"]}`},
		{"review", "digest", `["string","null"]`, `["integer","null"]`},
		{"review", "verdict", `"BLOCKED"`, `"SKIPPED"`},
		{"review", "blocker", `"returnTo"`, `"route"`},
		{"test-report", "exit", `["integer","null"]`, `"integer"`},
		{"test-report", "counterexample", `"counterexample":{"type":["string","null"]}`, `"counterexample":{"type":"string"}`},
		{"test-report", "status", `"NOT_RUN",`, ``},
		{"test-report", "case", `"commandOrJob"`, `"command"`},
		{"test-report", "duplicate", `"type":"integer"`, `"type":"string","type":"integer"`},
	} {
		id := "role-" + c.role
		reject(id+"/"+c.name, id, strings.ReplaceAll(f.Agents[id].WindowsOutputSchema, c.from, c.to))
	}
}

func TestWindowsRoleOutputSchemaOrder(t *testing.T) {
	q := newWindowsQueue(t)
	a, _ := q.Agent("role-design")
	raw := strings.NewReplacer(
		`["string","null"]`, `["null","string"]`,
		`["implement","configure","reuse",null]`, `[null,"reuse","configure","implement"]`,
		`"required":["acceptanceIds","allowedFiles"`, `"required":["allowedFiles","acceptanceIds"`,
	).Replace(a.WindowsOutputSchema) + "\n"
	a.WindowsOutputSchema = raw
	q.check(q.PutAgent(a))
	if got, ok := q.Agent(a.ID); !ok || got.WindowsOutputSchema != raw {
		t.Fatal("save changed the project's schema bytes")
	}
}
