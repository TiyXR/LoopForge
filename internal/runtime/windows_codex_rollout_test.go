package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestWindowsCodexRollout(t *testing.T) {
	const thread = "11111111-2222-4333-8444-555555555555"
	const meta = `{"type":"session_meta","payload":{"source":"exec","id":"` + thread + `","session_id":"` + thread + `","cli_version":"0.179.0","base_instructions":"private"}}`
	const start = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"a","root_turn_id":"a"}}`
	const context = `{"type":"turn_context","payload":{"turn_id":"a","root_turn_id":"a","model":"one","effort":"high"}}`
	const settings = `{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"` + thread + `","thread_settings":{"model":"one","reasoning_effort":"high"}}}`
	const end = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"a","root_turn_id":"a","last_agent_message":"item|4"}}`
	response := func(n int) string {
		const counts = `{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":%d}`
		usage := fmt.Sprintf(counts, 12, 1, 2, 4, 3)
		total := fmt.Sprintf(counts, 12*n, n, 2*n, 4*n, 3*n)
		return fmt.Sprintf(`{"type":"token_usage_record","payload":{"session_id":"%s","thread_id":"%s","turn_id":"a","root_turn_id":"a","model":"one","response_id":"private-%d","usage":%s,"turn_token_usage":%s,"thread_token_usage":%s}}`, thread, thread, n, usage, total, total)
	}
	first, last := response(1), response(3)
	rows := strings.Join([]string{meta, start, `{"type":"response_item","payload":{"text":"private"}}`, context, settings, first, response(2), last, end}, "\n")
	selection := domain.WindowsCodexSelection{Model: "one", Effort: "high"}
	turn := &windowsTurn{home: t.TempDir(), thread: thread, gate: "item|4",
		usage: domain.TokenUsage{InputTokens: 36, OutputTokens: 12, CacheReadTokens: 3, CacheWriteTokens: 6, ReasoningTokens: 9}}
	dir := filepath.Join(turn.home, ".codex", "sessions", "2026", "01", "03")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const name = "rollout-2026-01-03T01-02-03-" + thread + ".jsonl"
	write("rollout-2026-01-03T01-02-03-00000000-1111-4222-8333-444444444444.jsonl", "private")
	if _, err := turn.checkRollout(selection); !errors.Is(err, errWindowsUsage) {
		t.Fatal("missing transcript accepted")
	}
	write(name, rows)
	got, err := turn.checkRollout(selection)
	if err != nil || got != (windowsCodexEvidence{model: "one", effort: "high", source: "codex/turn_context"}) {
		t.Fatalf("wrong CLI evidence: %v", err)
	}
	structured := *turn
	structured.role = &windowsRoleTurn{answer: `{"summary":"item|4"}`}
	if _, err := structured.checkRollout(selection); !errors.Is(err, errWindowsUsage) {
		t.Fatal("matched only the summary instead of the complete role output")
	}
	write(name, strings.Replace(rows, `"item|4"`, fmt.Sprintf("%q", structured.role.answer), 1))
	if _, err := structured.checkRollout(selection); err != nil {
		t.Fatal("complete role output did not match the CLI rollout")
	}
	write(name, rows)
	changed := *turn
	changed.usage.ReasoningTokens++
	if _, err := changed.checkRollout(selection); !errors.Is(err, errWindowsUsage) {
		t.Fatal("stdout usage mismatch accepted")
	}
	for _, tc := range []struct {
		name, before, after string
		cause               error
	}{
		{"malformed", first, "private", errWindowsUsage},
		{"missing-meta", meta + "\n", "", errWindowsUsage},
		{"wrong-session", thread, "private", errWindowsUsage},
		{"resumed", `"exec"`, `"cli"`, errWindowsUsage},
		{"wrong-version", "0.179.0", "0.178.0", errWindowsUsage},
		{"missing-start", start + "\n", "", errWindowsUsage},
		{"second-turn", start, start + "\n" + start, errWindowsUsage},
		{"missing-context", context + "\n", "", errWindowsUsage},
		{"duplicate-context", context, context + "\n" + context, errWindowsUsage},
		{"wrong-turn", context, strings.ReplaceAll(context, `"a"`, `"b"`), errWindowsUsage},
		{"wrong-model", context, strings.Replace(context, "one", "private", 1), errWindowsModel},
		{"wrong-effort", context, strings.Replace(context, "high", "private", 1), errWindowsModel},
		{"no-effort", context, strings.Replace(context, "high", "", 1), errWindowsUsage},
		{"settings-change", settings, strings.Replace(settings, "high", "private", 1), errWindowsModel},
		{"settings-duplicate", settings, settings + "\n" + settings, errWindowsUsage},
		{"other-item", settings, `{"type":"event_msg","payload":{"type":"item_completed","thread_id":"private","turn_id":"a"}}`, errWindowsUsage},
		{"rerouted", settings, `{"type":"event_msg","payload":{"type":"model_reroute"}}`, errWindowsRerouted},
		{"missing-response", first + "\n", "", errWindowsUsage},
		{"other-thread", last, strings.ReplaceAll(last, thread, "private"), errWindowsUsage},
		{"other-turn", last, strings.ReplaceAll(last, `"a"`, `"b"`), errWindowsUsage},
		{"changed-model", last, strings.Replace(last, "one", "private", 1), errWindowsModel},
		{"empty-id", "private-2", "", errWindowsUsage},
		{"duplicate-id", "private-3", "private-1", errWindowsUsage},
		{"missing-counter", `"cached_input_tokens":1,`, "", errWindowsUsage},
		{"bad-usage", `"input_tokens":12`, `"input_tokens":11`, errWindowsUsage},
		{"bad-cumulative", `"output_tokens":8`, `"output_tokens":7`, errWindowsUsage},
		{"wrong-sum", last, strings.ReplaceAll(last, `"reasoning_output_tokens":9`, `"reasoning_output_tokens":8`), errWindowsUsage},
		{"incomplete", last + "\n" + end, last, errWindowsUsage},
		{"error", end, strings.Replace(end, `"task_complete"`, `"task_complete","error":{"message":"private"}`, 1), errWindowsUsage},
		{"answer", "item|4", "private", errWindowsUsage},
		{"after-end", end, end + "\n" + first, errWindowsUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(name, strings.Replace(rows, tc.before, tc.after, 1))
			proof, err := turn.checkRollout(selection)
			if !errors.Is(err, tc.cause) || proof != (windowsCodexEvidence{}) || strings.Contains(err.Error(), "private") {
				t.Fatalf("unexpected evidence failure: %v", err)
			}
		})
	}
	write(name, rows)
	write(strings.Replace(name, "01-02-03", "01-02-04", 1), rows)
	if _, err := turn.checkRollout(selection); !errors.Is(err, errWindowsUsage) {
		t.Fatal("ambiguous transcript accepted")
	}
}

