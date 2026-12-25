package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWindowsFocusCorrectionChain(t *testing.T) {
	b := WindowsDesignBrief{windowsGoal: windowsGoal{Revision: 3, AcceptanceIDs: []string{"A2"}}, Focus: &WindowsFocus{Version: 1}}
	first := WindowsCorrection{WindowsDiagnosis: WindowsDiagnosis{Criterion: "A2", Category: "behavior", Diagnosis: "missing-value", Example: "empty", Expected: "error", Actual: "zero", Evidence: "E1", Change: "reject", Verify: "test"}, ActorUserID: 1, Revision: 3, TaskID: "t1", RunID: "r1", NodeID: "review", Attempt: 1, TargetID: "dev", TargetAttempt: 2}
	first, err := first.check(b, nil)
	if err != nil || first.Streak != 1 {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(first)
	event := RunEvent{RunID: "r1", NodeID: "dev", Type: WindowsCorrectionEvent, Message: string(raw)}
	prior := []WindowsRunHistory{{Run: Run{ID: "r1", Events: []RunEvent{event, event}}}}
	history, err := WindowsCorrectionHistory(prior, Run{ID: "r2"})
	if err != nil || len(history) != 1 {
		t.Fatal("duplicate notification changed history", err)
	}
	second := first
	second.TaskID, second.RunID, second.CandidateSHA = "t2", "r2", "new"
	second.Actual = "same outcome reworded"
	if _, err := second.check(b, history); err == nil {
		t.Fatal("unchanged retry across runs")
	}
	second.Tried = "historical instruction"
	second.Evidence = "E2"
	if _, err := second.check(b, history); err == nil {
		t.Fatal("unchanged method")
	}
	second.Change = "parse before writing"
	corrected, err := second.check(b, history)
	if err != nil || corrected.Streak != 2 || strings.Contains(corrected.Feedback(), "historical") {
		t.Fatal("lost recovery or leaked history", err)
	}
	denied := second
	for _, cat := range []string{"technology", "unknown", ""} {
		denied.Category = cat
		if _, err := denied.check(b, nil); err == nil {
			t.Fatal("unexpected decision", cat)
		}
	}
	second.Diagnosis = "other"
	if ok, err := second.check(b, history); err != nil || ok.Streak != 1 {
		t.Fatal("merged distinct causes")
	}
	f := WindowsDesignFacts{Run: prior[0].Run}
	f.Run.ExecutionContext.ResponsibleUserID = 1
	f.Run.Nodes = map[string]*NodeRun{"dev": {Attempt: 2, Feedback: first.Feedback()}}
	if !f.checkedFeedback("dev", b) {
		t.Fatal("lost targeted correction")
	}
	f.Run.Nodes["dev"].Feedback += " old instruction"
	if f.checkedFeedback("dev", b) {
		t.Fatal("accepted unbound feedback")
	}
}

func TestWindowsRevisionNewDesign(t *testing.T) {
	b := WindowsDesignBrief{Focus: &WindowsFocus{Version: 1, References: []string{"A"}}, windowsGoal: windowsGoal{Revision: 3, BaselineSHA: "old"}}
	prior := []WindowsRunHistory{{Run: Run{ID: "prior", Status: "failed"}, Brief: b}}
	if CheckWindowsRestart(b, prior) == nil {
		t.Fatal("accepted replay as new session")
	}
	b.BaselineSHA = "new"
	if CheckWindowsRestart(b, prior) == nil {
		t.Fatal("accepted a new commit alone")
	}
	b.Focus = &WindowsFocus{Version: 1, References: []string{"A", "B"}}
	if err := CheckWindowsRestart(b, prior); err != nil {
		t.Fatal(err)
	}
}
