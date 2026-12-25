package httpapi

import (
	"agentflow/internal/domain"
	"strings"
	"testing"
)

func TestExpandedConversationPreservesToolAndArtifactIdentity(t *testing.T) {
	tool := domain.TelemetryEvent{Category: "tool", Tool: &domain.ToolObservation{Name: "Read", CallID: "call-1"}, Attributes: map[string]any{"private": "hidden"}}
	got := expandedTelemetryEvent(tool)
	if got.Tool == nil || got.Tool.Name != "Read" || got.Attributes != nil {
		t.Fatalf("tool identity lost or raw attributes exposed: %#v", got)
	}
	artifact := domain.TelemetryEvent{Category: "artifact", Name: "artifact.published", Attributes: map[string]any{"artifactId": "file-1", "path": "result.md", "size": 42, "private": "hidden"}}
	got = expandedTelemetryEvent(artifact)
	if got.Attributes["artifactId"] != "file-1" || got.Attributes["path"] != "result.md" || len(got.Attributes) != 3 {
		t.Fatalf("artifact linkage lost or extra attributes exposed: %#v", got.Attributes)
	}
	compact := slimTelemetryEvent(artifact)
	if slimTelemetryEvent(tool).Tool != nil || compact.Attributes["artifactId"] != "file-1" || len(compact.Attributes) != 3 {
		t.Fatalf("compact telemetry must retain safe artifact linkage: %#v", compact.Attributes)
	}
}

func TestWindowsCodexTimelineEvidence(t *testing.T) {
	e := domain.TelemetryEvent{
		Category: "usage", Name: "usage.final", Provider: "codex", Phase: "finish", SessionID: "one", Model: "observed",
		Usage: &domain.TokenUsage{InputTokens: 300, OutputTokens: 30}, Source: domain.TelemetrySource{Adapter: "runner-v1"},
		Attributes: map[string]any{"authMode": "local", "effort": "high", "identity": "private", "raw": "private"},
	}
	for _, source := range []string{"codex/turn_context", "account/usage/read"} {
		e.Attributes["source"] = source
		for _, got := range []domain.TelemetryEvent{slimTelemetryEvent(e), expandedTelemetryEvent(e)} {
			if len(got.Attributes) != 2 || got.Attributes["source"] != source || got.Attributes["effort"] != "high" || got.Model != "observed" {
				t.Fatalf("incorrect evidence projection: %v", got.Attributes)
			}
		}
	}
	for _, key := range []string{"source", "effort", "authMode"} {
		old := e.Attributes[key]
		e.Attributes[key] = "untrusted"
		if slimTelemetryEvent(e).Attributes != nil {
			t.Fatalf("accepted invalid %s", key)
		}
		e.Attributes[key] = old
	}
	other := e
	other.Source.Adapter = "remote"
	if slimTelemetryEvent(other).Attributes != nil {
		t.Fatal("unexpected adapter")
	}
	e.Category, e.Name = "tool", "codex.material.read"
	e.Attributes = map[string]any{"pathMatched": true, "exitCode": float64(0), "sha256": strings.Repeat("a", 64), "path": "private"}
	if got := slimTelemetryEvent(e).Attributes; len(got) != 3 || got["sha256"] != e.Attributes["sha256"] || got["exitCode"] != 0 || got["pathMatched"] != true {
		t.Fatal("missing read evidence")
	}
	e.Attributes["exitCode"] = float64(1)
	if slimTelemetryEvent(e).Attributes != nil {
		t.Fatal("accepted failed read")
	}
}
