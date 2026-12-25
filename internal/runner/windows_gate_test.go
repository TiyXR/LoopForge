package runner

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"

	"agentflow/internal/domain"
	"path/filepath"
	"testing"
)

func TestWindowsCodexGateOutput(t *testing.T) {
	work := t.TempDir()
	path := ".agentflow/gate-results/read/attempt-1.json"
	file := filepath.Join(work, path)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if windowsGateOutput(work, path, "item|4") != nil {
		t.Fatal("invented a missing Gate")
	}
	for _, raw := range []string{
		`{"decision":"fail","reason":"item|4"}`,
		`{"decision":"pass","reason":"other"}`,
		`{"decision":"pass","reason":"item|4","summary":"private"}`,
		`{"decision":"pass","reason":"item|4","route":["other"]}`,
		`not-json`,
	} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if windowsGateOutput(work, path, "item|4") != nil {
			t.Fatal("invalid Gate returned")
		}
	}
	const valid = `{"decision":"pass","reason":"item|4"}`
	if err := os.WriteFile(file, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	out := windowsGateOutput(work, path, "item|4")
	if out == nil || len(out.Files) != 1 || out.Files[path] != valid {
		t.Fatal("valid Gate missing")
	}
}

func TestWindowsCodexEventDelivery(t *testing.T) {
	for _, retrySucceeds := range []bool{false, true} {
		var payloads []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			payloads = append(payloads, string(body))
			if len(payloads) == 1 || !retrySucceeds {
				w.WriteHeader(http.StatusBadGateway)
			}
		}))
		b := newEventBatcher(domain.RunnerTask{ID: "fixture"}, NewClient(server.URL))
		b.addLine("stdout", "fixture")
		ok := b.flushFinal(true)
		server.Close()
		if ok != retrySucceeds || len(payloads) != 2 || payloads[0] != payloads[1] || payloads[0] == "" {
			t.Fatalf("final delivery: %v, %v", ok, payloads)
		}
	}
}
