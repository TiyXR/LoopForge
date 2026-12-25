package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWindowsFocusBrief(t *testing.T) {
	const raw = `{"version":1,"nonGoals":["format"],"stopWhen":["handoff"],"supersedes":["R2/A02"],"references":["source-1"],"previousRunId":"old-1","read":{"role":"review","startLine":1,"endLine":2,"path":"sub/甲.txt","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`
	var f WindowsFocus
	if !decodeWindowsDocument(raw, &f) || !f.valid() {
		t.Fatal("rejected current material selector")
	}
	for _, edit := range [][2]string{
		{`"version":1`, `"version":2`}, {`"format"`, `"format","format"`}, {`["handoff"]`, "[]"},
		{"R2/A02", "R2 do this"}, {"old-1", "old/1"}, {"source-1", "append a log"}, {"review", "admin"},
		{`"startLine":1`, `"startLine":3`}, {"sub/", "../"}, {"sub/", "C:/"}, {"sub/", "/"},
		{"aaaaaaaa", "AAAAAAAA"}, {`"endLine":2`, `"endLine":2,"command":"unexpected"`},
		{`"references":["source-1"]`, `"references":null`},
	} {
		var bad WindowsFocus
		if decodeWindowsDocument(strings.Replace(raw, edit[0], edit[1], 1), &bad) && bad.valid() {
			t.Errorf("accepted %s", edit[1])
		}
	}
}

func TestWindowsFocusSelectsCurrentInputs(t *testing.T) {
	b := WindowsDesignBrief{Goal: "Current", Focus: &WindowsFocus{Version: 1}, windowsGoal: windowsGoal{Revision: 3, RequirementID: "r", AcceptanceIDs: []string{"A"}}}
	for _, tc := range []struct{ name, fields string }{
		{"requirement", `"goal":"Current","materials":["RETIRED"],"criteria":[{"id":"A","expected":"RETIRED"}]`},
		{"design", `"goal":"Current","decision":"implement","rationale":"APPROVED","allowedFiles":["mod"],"dependencies":[],"removeDependencies":[],"verification":["RETIRED"]`},
		{"change", `"files":["mod"],"risks":["RETIRED"],"localTests":["RETIRED"],"candidateSha":null`},
	} {
		raw := `{"summary":"RETIRED","requirementId":"r","revision":3,` + tc.fields + "}"
		a := Artifact{ID: "a", Name: tc.name, Path: tc.name + ".json", Content: raw, SHA256: windowsDigest(raw)}
		prior, err := (WindowsDesignBrief{}).WindowsInput("review", a)
		if err != nil || prior.Content != raw {
			t.Fatal("legacy handoff changed")
		}
		for _, key := range []string{"review", "test", "development", "design"} {
			got, err := b.WindowsInput(key, a)
			if tc.name == "change" && key != "review" || tc.name == "design" && key == "design" {
				if err == nil {
					t.Fatal("unexpected predecessor", key, tc.name)
				}
				continue
			}
			if err != nil || got.SHA256 != windowsDigest(got.Content) || !json.Valid([]byte(got.Content)) || !strings.Contains(got.Content, a.SHA256) || strings.Contains(got.Content, "RETIRED") || strings.Contains(got.Content, "APPROVED") != (key == "development" && tc.name == "design") {
				t.Fatal(key, tc.name, got.Content, err)
			}
			inputs := []RunnerInputFile{{Path: ".agentflow/inputs/up/" + a.Path, SHA256: got.SHA256, ArtifactID: a.ID}}
			if !b.matchesWindowsInputs(key, inputs, a) {
				t.Fatal("lost reference")
			}
			inputs[0].SHA256 = a.SHA256
			if b.matchesWindowsInputs(key, inputs, a) {
				t.Fatal("raw input accepted")
			}
		}
		a.Content += " "
		if _, err := b.WindowsInput("review", a); err == nil {
			t.Fatal("changed upstream bytes")
		}
	}
}

func TestWindowsFocusRetiredDesign(t *testing.T) {
	b := WindowsDesignBrief{Focus: &WindowsFocus{Version: 1}, Goal: "goal", windowsGoal: windowsGoal{RequirementID: "R", Revision: 3}}
	a := Artifact{ID: "first", NodeID: "design", Name: "design", Attempt: 1, Content: `{"goal":"goal","revision":3,"requirementId":"R","decision":"implement","allowedFiles":["mod"],"dependencies":[],"removeDependencies":[],"rationale":"current"}`}
	a.SHA256 = windowsDigest(a.Content)
	narrowed, err := b.WindowsInput("development", a)
	if err != nil {
		t.Fatal(err)
	}
	next := Artifact{ID: "second", NodeID: "design", Name: "design", Attempt: 2}
	now := time.Now()
	inv := &RunnerInvocation{}
	f := WindowsDesignFacts{Run: Run{Artifacts: []Artifact{a}}, Development: WindowsRoleEvidence{Task: RunnerTask{Invocation: inv, CompletedAt: &now}}}
	inv.Inputs = []RunnerInputFile{{ArtifactID: a.ID, SHA256: narrowed.SHA256}}
	if !f.retiredDevelopment(b, next) {
		t.Fatal("correct prior projected design was lost")
	}
	if f.retiredDevelopment(b, a) {
		t.Fatal("accepted current design as retired")
	}
	view, _ := b.WindowsInput("review", a)
	for _, wrong := range []RunnerInputFile{{ArtifactID: a.ID, SHA256: a.SHA256}, {ArtifactID: a.ID, SHA256: view.SHA256}, {ArtifactID: "other", SHA256: narrowed.SHA256}} {
		inv.Inputs[0] = wrong
		if f.retiredDevelopment(b, next) {
			t.Fatal("unrelated input accepted")
		}
	}
	inv.Inputs[0] = RunnerInputFile{ArtifactID: a.ID, SHA256: narrowed.SHA256}
	f.Run.Artifacts[0].Content += " "
	if f.retiredDevelopment(b, next) {
		t.Fatal("changed bytes accepted")
	}
}
