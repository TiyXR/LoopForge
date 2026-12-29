package runner

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

const (
	desktopRefInput   = ".agentflow/inputs/design/notes.bin"
	desktopInline     = ".agentflow/inputs/design/summary.txt"
	desktopStaleInput = ".agentflow/inputs/design/old.txt"
)

func TestDesktopInputProjection(t *testing.T) {
	task := codexFixture()
	ref := domain.RunnerInputFile{Path: desktopRefInput, ArtifactID: "fixture", SHA256: strings.Repeat("1", 64)}
	task.Invocation.Inputs = []domain.RunnerInputFile{
		ref, {Path: desktopInline, Content: "design"},
		{Path: "checkout/notes.bin", ArtifactID: ref.ArtifactID, SHA256: ref.SHA256, Restore: true},
	}
	task.Invocation.StaleInputs = []string{desktopStaleInput}
	projected, err := ProjectDesktopCodexTask(task)
	if err != nil || !reflect.DeepEqual(projected.Invocation.Inputs, task.Invocation.Inputs[:2]) {
		t.Fatalf("project inputs: %+v, %v", projected.Invocation, err)
	}
	second, err := ProjectDesktopCodexTask(projected)
	if err != nil || !reflect.DeepEqual(projected, second) {
		t.Fatal("second projection changed the input", err)
	}
	if err := prepareDesktopInvocation(t.Context(), t.TempDir(), projected.Invocation); err == nil || !strings.Contains(err.Error(), "no file transfer") {
		t.Fatal("referenced artifact accepted without transfer", err)
	}
	for _, path := range []string{"../notes", "checkout/notes", ".agentflow/inputs/x/../notes", desktopRefInput + ":stream", ".agentflow/inputs/NUL", ".agentflow/inputs/design/.. /other", ".agentflow/inputs/\x00"} {
		for _, stale := range []bool{false, true} {
			bad := codexFixture()
			if stale {
				bad.Invocation.StaleInputs = []string{path}
			} else {
				bad.Invocation.Inputs = []domain.RunnerInputFile{{Path: path, Content: "bad"}}
			}
			if _, err := ProjectDesktopCodexTask(bad); err == nil {
				t.Errorf("accepted input path %q (stale: %v)", path, stale)
			}
		}
	}
	for _, transfer := range []bool{true, false} {
		bad := codexFixture()
		bad.Invocation.ArtifactTransfer = transfer
		bad.Invocation.Inputs = []domain.RunnerInputFile{ref}
		if transfer {
			bad.Invocation.Inputs[0].SHA256 = ""
		}
		if _, err := ProjectDesktopCodexTask(bad); err == nil {
			t.Error("accepted reference without digest or transfer")
		}
	}
}

