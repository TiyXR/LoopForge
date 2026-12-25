package runtime

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsCodexTurnEvidence(t *testing.T) {
	const thread = "11111111-2222-4333-8444-555555555555"
	const started = `{"type":"thread.started","thread_id":"` + thread + `"}`
	const turn = `{"type":"turn.started"}`
	const open = `{"type":"item.started","item":{"id":"item_0","type":"tool_call","tool":"exec"}}`
	const close = `{"type":"item.completed","item":{"id":"item_0","type":"tool_call","tool":"exec"}}`
	const command = `"id":"item_1","type":"command_execution","command":"private command '材料 A\\内容.txt'"`
	const readStart = `{"type":"item.started","item":{` + command + `,"status":"in_progress"}}`
	const readEnd = `{"type":"item.completed","item":{` + command + `,"status":"completed","aggregated_output":"private test material\r\n","exit_code":0}}`
	const read = readStart + "\n" + readEnd
	const submit = `"id":"item_2","type":"mcp_tool_call","server":"agentflow-gate","tool":"submit_gate_result","arguments":{"decision":"pass","reason":"item|4"}`
	const gateStart = `{"type":"item.started","item":{` + submit + `,"status":"in_progress"}}`
	const gateEnd = `{"type":"item.completed","item":{` + submit + `,"result":{"content":[]},"status":"completed"}}`
	const gate = gateStart + "\n" + gateEnd
	const answer = `{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"item|4"}}`
	const end = `{"type":"turn.completed","usage":{"input_tokens":45,"cached_input_tokens":5,"cache_write_input_tokens":0,"output_tokens":8,"reasoning_output_tokens":2}}`
	run := func(events ...string) *windowsTurn {
		result := newWindowsTurn("private test material\n", "材料 A/内容.txt", func(e domain.TelemetryEvent) {
			raw, _ := json.Marshal(e)
			if strings.Contains(string(raw), "private") || e.Name == "process.stdout" || e.Name == "process.stderr" || e.Model != "" {
				t.Fatal("unverified output leaked")
			}
		})
		result.observe(domain.TelemetryEvent{Name: "process.stderr", Message: "private path"})
		for line := range strings.SplitSeq(strings.Join(events, "\n"), "\n") {
			result.observe(domain.TelemetryEvent{Name: "process.stdout", Message: line})
		}
		return result
	}
	proof := run(started, turn, read, gate, answer, end)
	if result, err := proof.result(); err != nil || result != "item|4" || proof.usage.TotalTokens != 53 || proof.usage.ReasoningTokens != 2 || proof.thread != thread {
		t.Fatalf("missing result or usage: %v", err)
	}
	const warning = `{"type":"item.completed","item":{"type":"error","severity":"warning","message":"private config warning"}}`
	if _, err := run(warning, started, turn, warning, read, gate, answer, end).result(); err != nil {
		t.Fatal(err)
	}
	if _, err := run(started, turn, open, read, close, gate, answer, end).result(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		proof *windowsTurn
		exit  int
		want  string
	}{
		{"verified", proof, 0, "item|4"},
		{"cli-error", run(started, turn, read, gate, answer, end), 1, ""},
		{"unverified-read", run(started, turn, gate, answer, end), 0, ""},
		{"unverified-gate", run(started, turn, read, gateStart, answer, end), 0, ""},
		{"unverified-answer", run(started, turn, read, gate, end), 0, ""},
		{"incomplete-turn", run(started, turn, read, gate, answer), 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.proof.observe(domain.TelemetryEvent{Name: "process.finished", Attributes: map[string]any{"exitCode": tc.exit}})
			_, err := tc.proof.checkRollout(domain.WindowsCodexSelection{})
			checkWindowsEvidence(t, tc.proof, err, errWindowsUsage, "missing_usage_proof", "rollout_file", tc.want)
		})
	}
	readDetails := map[string]string{
		"mismatched-read": "command_order", "two-commands": "command_order", "other-path": "command_path",
		"changed-command": "command_changed", "nonzero-read": "command_exit", "missing-exit": "command_status",
		"other-read": "output_mismatch", "gate-during-read": "early_gate", "exec-across-gate": "early_gate",
	}
	for name, events := range map[string][]string{
		"unknown-wrapper":    {started, turn, strings.Replace(open, "exec", "tool_search", 1), read, close, gate, answer, end},
		"unknown-tool":       {started, turn, strings.Replace(close, "exec", "private", 1), read, gate, answer, end},
		"empty-exec-id":      {started, turn, strings.Replace(open, "item_0", "", 1), read, strings.Replace(close, "item_0", "", 1), gate, answer, end},
		"mismatched-exec":    {started, turn, open, read, strings.Replace(close, "item_0", "other", 1), gate, answer, end},
		"missing-exec-open":  {started, turn, read, close, gate, answer, end},
		"empty-exec":         {started, turn, open, close, read, gate, answer, end},
		"exec-without-read":  {started, turn, open, close, gate, answer, end},
		"nested-exec":        {started, turn, open, open, read, close, close, gate, answer, end},
		"late-exec":          {started, turn, readStart, open, readEnd, close, gate, answer, end},
		"early-exec-close":   {started, turn, open, readStart, close, readEnd, gate, answer, end},
		"open-exec":          {started, turn, open, read, gate, answer, end},
		"exec-across-gate":   {started, turn, open, read, gateStart, close, gateEnd, answer, end},
		"duplicate-exec":     {started, turn, open, read, close, open, close, gate, answer, end},
		"exec-id-as-command": {started, turn, open, strings.ReplaceAll(read, "item_1", "item_0"), close, gate, answer, end},
		"missing-read-start": {started, turn, readEnd, gate, answer, end},
		"empty-read-id":      {started, turn, strings.ReplaceAll(read, "item_1", ""), gate, answer, end},
		"mismatched-read":    {started, turn, readStart, strings.Replace(readEnd, "item_1", "other", 1), gate, answer, end},
		"changed-command":    {started, turn, readStart, strings.Replace(readEnd, "private", "other", 1), gate, answer, end},
		"double-read-start":  {started, turn, readStart, read, gate, answer, end},
		"gate-during-read":   {started, turn, readStart, gateStart, readEnd, gateEnd, answer, end},
		"missing-gate-start": {started, turn, read, gateEnd, answer, end},
		"missing-gate-end":   {started, turn, read, gateStart, answer, end},
		"empty-gate-id":      {started, turn, read, strings.ReplaceAll(gate, "item_2", ""), answer, end},
		"command-id-as-gate": {started, turn, read, strings.ReplaceAll(gate, "item_2", "item_1"), answer, end},
		"mismatched-gate":    {started, turn, read, gateStart, strings.Replace(gateEnd, "item_2", "other", 1), answer, end},
		"changed-arguments":  {started, turn, read, strings.Replace(gateStart, "item|4", "item|5", 1), gateEnd, answer, end},
		"double-gate-start":  {started, turn, read, gateStart, gate, answer, end},
		"double-gate-end":    {started, turn, read, gate, gateEnd, answer, end},
		"early-answer":       {started, turn, read, gateStart, answer, gateEnd, end},
		"unknown-item":       {started, turn, `{"type":"item.completed","item":{"type":"other"}}`, read, gate, answer, end},
		"unknown-severity":   {started, turn, strings.Replace(warning, "warning", "unknown", 1), read, gate, answer, end},
		"warn-rerouted":      {started, turn, strings.Replace(warning, "private config warning", "model rerouted: private", 1), read, gate, answer, end},
		"missing-read":       {started, turn, gate, answer, end},
		"other-path":         {started, turn, strings.ReplaceAll(read, "内容.txt", "other.txt"), gate, answer, end},
		"backup":             {started, turn, strings.ReplaceAll(read, "内容.txt", "内容.txt.bak"), gate, answer, end},
		"different-folder":   {started, turn, strings.ReplaceAll(read, "材料 A", "old/材料 A"), gate, answer, end},
		"two-paths":          {started, turn, strings.ReplaceAll(read, "内容.txt", "内容.txt' '材料 A/内容.txt"), gate, answer, end},
		"two-commands":       {started, turn, read, read, gate, answer, end},
		"unrelated-command":  {started, turn, strings.ReplaceAll(read, "内容.txt", "other.txt"), read, gate, answer, end},
		"gate-before-read":   {started, turn, gate, read, answer, end},
		"answer-before-gate": {started, turn, read, answer, gate, end},
		"two-answers":        {started, turn, read, gate, answer, answer, end},
		"extra-space":        {started, turn, read, gate, strings.ReplaceAll(answer, "item|4", " item|4"), end},
		"other-read":         {started, turn, strings.ReplaceAll(read, "test material", "other material"), gate, answer, end},
		"nonzero-read":       {started, turn, strings.ReplaceAll(read, "\"exit_code\":0", "\"exit_code\":1"), gate, answer, end},
		"missing-exit":       {started, turn, strings.Replace(read, `,"exit_code":0`, "", 1), gate, answer, end},
		"different-result":   {started, turn, read, gate, strings.ReplaceAll(answer, "item|4", "item|5"), end},
		"missing-gate":       {started, turn, read, answer, end},
		"duplicate-gate":     {started, turn, read, gate, gate, answer, end},
		"other-server":       {started, turn, read, strings.ReplaceAll(gate, "agentflow-gate", "other"), answer, end},
		"missing-usage":      {started, turn, read, gate, answer, `{"type":"turn.completed"}`},
		"partial-usage":      {started, turn, read, gate, answer, strings.Replace(end, `"cache_write_input_tokens":0,`, "", 1)},
		"negative-usage":     {started, turn, read, gate, answer, strings.Replace(end, `"reasoning_output_tokens":2`, `"reasoning_output_tokens":-1`, 1)},
		"fractional-usage":   {started, turn, read, gate, answer, strings.Replace(end, `"input_tokens":45`, `"input_tokens":4.5`, 1)},
		"failed":             {started, turn, read, gate, answer, `{"type":"turn.failed","error":{"message":"private"}}`},
		"raw-error":          {started, turn, read, `{"type":"error","message":"private"}`, gate, answer, end},
		"repeated-end":       {started, turn, read, gate, answer, end, end},
		"second-thread":      {started, turn, read, started, gate, answer, end},
		"missing-end":        {started, turn, read, gate, answer},
	} {
		t.Run(name, func(t *testing.T) {
			failed := run(events...)
			line, err := failed.result()
			if err == nil || line != "" {
				t.Fatal("incomplete or inconsistent transcript accepted")
			}
			if detail := readDetails[name]; detail != "" {
				checkWindowsEvidence(t, failed, err, errWindowsRead, "material_read", detail, "")
			}
		})
	}
	rerouted := run(started, turn, `{"type":"item.completed","item":{"type":"error","message":"model rerouted: one -> two (private)"}}`, read, gate, answer, end)
	if _, err := rerouted.result(); !errors.Is(err, errWindowsRerouted) {
		t.Fatal("reroute not rejected")
	}
}

