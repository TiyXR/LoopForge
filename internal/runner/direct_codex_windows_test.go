package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

type testCodexHost struct {
	*testBackgroundWorker
	enabled atomic.Bool
}

func (h *testCodexHost) CodexReady() bool { return h.enabled.Load() }

func codexFixture() domain.RunnerTask {
	v := fixtureTask()
	v.Provider, v.Command, v.Prompt, v.LeaseOwner, v.MaxAttempts = "codex", "", "示例", v.RunnerID, 1
	v.Invocation = &domain.RunnerInvocation{RunID: v.RunID, NodeID: v.NodeID, InvocationID: "once", CredentialSource: domain.RuntimeAuthLocal,
		Executor: domain.ExecutorDefinition{Kind: "codex", Model: "fixture", Protocol: "jsonl", Args: []string{"exec", "--json", "--sandbox", "workspace-write", "--skip-git-repo-check"}}, Agent: domain.AgentDefinition{ID: "agent"},
		Repository:    &domain.RunnerRepository{CloneURL: "https://example.invalid/sample.git", WorkBranch: "sample"},
		GitHTTPUserID: 7, ReportOutputs: true, ArtifactTransfer: true, GateResultPath: "gate.json", OutputFiles: []string{"gate.json"}}
	return v
}

func TestDesktopCodexDispatch(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	task := codexFixture()
	task.Workspace = "runs/run/workspace"
	bg := &testBackgroundWorker{ready: true, execute: func(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		return CompleteRequest{}, errors.New("unexpected fallback")
	}}
	h := &testCodexHost{testBackgroundWorker: &testBackgroundWorker{ready: true}}
	var withdraw atomic.Bool
	var starts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/start") {
			starts.Add(1)
			if withdraw.Load() {
				h.enabled.Store(false)
			}
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	d := &Daemon{cfg: Config{WindowsService: true, Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: t.TempDir(), BackgroundWorker: bg}, state: daemonState{RunnerID: "target"}, client: NewClient(srv.URL), controls: map[string]chan string{}, pendingControls: map[string]string{}, runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: "online"}}}
	code := 0
	h.execute = func(_ context.Context, v domain.RunnerTask, _ func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		if v.Invocation.GitHTTPUserID != 0 || v.Prompt != task.Prompt || v.Invocation.Executor.Model != "fixture" {
			t.Error("projection")
		}
		return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &code, Outputs: &domain.RunnerTaskOutputs{Files: map[string]string{"gate.json": "{}"}}}, nil
	}
	for _, state := range []struct {
		worker       BackgroundWorker
		ready, codex bool
	}{
		{nil, false, false}, {h.testBackgroundWorker, true, false}, {h, true, false}, {h, false, true},
	} {
		d.cfg.DesktopWorker = state.worker
		h.ready = state.ready
		h.enabled.Store(state.codex)
		if slices.Contains(d.availableProviders(), "codex") || !slices.Contains(d.availableProviders(), "terminal") || d.dispatchBackground(t.Context(), task).Status != domain.RunnerTaskFailed || starts.Load() != 0 {
			t.Fatal("unavailable host accepted task")
		}
	}
	h.ready = true
	h.enabled.Store(true)
	rt := d.currentRuntimes()
	if !slices.ContainsFunc(rt, func(r domain.RunnerRuntime) bool {
		return r.Provider == "codex" && r.AuthMode == domain.RuntimeAuthLocal && r.Status == domain.RuntimeStatusOnline && slices.Contains(r.Capabilities, "non_interactive")
	}) {
		t.Fatal("local runtime")
	}
	if !slices.Contains(d.availableProviders(), "codex") {
		t.Error("ready host did not advertise codex")
	}
	got := d.dispatchBackground(t.Context(), task)
	if got.Status != domain.RunnerTaskSuccess || got.Outputs == nil || got.Outputs.Files["gate.json"] != "{}" || h.calls.Load() != 1 {
		t.Fatalf("missing desktop result %+v", got)
	}
	withdraw.Store(true)
	if d.dispatchBackground(t.Context(), task).Status != domain.RunnerTaskFailed || h.calls.Load() != 1 || starts.Load() != 2 {
		t.Fatal("withdrawn during start")
	}
	withdraw.Store(false)
	h.enabled.Store(true)
	h.execute = func(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		return CompleteRequest{}, errors.New("lost")
	}
	if got = d.dispatchBackground(t.Context(), task); got.Outputs == nil || got.Outputs.RecoveryState != domain.RunRecoveryRetryDecision || h.calls.Load() != 2 {
		t.Fatal("unknown result")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.execute = func(work context.Context, _ domain.RunnerTask, _ func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
		cancel()
		<-work.Done()
		return CompleteRequest{Status: domain.RunnerTaskCanceled}, nil
	}
	if d.dispatchBackground(ctx, task).Status != domain.RunnerTaskCanceled || h.calls.Load() != 3 || bg.calls.Load() != 0 {
		t.Fatal("cancel or fallback")
	}
}

