package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWindowsRolePublishedBrief(t *testing.T) {
	const raw = `{"ruleId":"rule","ruleSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","ruleVersion":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","requirementId":"R","revision":1,"repository":"repo","baselineSha":"cccccccccccccccccccccccccccccccccccccccc","taskBranch":"codex/reader","configuration":" delimiter=, ","service":"reader","goal":"read","acceptanceIds":["A"],"allowedFiles":[],"dependencies":[],"removeDependencies":[]}`
	brief, err := ParseWindowsDesignBrief(raw)
	if err != nil || brief.Configuration != " delimiter=, " || brief.TaskBranch != "codex/reader" {
		t.Fatalf("valid configuration lost: %v", err)
	}
	if _, err := ParseWindowsDesignBrief(strings.Replace(raw, `"configuration":" delimiter=, ",`, "", 1)); err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{"main", "codex/", "refs/heads/codex/reader", "codex/../other", "codex/with space", "codex/file.lock", "codex/.hidden", "codex/x@{1}"} {
		if _, err := ParseWindowsDesignBrief(strings.Replace(raw, "codex/reader", branch, 1)); err == nil {
			t.Errorf("invalid branch %q", branch)
		}
	}
	for _, edit := range [][2]string{
		{`"taskBranch":"codex/reader",`, ""},
		{`"ruleId"`, `"taskBranch":"codex/other","ruleId"`},
		{`" delimiter=, "`, "null"},
		{`"service"`, `"unknown":"injected","service"`},
		{`"repo"`, `" repo "`},
	} {
		if _, err := ParseWindowsDesignBrief(strings.Replace(raw, edit[0], edit[1], 1)); err == nil {
			t.Errorf("invalid brief field %q", edit[0])
		}
	}
}

func TestWindowsRoleJSONContracts(t *testing.T) {
	var doc struct {
		Values []any `json:"values"`
	}
	const nullable = `{"values":["implement",null]}`
	if decodeWindowsDocument(nullable, &doc) || !decodeWindowsReport(nullable, &doc) {
		t.Fatal("nullable schema weakened the design document contract")
	}
	for _, invalid := range []string{`{"values":[{"a":null,"A":null}]}`, `{"values":[{"Decision":null}]}`, `{"other":null}`, nullable + " {}"} {
		if decodeWindowsReport(invalid, &doc) {
			t.Fatalf("accepted ambiguous report %s", invalid)
		}
	}
	old := WindowsCodexSelection{RunnerVersion: RunnerVersionWindowsRoles, MaterialPath: WindowsCodexMaterialPath, MaterialSHA256: strings.Repeat("a", 64)}
	wire, err := json.Marshal(old)
	if err != nil || strings.Contains(string(wire), `"roles"`) || !old.ValidMaterial() {
		t.Fatal("single-node selection compatibility")
	}
	old.Roles[0] = WindowsRoleSummary{Key: "requirements"}
	if old.ValidMaterial() {
		t.Fatal("a role selection was treated as a material run")
	}
}