func TestWindowsCodexMXCTempWarning(t *testing.T) {
	const home = `D:\private\任务工作区 P02\.codex-home-123456`
	const pwsh = `"C:\Program Files\PowerShell\7\pwsh.exe" -NoProfile -Command "Get-Content -Raw '材料 A\内容.txt'"`
	const material = "first\nsecond\n"
	const guid = "11111111-2222-4333-8444-555555555555"
	prefix := "\u05b8" + strings.Repeat("\ufffd", 12) + "\u013f\u00bc \""
	suffix := "\" " + strings.Repeat("\ufffd", 5) + "\u06a3" + strings.Repeat("\ufffd", 12) + "\u013c\ufffd\ufffd\u0421\ufffd\r\n"
	warning := prefix + home + `\tmp\Packages\sandbox.{` + guid + `}\AC\Temp\` + suffix
	garbled := strings.Replace(warning, "任务工作区", strings.Repeat("\ufffd", 8), 1)
	turn := windowsTurn{home: home, material: material}
	for _, output := range []string{material, warning + material, garbled + material} {
		if !turn.matchesOutput(pwsh, output) {
			t.Fatalf("valid output rejected: %q", output)
		}
	}
	for name, output := range map[string]string{
		"other-home":   strings.Replace(garbled, "123456", "654321", 1) + material,
		"other-parent": strings.Replace(garbled, " P02", " P03", 1) + material,
		"other-drive":  strings.Replace(warning, "D:", "C:", 1) + material,
		"invalid-guid": strings.Replace(warning, guid, "sandbox", 1) + material,
		"other-temp":   strings.Replace(warning, `\AC\Temp`, `\AC\Other`, 1) + material,
		"extra-text":   "private " + warning + material,
		"other-header": "private\r\n" + material,
		"other-footer": strings.Replace(warning, suffix, "\" private\r\n", 1) + material,
		"duplicate":    warning + warning + material,
		"missing-line": warning + "second\n",
		"extra-line":   warning + material + "extra\n",
	} {
		if turn.matchesOutput(pwsh, output) {
			t.Errorf("%s accepted as a read", name)
		}
	}
	for _, command := range []string{strings.Replace(pwsh, "pwsh.exe", "other.exe", 1), "other " + pwsh} {
		if turn.matchesOutput(command, warning+material) {
			t.Error("accepted an MXC warning outside pwsh")
		}
	}
}

func TestWindowsCodexFailureObservation(t *testing.T) {
	const thread = `{"type":"thread.started","thread_id":"11111111-2222-4333-8444-555555555555"}`
	const start = `{"type":"turn.started"}`
	const command = `{"type":"item.started","item":{"id":"private","type":"command_execution","status":"in_progress","command":"private command 'private path'"}}`
	const failed = `{"type":"turn.failed","error":{"message":"private request"}}`
	for _, tc := range []struct {
		kind   string
		frames []string
	}{
		{"top_level_error", []string{thread, `{"type":"error","message":"private response"}`, failed}},
		{"turn_failed", []string{thread, start, command, failed}},
		{"item_error", []string{thread, start, `{"type":"item.completed","item":{"type":"error","severity":"private","message":"private details"}}`}},
		{"unsupported_item", []string{thread, start, `{"type":"item.started","item":{"type":"private tool"}}`}},
		{"unknown_event", []string{thread, start, `{"type":"private event"}`}},
		{"invalid_json", []string{thread, start, "private malformed frame"}},
		{"invalid_event_shape", []string{thread, start, `{"type":"item.completed","item":"private"}`}},
		{"invalid_thread", []string{`{"type":"thread.started","thread_id":"private"}`}},
		{"event_order", []string{thread, start, start}},
		{"invalid_usage", []string{thread, start, `{"type":"turn.completed","usage":{"input_tokens":1}}`}},
		{"missing_terminal", []string{thread, start}},
		{"output_incomplete", []string{thread, start}},
		{"model_rerouted", []string{thread, start, `{"type":"item.completed","item":{"type":"error","severity":"warning","message":"model rerouted: private"}}`}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var observation domain.TelemetryEvent
			turn := newWindowsTurn("private material", "private path", func(e domain.TelemetryEvent) {
				raw, err := json.Marshal(e)
				if err != nil || strings.Contains(string(raw), "private") {
					t.Fatal("observation contains private input")
				}
				if e.Name == "model.error" {
					observation = e
				}
			})
			for _, frame := range tc.frames {
				turn.observe(domain.TelemetryEvent{Name: "process.stdout", Message: frame})
			}
			// The process can finish with incomplete output after the first
			// rejection cancels it. Preserve the original diagnostic.
			turn.observe(domain.TelemetryEvent{Name: "process.finished", Message: "private process", Attributes: map[string]any{"outputIncomplete": tc.kind != "missing_terminal"}})
			line, err := turn.result()
			want := errWindowsEvents
			if tc.kind == "model_rerouted" {
				want = errWindowsRerouted
			}
			if line != "" || !errors.Is(err, want) || WindowsCodexError(err) != want.Error() {
				t.Fatal("changed failure or returned a result")
			}
			turn.emitFailure(err)
			if observation.Error == nil || observation.Error.Type != tc.kind || observation.Error.Message != "" || observation.Error.Retryable || observation.Message != "model.error" {
				t.Fatal("missing or unsafe error classification")
			}
			a := observation.Attributes
			if len(a) != 3 || a["turnStarted"] != (len(tc.frames) > 1 && tc.frames[1] == start) ||
				a["commandStarted"] != (tc.kind == "turn_failed") || a["turnCompleted"] != (tc.kind == "invalid_usage") {
				t.Fatal("incorrect rejection stage")
			}
		})
	}
}

func TestWindowsCodexFailureOmitsProcessText(t *testing.T) {
	for kind, cause := range map[string]error{
		"material_read": errWindowsRead, "gate_result": errWindowsGate,
		"missing_usage_proof": errWindowsUsage, "model_mismatch": errWindowsModel,
		"execution": errors.New("private process details"),
	} {
		var event domain.TelemetryEvent
		turn := newWindowsTurn("private input", "private path", func(e domain.TelemetryEvent) { event = e })
		turn.emitFailure(cause)
		raw, err := json.Marshal(event)
		if err != nil || event.Error == nil || event.Error.Type != kind ||
			event.Error.Message != "" || strings.Contains(string(raw), "private") {
			t.Fatalf("unexpected classification or process text for %s", kind)
		}
	}
}

func checkWindowsEvidence(t *testing.T, turn *windowsTurn, err, cause error, kind, detail, answer string) {
	t.Helper()
	if !errors.Is(err, cause) || WindowsCodexError(err) != cause.Error() {
		t.Fatalf("changed error contract for %s", detail)
	}
	var observed domain.TelemetryEvent
	turn.sink = func(e domain.TelemetryEvent) { observed = e }
	turn.emitFailure(err)
	raw, marshalErr := json.Marshal(observed)
	if marshalErr != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "item|4") ||
		observed.Name != "model.error" || observed.Model != "" || observed.Error == nil || observed.Error.Type != kind ||
		observed.Attributes["detail"] != detail {
		t.Fatalf("unsafe or incorrect %s/%s observation", kind, detail)
	}
	a := observed.Attributes
	if answer == "" {
		if a["gateVerified"] != nil || a["answerSHA256"] != nil {
			t.Fatal("unverified answer evidence")
		}
	} else if a["gateVerified"] != true || a["answerSHA256"] != WorkspaceContentSHA(answer) {
		t.Fatal("missing verified answer evidence")
	}
}

func TestWindowsCodexUsageProof(t *testing.T) {
	expected := windowsCodexEvidence{model: "requested", effort: "high", source: windowsCLIContext}
	const record = `{"threadUsage":{"threadId":"one","groups":[{"model":"requested","reasoningEffort":"high"}]}}`
	a, requests := syntheticAppServer(record)
	if _, err := a.checkUsage("", expected); err == nil || requests.Len() != 0 {
		t.Fatal("empty thread triggered global usage")
	}
	if _, err := a.checkUsage("one", windowsCodexEvidence{}); err == nil || requests.Len() != 0 {
		t.Fatal("usage lookup without CLI evidence")
	}
	if actual, err := a.checkUsage("one", expected); err != nil || actual != windowsServerUsage || !strings.Contains(requests.String(), `"threadId":"one"`) {
		t.Fatal("missing verified model")
	}
	for _, tc := range []struct {
		record, detail string
		cause          error
	}{
		{"private invalid JSON", "rpc_failed", errWindowsUsage},
		{`{"threadUsage":"null"}`, "missing_fields", errWindowsUsage},
		{`{"ThreadUsage":null}`, "missing_fields", errWindowsUsage},
		{`{}`, "missing_fields", errWindowsUsage},
		{`{"threadUsage":{"threadId":"one","groups":[]}}`, "empty_groups", errWindowsUsage},
		{strings.ReplaceAll(record, "one", "private"), "thread_mismatch", errWindowsUsage},
		{strings.ReplaceAll(record, "requested", ""), "missing_fields", errWindowsUsage},
		{strings.ReplaceAll(record, "high", ""), "missing_fields", errWindowsUsage},
		{strings.ReplaceAll(record, "requested", "private"), "model_mismatch", errWindowsModel},
		{strings.ReplaceAll(record, "high", "private"), "effort_mismatch", errWindowsModel},
		{strings.ReplaceAll(record, "]", `,{"model":"private","reasoningEffort":"high"}]`), "model_mismatch", errWindowsModel},
	} {
		a, requests := syntheticAppServer(tc.record)
		model, err := a.checkUsage("one", expected)
		if model != "" || strings.Count(requests.String(), "account/usage/read") != 1 {
			t.Fatal("unverified model or repeated lookup")
		}
		kind := "missing_usage_proof"
		if tc.cause == errWindowsModel {
			kind = "model_mismatch"
		}
		checkWindowsEvidence(t, &windowsTurn{}, err, tc.cause, kind, tc.detail, "")
	}
}

func TestWindowsCodexMaterialVersion(t *testing.T) {
	s := WindowsCodex{workspace: t.TempDir()}
	if _, err := s.material(); err == nil {
		t.Fatal("empty selection accepted")
	}
	const material = "synthetic\n"
	s.selection.MaterialPath = domain.WindowsCodexMaterialPath
	s.selection.MaterialSHA256 = WorkspaceContentSHA(material)
	base := t.TempDir()
	path := filepath.Join(base, s.selection.MaterialPath)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(material), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.stageMaterial(base, s.selection); err != nil {
		t.Fatal(err)
	}
	if err := s.stageMaterial(base, s.selection); err == nil {
		t.Fatal("stale material reused")
	}
	if _, err := s.material(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := windowsMaterial(base, s.selection); err == nil {
		t.Fatal("changed source material accepted")
	}
	if err := os.WriteFile(filepath.Join(s.workspace, s.selection.MaterialPath), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.material(); err == nil {
		t.Fatal("input replacement accepted")
	}
}

func TestWindowsCodexFixedPrompt(t *testing.T) {
	const prompt = "fixed fixture " + domain.WindowsCodexMaterialPath + " submit_gate_result"
	const mutable = "private name model_reasoning_effort"
	s := &WindowsCodex{id: "test", binary: "codex.exe", workspace: t.TempDir(), lock: &os.File{}, home: HostAgentCLIHome(t.TempDir())}
	task := domain.RunnerTask{ID: s.id, Prompt: prompt, Invocation: &domain.RunnerInvocation{
		InvocationID: "test", RunID: "run", NodeID: "read", GateResultPath: ".agentflow/gate-results/model_reasoning_effort/attempt-1.json", WindowsCodex: &domain.WindowsCodexSelection{},
		Agent:    domain.AgentDefinition{ID: "reader", Name: mutable, Prompt: prompt},
		Executor: domain.ExecutorDefinition{ID: "codex", Kind: "codex", Protocol: "jsonl", Model: "synthetic", Effort: "high"},
	}}
	cmd, err := s.Prepare(NewExecutorRunner(), task)
	if err != nil {
		t.Fatal(err)
	}
	input, err := io.ReadAll(cmd.Stdin)
	args := strings.Join(cmd.Argv, " ")
	if err != nil || string(input) != prompt || strings.Contains(args, mutable) || strings.Contains(args, prompt) || !strings.Contains(args, `developer_instructions=""`) || !strings.Contains(args, `model_reasoning_effort="high"`) || !strings.Contains(args, "agentflow-gate") || task.Invocation.Agent.Name != mutable {
		t.Fatalf("fixed prompt or effort changed: %s", args)
	}
	probe := cmd.Argv
	task.Invocation.WindowsCodex.MaterialPath = domain.WindowsCodexMaterialPath
	task.Invocation.WindowsCodex.MaterialSHA256 = WorkspaceContentSHA("synthetic")
	cmd, err = s.Prepare(NewExecutorRunner(), task)
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{
		`mcp_servers.agentflow-gate.enabled_tools=["submit_gate_result"]`,
		`mcp_servers.agentflow-gate.omit_tools_from=["deferred","code_mode"]`,
	} {
		i := slices.Index(cmd.Argv, option)
		if i < 1 || cmd.Argv[i-1] != "-c" || slices.Contains(probe, option) || slices.Contains(windowsCodexConfig(), option) {
			t.Fatalf("Gate override not confined to a bound turn: %s", option)
		}
	}
}
