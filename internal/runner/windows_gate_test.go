package runner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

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

func TestWindowsCodexRoleStaysInline(t *testing.T) {
	d := &Daemon{}
	inv := &domain.RunnerInvocation{
		WindowsRole: &domain.WindowsCodexRole{Key: "test"}, ArtifactTransfer: true,
		OutputFiles: []string{"test-report.json", "gate.json"}, GateResultPath: "gate.json",
	}
	out := &domain.RunnerTaskOutputs{
		Files:       map[string]string{"test-report.json": "report", "gate.json": "gate"},
		WindowsTest: &domain.WindowsTestExecution{Command: "test-entry"},
	}
	d.uploadTaskOutputs(t.Context(), domain.RunnerTask{Invocation: inv}, out)
	if out.FileBlobs != nil || out.FileErrors != nil || out.WindowsTest.Command != "test-entry" ||
		out.Files["test-report.json"] != "report" || out.Files["gate.json"] != "gate" {
		t.Fatal("secondary upload modified inline role output")
	}
}

func TestWindowsCodexCancelDuringFinalDelivery(t *testing.T) {
	d := &Daemon{controls: map[string]chan string{}, pendingControls: map[string]string{}}
	d.registerTaskControl("job")
	defer d.unregisterTaskControl("job")
	ctx, stop := d.watchWindowsControl(t.Context(), "job")
	defer stop()
	// Final event upload is synchronous. The control channel must remain
	// live even though the command has already exited.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.signalTaskControl("job", domain.RunnerTaskDesiredCancel)
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
			t.Error("cancel lost during final upload")
		}
	}))
	defer server.Close()
	d.client = NewClient(server.URL)
	b := newEventBatcher(domain.RunnerTask{ID: "job"}, d.client)
	b.addLine("stdout", "final")
	if !b.flushFinal(true) || ctx.Err() != context.Canceled {
		t.Fatal("canceled owner task could commit")
	}
}

func TestWindowsCodexVerifyBeforeCommit(t *testing.T) {
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{`{"status":"running","desiredState":""}`, true},
		{`{"status":"running","desiredState":"cancel"}`, false},
		{`{"status":"success"}`, false},
		{`{}`, false},
		{"", false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/runners/tasks/job/control" {
				t.Error("wrong control request")
			}
			if tc.raw == "" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			_, _ = io.WriteString(w, tc.raw)
		}))
		d := Daemon{client: NewClient(s.URL)}
		err := d.confirmWindowsCommit(t.Context(), "job")
		s.Close()
		if (err == nil) != tc.ok {
			t.Errorf("control %s: %v", tc.raw, err)
		}
	}
}
