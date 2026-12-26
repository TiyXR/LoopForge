package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

const (
	focusText    = "private 第一行\n第二行  "
	focusJSON    = `["private \u7b2c\u4e00\u884c","\u7b2c\u4e8c\u884c  "]`
	focusWrapper = `"C:\\Program Files\\PowerShell\\7\\pwsh.exe" -NoProfile -Command "`
)

func focusCheckout(t *testing.T, target, text string) (*checkoutFixture, *WindowsCodex) {
	t.Helper()
	f := newCheckoutFixture(t, "development", "change", checkoutBase)
	b, err := domain.ParseWindowsDesignBrief(f.task.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	b.Focus = &domain.WindowsFocus{Version: 1, NonGoals: []string{"other"}, StopWhen: []string{"done"},
		Supersedes: []string{}, References: []string{}, Read: &domain.WindowsFocusRead{
			Role: target, Path: "docs/private [测]'试.txt", StartLine: 3, EndLine: 3 + strings.Count(text, "\n"), SHA256: WorkspaceContentSHA(text),
		}}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	f.task.Prompt = string(raw)
	inv := f.task.Invocation
	role, err := domain.FreezeWindowsCodexRole(f.task, "development", roleRuleSource, inv.WindowsRole.Schema)
	if err != nil {
		t.Fatal(err)
	}
	inv.WindowsRole = &role
	return f, preparedWindowsRole(t, f)
}

func focusFrames(command, output string, exit int) string {
	cmd, _ := json.Marshal(command)
	body, _ := json.Marshal(output)
	status := "completed"
	if exit != 0 {
		status = "failed"
	}
	return fmt.Sprintf(`{"type":"item.started","item":{"id":"private-call","type":"command_execution","command":%s,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"private-call","type":"command_execution","command":%s,"status":"%s","exit_code":%d,"aggregated_output":%s}}
`, cmd, cmd, status, exit, body)
}

func TestWindowsCodexFocusRead(t *testing.T) {
	_, other := focusCheckout(t, "review", focusText)
	if other.role.read != nil || strings.Contains(other.role.localContext, "readCommand") {
		t.Fatal("read instruction escaped to another role")
	}
	f, s := focusCheckout(t, "development", focusText)
	command := "Get-Content -LiteralPath '" + strings.ReplaceAll(filepath.ToSlash(f.c.ServicePath), "'", "''") +
		"/docs/private [测]''试.txt' -Encoding UTF8 | Select-Object -Skip 2 -First 2" +
		" | ConvertTo-Json -AsArray -Compress -EscapeHandling EscapeNonAscii"
	var refs struct{ ReadCommand string }
	context := s.role.localContext
	if json.Unmarshal([]byte(context[strings.LastIndex(context, "\n")+1:]), &refs) != nil || refs.ReadCommand != command ||
		strings.Contains(context, "第一行") || strings.Contains(strings.Join(s.command.Argv, " "), "private [测]") {
		t.Fatal("missing exact reference or disclosed content")
	}
	valid := focusFrames(command, focusJSON, 0)
	wrapped := focusWrapper + command + `"`
	verify := func(frames, decision string) *windowsTurn {
		gate := strings.ReplaceAll(roleGateEvents, "pass", decision)
		return simulateRoleTurn(t, *s.role, frames+gate, roleAnswer("development", ""), 0)
	}
	for _, frames := range []string{
		valid, focusFrames(wrapped, focusJSON+"\r\n", 0),
		focusFrames(strings.ReplaceAll(wrapped, `\\`, `\`), focusJSON+"\n", 0),
	} {
		turn := verify(frames, "pass")
		if _, err := turn.result(); err != nil || !turn.role.readVerified {
			t.Fatal("unrecognized read", err)
		}
	}
	for name, frames := range map[string]string{
		"omitted": "", "duplicate": valid + valid, "end-only": valid[strings.Index(valid, "\n")+1:],
		"wrong-call":      strings.Replace(valid, "private-call", "other", 1),
		"wrong-thread":    strings.Replace(valid, `"type":"item.completed"`, `"type":"item.completed","thread_id":"another"`, 1),
		"changed-command": strings.Replace(valid, "UTF8", "ASCII", 1),
		"wrong-path":      strings.ReplaceAll(valid, "试.txt", "试.txt.bak"),
		"wrong-start":     strings.ReplaceAll(valid, "-Skip 2", "-Skip 1"),
		"wrong-end":       strings.ReplaceAll(valid, "-First 2", "-First 3"),
		"backslash-path":  focusFrames(focusWrapper+strings.ReplaceAll(command, "/", `\\`)+`"`, focusJSON, 0),
		"wrong-pipeline":  strings.ReplaceAll(valid, " -AsArray", ""),
		"extra":           focusFrames(command+" | Write-Output", focusJSON, 0),
		"suffix":          focusFrames(wrapped+"; other", focusJSON, 0),
		"failed":          focusFrames(command, focusJSON, 2),
		"missing":         strings.Replace(valid, "aggregated_output", "other", 1),
		"invalid-utf8":    strings.Replace(valid, "7b2c", "\xff", 1),
		"empty":           focusFrames(command, "", 0),
		"raw-text":        focusFrames(command, focusText, 0),
		"non-ascii":       focusFrames(command, `["private 第一行","第二行  "]`, 0),
		"truncated":       focusFrames(command, focusJSON[:len(focusJSON)-1], 0),
		"trailing-space":  focusFrames(command, strings.Replace(focusJSON, "  ", "", 1), 0),
		"extra-line":      focusFrames(command, focusJSON+"\r\n\r\n", 0),
		"extra-space":     focusFrames(command, focusJSON+" ", 0),
		"extra-output":    focusFrames(command, focusJSON+"tail", 0),
		"second-array":    focusFrames(command, focusJSON+focusJSON, 0),
		"wrong-value":     focusFrames(command, strings.Replace(focusJSON, "4e8c", "4e09", 1), 0),
	} {
		if _, err := verify(frames, "pass").result(); err == nil {
			t.Fatalf("%s passed", name)
		}
	}
	for _, decision := range []string{"fail", "rework"} {
		if _, err := verify("", decision).result(); err != nil {
			t.Fatal("lost diagnostic", err)
		}
	}
	for _, tc := range []struct{ output, text string }{
		{`["  ","\t"]`, "  \n\t"}, {`["one"]`, "one"}, {`["a","b","c"]`, "a\nb\nc"},
		{`["a",null]`, "a\n"}, {`["a",1]`, "a\n1"}, {`["a",true]`, "a\ntrue"},
		{`["a\nb","c"]`, "a\nb\nc"}, {`["a","b\rc"]`, "a\nb\rc"},
	} {
		s.role.read.SHA256 = WorkspaceContentSHA(tc.text)
		if _, err := verify(focusFrames(command, tc.output, 0), "pass").result(); !errors.Is(err, errWindowsRead) {
			t.Fatalf("matching digest bypassed line validation for %s", tc.output)
		}
	}
}

func TestWindowsCodexFocusEmptyLines(t *testing.T) {
	const text = "\nprivate 中文\t\n\n"
	_, s := focusCheckout(t, "development", text)
	command := s.role.readCommand
	if !strings.Contains(command, "-Skip 2 -First 4 |") {
		t.Fatal("wrong read range")
	}
	frames := focusFrames(command, `["","private \u4e2d\u6587\t","",""]`+"\r\n", 0)
	turn := simulateRoleTurn(t, *s.role, frames+roleGateEvents, roleAnswer("development", ""), 0)
	if _, err := turn.result(); err != nil || !turn.role.readVerified {
		t.Fatal("lost empty lines", err)
	}
}

func TestWindowsCodexFocusReceipt(t *testing.T) {
	// A 24-byte UTF-8 line arrives as 36 ASCII bytes including CRLF.
	const text = "private marker 01 中文"
	const single = `["private marker 01 \u4e2d\u6587"]` + "\r\n"
	_, s := focusCheckout(t, "development", text)
	if !strings.Contains(s.role.readCommand, "-Skip 2 -First 1 |") {
		t.Fatal("wrong single-line read range")
	}
	const home = `D:\private\.codex-home-123456`
	const thread = "11111111-2222-4333-8444-555555555555"
	warning := "\u05b8" + strings.Repeat("\ufffd", 12) + "\u013f\u00bc \"" + home + `\tmp\Packages\sandbox.{` + thread +
		`}\AC\Temp\` + "\" " + strings.Repeat("\ufffd", 5) + "\u06a3" + strings.Repeat("\ufffd", 12) + "\u013c\ufffd\ufffd\u0421\ufffd\r\n"
	command := focusWrapper + s.role.readCommand + `"`
	output := warning + single
	for _, body := range []string{
		output, strings.Replace(output, "123456", "654321", 1), warning + output,
		warning + `"private marker 01 \u4e2d\u6587"`, "", "private unrelated",
	} {
		var attrs map[string]any
		turn := newWindowsTurn("", "", func(e domain.TelemetryEvent) {
			if e.Name == "codex.command" {
				attrs = e.Attributes
			}
		})
		role := *s.role
		role.tools = make(map[string]string)
		turn.role, turn.home, turn.thread, turn.started = &role, home, thread, true
		for line := range strings.SplitSeq(strings.TrimSuffix(focusFrames(command, body, 0), "\n"), "\n") {
			turn.observe(domain.TelemetryEvent{Name: "process.stdout", Message: line})
		}
		if turn.failure != nil || attrs["commandSHA256"] != WorkspaceContentSHA(command) ||
			attrs["callSHA256"] != WorkspaceContentSHA(thread+"\x00private-call") || attrs["exitCode"] != 0 ||
			attrs["outputBytes"] != len(body) || attrs["outputSHA256"] != WorkspaceContentSHA(body) {
			t.Fatal("lost command result or identity")
		}
		if body == output {
			if !role.readVerified || attrs["readBytes"] != len(text) || attrs["readSHA256"] != WorkspaceContentSHA(text) ||
				attrs["readPathSHA256"] != WorkspaceContentSHA(role.read.Path) || attrs["readStartLine"] != 3 || attrs["readEndLine"] != 3 {
				t.Fatal("missing decoded read proof")
			}
		} else if role.readVerified || attrs["readSHA256"] != nil {
			t.Fatal("uncertified body became read proof")
		}
		raw, err := json.Marshal(attrs)
		if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "pwsh") {
			t.Fatal("leaked body, call ID or command")
		}
	}
}

func TestWindowsCodexFocusFinish(t *testing.T) {
	for _, read := range []bool{false, true} {
		f, s := focusCheckout(t, "development", focusText)
		if read {
			turn := simulateRoleTurn(t, *s.role, focusFrames(s.role.readCommand, focusJSON, 0)+roleGateEvents, roleAnswer("development", ""), 0)
			s.role = turn.role
		}
		f.status = " M " + checkoutFile + "\x00"
		s.outputs = &domain.RunnerTaskOutputs{Files: map[string]string{
			"change.json": checkoutChange, f.task.Invocation.GateResultPath: `{"decision":"pass","reason":"done"}`,
		}}
		err := s.FinishRole(t.Context(), f.task)
		if (read && err != nil) || (!read && !errors.Is(err, errWindowsRead)) ||
			(len(f.writes) > 0) != read || (s.outputs.WindowsCandidate != nil) != read {
			t.Fatalf("commit did not follow read evidence: %v", err)
		}
	}
}

func TestWindowsFocusKeepsHostEvidenceAfterFailure(t *testing.T) {
	s := &WindowsCodex{id: "active", role: &windowsRoleTurn{path: "result", answer: "stale"}}
	s.selection.RequirementID = "req"
	s.role.Key = "test"
	s.role.test = &domain.WindowsTestExecution{TaskID: s.id, ExitCode: new(int), Stdout: "{}", SHA256: WorkspaceContentSHA("{}")}
	result := s.FailedTestEvidence()
	if result == nil || result.WindowsTest != s.role.test || result.WindowsCandidate != nil || len(result.Files) != 0 || len(result.FreshOutputFiles) != 0 {
		t.Fatal("failed test must return only host evidence")
	}
	s.role.test.TaskID = "other"
	if s.FailedTestEvidence() != nil {
		t.Fatal("accepted evidence from another task")
	}
	s.role.test.TaskID = s.id
	s.role.Key = "development"
	if s.FailedTestEvidence() != nil {
		t.Fatal("accepted another role")
	}
}