func TestDesktopCodexCancelDuringUploadKeepsProcessTreeExit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		observedAttempt int
	}{
		{"observed", 1},
		{"legacy", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := codexFixture()
			task.Workspace = "runs/run/workspace"
			task.Invocation.OutputFiles = append(task.Invocation.OutputFiles, "result.txt")
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			stopped := make(chan struct{})
			completed := make(chan CompleteRequest, 1)
			var uploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/runners/tasks/" + task.ID + "/output-file":
					body, err := io.ReadAll(r.Body)
					if err != nil || r.Method != http.MethodPut || r.URL.Query().Get("path") != "result.txt" || string(body) != "result" {
						t.Errorf("unexpected upload: %q, %v", body, err)
					}
					if uploads.Add(1) != 1 {
						t.Error("output upload retried after cancellation")
						return
					}
					cancel()
					select {
					case <-r.Context().Done():
						close(stopped)
					case <-time.After(3 * time.Second):
						t.Error("upload request did not stop")
					}
					return
				case "/runners/tasks/" + task.ID + "/complete":
					var req CompleteRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
					}
					completed <- req
				}
				w.Write([]byte("{}"))
			}))
			defer srv.Close()

			endpoint, _ := localFixture(t, true, testPeer, func(_ context.Context, v domain.RunnerTask, _ func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
				if err := os.MkdirAll(v.Workspace, 0700); err != nil {
					return CompleteRequest{}, err
				}
				if err := os.WriteFile(filepath.Join(v.Workspace, "result.txt"), []byte("result"), 0600); err != nil {
					return CompleteRequest{}, err
				}
				code := 0
				return CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &code, Result: "finished", ProcessTreeExitedAttempt: tc.observedAttempt,
					Outputs: &domain.RunnerTaskOutputs{Files: map[string]string{"gate.json": "{}"}}}, nil
			}, codexSource{ready: func() bool { return true }})
			waitPipeCodex(t, endpoint, true)
			d := &Daemon{cfg: Config{WindowsService: true, Direct: true, TerminalOnly: true, DefaultWorkspaceRoot: t.TempDir(),
				DesktopWorker: endpoint, BackgroundWorker: &testBackgroundWorker{ready: true}}, state: daemonState{RunnerID: task.RunnerID},
				client: NewClient(srv.URL), controls: map[string]chan string{}, pendingControls: map[string]string{}}
			result := d.dispatchBackground(ctx, task)
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("no confirmed cancellation during output upload")
			}
			d.finishTask(task.ID, result)
			select {
			case req := <-completed:
				want := CompleteRequest{Status: domain.RunnerTaskCanceled, ProcessTreeExitedAttempt: tc.observedAttempt}
				if !reflect.DeepEqual(req, want) {
					t.Fatalf("completion = %+v, want %+v", req, want)
				}
			default:
				t.Fatal("no completion for original task")
			}
		})
	}
}

func TestDesktopCodexProjection(t *testing.T) {
	v := codexFixture()
	v.Invocation.RepositoryPreparationFallback = true
	v.Invocation.AgentCLIAPIKey = "omit"
	v.Invocation.GitUserEmail = "fixture@example.invalid"
	v.Invocation.Agent.Prompt = "role"
	v.Invocation.Agent.Rules = []string{"rule"}
	wire, err := ProjectDesktopCodexTask(v)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ProjectDesktopCodexTask(wire)
	i := wire.Invocation
	if err != nil || !reflect.DeepEqual(wire, again) || i.GitHTTPUserID != 0 || i.AgentCLIAPIKey != "" || i.RepositoryPreparationFallback || !i.DisableBrowser ||
		i.GitUserEmail != v.Invocation.GitUserEmail || i.Agent.Prompt != "role" || !slices.Equal(i.Agent.Rules, v.Invocation.Agent.Rules) || !reflect.DeepEqual(i.Executor, v.Invocation.Executor) || i.Repositories[0].WorkBranch != "sample" {
		t.Fatal("unexpected desktop projection", err)
	}
	for name, change := range map[string]func(*domain.RunnerTask){
		"profile": func(v *domain.RunnerTask) { v.Sandbox.Profile.Environment = map[string]string{"CoDeX_HoMe": "other"} },
		"flags": func(v *domain.RunnerTask) {
			v.Invocation.Executor.Args = append(v.Invocation.Executor.Args, "-c", "model_provider=other")
		},
		"prompt flag": func(v *domain.RunnerTask) { v.Prompt = "--profile=other" },
		"personal":    func(v *domain.RunnerTask) { v.Invocation.CredentialSource = domain.RuntimeAuthPersonal },
		"key":         func(v *domain.RunnerTask) { v.Invocation.CodexAPIKey = "fixture" },
		"token":       func(v *domain.RunnerTask) { v.Invocation.Repository.GitToken = "fixture" },
		"remote": func(v *domain.RunnerTask) {
			v.Invocation.Repository.CloneURL = "https://user@example.invalid/sample.git"
		},
		"multiple": func(v *domain.RunnerTask) {
			v.Invocation.Repositories = []domain.RunnerRepository{*v.Invocation.Repository, *v.Invocation.Repository}
		},
		"action":   func(v *domain.RunnerTask) { v.Action = domain.RunnerTaskActionWindowsSystemScript },
		"command":  func(v *domain.RunnerTask) { v.Command = "fixture" },
		"runner":   func(v *domain.RunnerTask) { v.RunnerID = "other" },
		"retry":    func(v *domain.RunnerTask) { v.Attempt = 2 },
		"provider": func(v *domain.RunnerTask) { v.Provider = domain.WindowsDesktopProvider },
		"executor": func(v *domain.RunnerTask) { v.Invocation.Executor.Kind = "terminal" },
		"mcp":      func(v *domain.RunnerTask) { v.Invocation.Agent.PlatformMCP = true },
		"gate":     func(v *domain.RunnerTask) { v.Invocation.GateResultPath = "other" },
		"path":     func(v *domain.RunnerTask) { v.Invocation.OutputFiles = append(v.Invocation.OutputFiles, "../other") },
	} {
		bad := codexFixture()
		change(&bad)
		if _, err := ProjectDesktopCodexTask(bad); err == nil {
			t.Error("accepted", name)
		}
	}
	code := 0
	for _, out := range []*domain.RunnerTaskOutputs{nil, {Files: map[string]string{"other": "raw"}}, {FileBlobs: map[string]domain.ArtifactBlob{"gate.json": {}}}, {FreshOutputFiles: []string{"other"}}} {
		if validDesktopCodexResult(wire, CompleteRequest{Status: domain.RunnerTaskSuccess, ExitCode: &code, Outputs: out}) {
			t.Error("accepted invalid result")
		}
	}
}