func TestDesktopInputHandoffThroughTaskPipe(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "fixture.exe")
	if err := os.WriteFile(gate, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_GATE_MCP_BINARY", gate)
	cli := desktopTestCLI(t, "inputs")
	base := t.TempDir()
	workspace := filepath.Join(base, "runs", "run", "workspace")
	var checkedOut atomic.Int32
	var started atomic.Int32
	var downloaded atomic.Int32
	transferActive := make(chan struct{})
	transferStopped := make(chan struct{})
	desktop := desktopExecutor{cli: cli, checkSession: func() error { return nil }, codexReady: func() bool { return true },
		checkout: func(_ context.Context, dir string, _ *domain.RunnerInvocation, _ ...bool) error {
			if dir != workspace {
				return fmt.Errorf("unexpected checkout path %q", dir)
			}
			checkedOut.Add(1)
			return os.WriteFile(filepath.Join(dir, "unrelated.txt"), []byte("keep"), 0600)
		},
	}
	endpoint, _ := localFixture(t, true, testPeer, desktop.execute, codexSource{ready: desktop.codexReady})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/start"):
			started.Add(1)
		case strings.HasSuffix(r.URL.Path, "/input-file"):
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer input-fixture" || r.URL.Query().Get("path") != desktopRefInput ||
				checkedOut.Load() == 0 || checkedOut.Load() != started.Load() {
				t.Error("transfer not scoped to the started task and checkout", r.URL.Path)
				http.Error(w, "unexpected transfer", http.StatusForbidden)
				return
			}
			downloaded.Add(1)
			if strings.HasSuffix(r.URL.Path, "/input-cancel/input-file") {
				close(transferActive)
				<-r.Context().Done()
				close(transferStopped)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/input-one/input-file") {
				w.Write([]byte{0, 0xff, 1})
			} else {
				w.Write([]byte{0, 0xff, 2})
			}
			return
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	client.SetSession("input-fixture")
	daemon := &Daemon{cfg: Config{WindowsService: true, Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: base,
		BackgroundWorker: &testBackgroundWorker{ready: true}, DesktopWorker: endpoint}, state: daemonState{RunnerID: "target"}, client: client,
		controls: map[string]chan string{}, pendingControls: map[string]string{}}

	for _, step := range []struct {
		id     string
		sha    string
		stale  []string
		status string
	}{
		{"input-one", fmt.Sprintf("%x", sha256.Sum256([]byte{0, 0xff, 1})), nil, domain.RunnerTaskSuccess},
		{"input-two", fmt.Sprintf("%x", sha256.Sum256([]byte{0, 0xff, 2})), []string{desktopStaleInput}, domain.RunnerTaskSuccess},
		{"input-bad", strings.Repeat("1", 64), nil, domain.RunnerTaskFailed},
		{"input-cancel", strings.Repeat("1", 64), nil, domain.RunnerTaskCanceled},
	} {
		waitPipeCodex(t, endpoint, true)
		if err := os.Remove(filepath.Join(workspace, "child.started")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		task := codexFixture()
		task.ID, task.Workspace = step.id, "runs/run/workspace"
		task.Invocation.Executor.Model, task.Invocation.Executor.Effort = "gpt-6.2-sol", "medium"
		task.Invocation.GateResultPath, task.Invocation.OutputFiles = desktopGate, []string{desktopGate}
		task.Invocation.Inputs = []domain.RunnerInputFile{{Path: desktopRefInput, ArtifactID: "fixture", SHA256: step.sha}, {Path: desktopInline, Content: "design"}}
		if step.id == "input-one" {
			task.Invocation.Inputs = append(task.Invocation.Inputs, domain.RunnerInputFile{Path: desktopStaleInput, Content: "old"})
		}
		task.Invocation.StaleInputs = step.stale
		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		if step.id == "input-cancel" {
			go func() {
				select {
				case <-transferActive:
					cancel()
				case <-ctx.Done():
				}
			}()
		}
		got := daemon.dispatchBackground(ctx, task)
		cancel()
		if got.Status != step.status {
			t.Fatalf("%s: %+v", step.id, got)
		}
		if step.id == "input-bad" {
			if !strings.Contains(got.Error, "checksum mismatch") {
				t.Fatal(got.Error)
			}
			if _, err := os.Stat(filepath.Join(workspace, "child.started")); !os.IsNotExist(err) {
				t.Fatal("Codex started after transfer failed", err)
			}
		}
		if step.id == "input-cancel" {
			select {
			case <-transferStopped:
			case <-time.After(time.Second):
				t.Fatal("input request did not stop")
			}
			if _, err := os.Stat(filepath.Join(workspace, "child.started")); !os.IsNotExist(err) {
				t.Fatal("Codex started after transfer cancellation", err)
			}
		}
	}
	file := filepath.Join(workspace, desktopRefInput)
	got, err := os.ReadFile(file)
	info, statErr := os.Stat(file)
	if err != nil || statErr != nil || string(got) != string([]byte{0, 0xff, 2}) || info.Mode().Perm()&0200 != 0 {
		t.Fatalf("replacement or original read-only input lost: %x %v %v", got, err, statErr)
	}
	if _, err := os.Stat(filepath.Join(workspace, desktopStaleInput)); !os.IsNotExist(err) {
		t.Fatal("declared stale input survived", err)
	}
	if kept, err := os.ReadFile(filepath.Join(workspace, "unrelated.txt")); err != nil || string(kept) != "keep" || downloaded.Load() != 6 {
		t.Fatal("unexpected input request or unrelated file was altered", downloaded.Load(), err)
	}
}