func TestWindowsCodexVerifiedUsage(t *testing.T) {
	const owner = `{"account":{"type":"chatgpt"},"userId":"user","requiresOpenaiAuth":true,"workspaceRouting":{"chatgptAccountId":"account","backendOrigin":"https://chatgpt.com"}}`
	const unavailable = `{"threadUsage":null}`
	const match = `{"threadUsage":{"threadId":"one","groups":[{"model":"observed","reasoningEffort":"high"}]}}`
	for _, tc := range []struct {
		name, usage, after, source string
		want                       error
	}{
		{"cli", unavailable, owner, "codex/turn_context", nil},
		{"both", match, owner, "account/usage/read", nil},
		{"mismatch", strings.Replace(match, "high", "private", 1), owner, "", errWindowsModel},
		{"absent", `{}`, owner, "", errWindowsUsage},
		{"switch-after-null", unavailable, strings.Replace(owner, `"user"`, `"private"`, 1), "", errWindowsIdentity},
		{"logout-after-match", match, `{"account":null}`, "", errWindowsLogin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := windowsCodexEvidence{model: "observed", effort: "high", source: windowsCLIContext}
			server, requests := syntheticAppServer(windowsTestConfig, windowsTestProviders, owner, tc.usage, tc.after)
			err := server.verifyUsage("one", windowsAliases("user", "account"), &proof)
			if !errors.Is(err, tc.want) || err == nil && proof.source != tc.source ||
				strings.Count(requests.String(), "account/usage/read") != 1 || strings.Count(requests.String(), "account/read") != 2 {
				t.Fatalf("usage or identity not verified: %v", err)
			}
		})
	}
}