func TestDesktopCodexPreflight(t *testing.T) {
	h := &testCodexHost{testBackgroundWorker: &testBackgroundWorker{ready: true}}
	h.enabled.Store(true)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ClaimRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if requests.Add(1) == 1 {
			if !req.Preflight || !slices.Contains(req.AvailableRuntimes, "codex") {
				t.Error("preflight")
			}
			h.enabled.Store(false)
			w.Write([]byte(`{"taskAvailable":true}`))
			return
		}
		if !req.NoWait || slices.Contains(req.AvailableRuntimes, "codex") || !slices.Contains(req.AvailableRuntimes, "terminal") || req.Capacity != 1 {
			t.Error("stale claim")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	d := &Daemon{cfg: Config{WindowsService: true, Direct: true, DesktopWorker: h, BackgroundWorker: &testBackgroundWorker{ready: true}, DisableAutoUpdate: true}, client: NewClient(srv.URL), runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: "online"}}}
	if _, found, err := d.claimTaskUncoordinated(t.Context(), nil, d.claimCapacity()); err != nil || found || requests.Load() != 2 {
		t.Fatal("claim", err)
	}
	d.running = 1
	if d.claimCapacity() != 0 {
		t.Fatal("busy")
	}
}

func TestDesktopCodexRepositoryScope(t *testing.T) {
	for _, tc := range []struct {
		name, remote, scope string
		allow               bool
	}{
		{"loopback", "http://127.0.0.1:18080/sample.git", "other.example.org", true},
		{"other-host", "https://sample.example.org/sample.git", "other.example.org", true},
		{"other-port", "https://sample.example.org:8443/sample.git", "sample.example.org", true},
		{"other-protocol", "http://sample.example.org/sample.git", "sample.example.org", true},
		{"target-https", "https://SAMPLE.example.org:443/sample.git", "sample.example.org", false},
		{"target-http", "http://127.0.0.1:18080/sample.git", "http://127.0.0.1:18080", false},
		{"ssh", "git@example.org:group/sample.git", "", false},
		{"file", "file:///D:/sample.git", "", false},
		{"drive", "D:/sample.git", "", false},
		{"backslash", `D:\sample.git`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := codexFixture()
			inv := v.Invocation
			inv.Repository.CloneURL = tc.remote
			inv.Repositories = []domain.RunnerRepository{*inv.Repository}
			inv.GitHTTPUserID = 0
			if tc.scope != "" {
				inv.GitHTTPCredentials = map[string]domain.GitHTTPExecutionCredential{tc.scope: {Token: "synthetic-marker"}}
			}
			wire, err := ProjectDesktopCodexTask(v)
			if !tc.allow {
				if err == nil {
					t.Fatal("accepted unsupported checkout")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			again, err := ProjectDesktopCodexTask(wire)
			if err != nil || !reflect.DeepEqual(wire, again) || wire.Invocation.GitHTTPCredentials != nil ||
				wire.Invocation.Repositories[0].CloneURL != tc.remote || inv.GitHTTPCredentials[tc.scope].Token != "synthetic-marker" {
				t.Fatal("unexpected repository projection")
			}
		})
	}
}
