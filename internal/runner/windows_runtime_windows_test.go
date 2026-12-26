package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
	"golang.org/x/sys/windows"
)

// Stage only a synthetic leased request. Admission is exercised separately;
// Start, events, WebSocket control, completion and stored status use the
// normal loopback platform and execution machine.
func TestWindowsCodexRuntimeLifecycle(t *testing.T) {
	if os.Getenv("LOOPFORGE_TEST_WINDOWS_MXC") != "1" {
		t.Skip("requires local Windows MXC verification")
	}
	t.Setenv("AGENTFLOW_SESSION_SECRET", "synthetic-session-for-runner-test")
	t.Setenv("CODEX_HOME", t.TempDir())
	server, store, engine := newDaemonTestServer(t)
	user, _ := store.User(1)
	root := filepath.Join(t.TempDir(), "原生 任务")
	file := filepath.Join(root, "materials", "材料 A/库存.txt")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := New(Config{ServerURL: server.URL, Name: "runtime", BootstrapToken: windowsBindCode(t, server, user), DefaultWorkspaceRoot: root, StatePath: filepath.Join(root, "state.json")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := d.ensureRegistered(ctx); err != nil {
		t.Fatal(err)
	}
	if len(d.currentRuntimes()) != 1 || len(d.availableProviders()) != 0 {
		t.Fatal("unverified runner must have one offline Codex installation")
	}
	// Start rechecks sharing and the catalog on the loopback platform.
	// Use the lease fixture on both sides without reading any login data.
	id := d.runnerID()
	selection := boundWindowsTask(id, "fixture").Invocation.WindowsCodex
	if err := store.PutProject(domain.Project{ID: selection.ProjectID, OwnerID: user.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRunnerSharedProjects(id, user.ID, []string{selection.ProjectID}); err != nil {
		t.Fatal(err)
	}
	catalog := domain.WindowsCodexCatalog{Version: selection.CLIVersion, Identity: selection.Identity,
		Models: []domain.CLIModel{{ID: selection.Model, DiscoveredReasoningEfforts: &[]string{selection.Effort}}}}
	if err := store.BeginWindowsCatalogProbe(id, user.ID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishWindowsCatalogProbe(id, user.ID, "fixture", catalog); err != nil {
		t.Fatal(err)
	}
	verified := catalog.RuntimeForRunner(d.runtimes[0].BinaryPath, Version())
	d.runtimes[0] = verified
	controlDone := make(chan struct{})
	go func() { defer close(controlDone); d.controlLoop(ctx) }()
	defer func() { cancel(); <-controlDone }()
	waitFor(t, 3*time.Second, "control socket", d.wsOnline.Load)

	for _, mode := range []string{"read", "locked", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			d.mu.Lock()
			d.runtimes[0] = verified
			d.mu.Unlock()
			task := boundWindowsTask(d.runnerID(), mode)
			if err := store.PutRun(domain.Run{ID: task.RunID, Status: "running", Nodes: map[string]*domain.NodeRun{task.NodeID: {NodeID: task.NodeID, Status: "running"}}}); err != nil {
				t.Fatal(err)
			}
			if err := store.PutRunnerTask(task); err != nil {
				t.Fatal(err)
			}
			d.running = 1
			done := make(chan struct{})
			go func() { defer close(done); d.executeTask(ctx, task) }()
			workspace := d.taskWorkspace(task)
			if mode == "locked" {
				// Deny reads of just the disposable probe file through an
				// ordinary file-sharing conflict. The CLI must exit nonzero.
				var handle windows.Handle
				waitFor(t, 4*time.Second, "marker", func() bool {
					matches, _ := filepath.Glob(filepath.Join(workspace, "probe-*"))
					if len(matches) != 1 {
						return false
					}
					p, _ := windows.UTF16PtrFromString(matches[0])
					h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
					if err != nil {
						return false
					}
					handle = h
					return true
				})
				defer windows.CloseHandle(handle)
			}
			var children []uint32
			if mode == "cancel" {
				waitFor(t, 4*time.Second, "live sandbox descendants", func() bool {
					children = windowsTestChildren(t, uint32(os.Getpid()))
					return len(children) >= 2
				})
				t.Logf("cancel at %s, owned process tree including PowerShell=%v", time.Now().UTC().Format(time.RFC3339Nano), children)
				if err := engine.Cancel(task.RunID); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
			case <-time.After(7 * time.Second):
				t.Fatal("runner did not settle")
			}
			final, ok := store.RunnerTask(task.ID)
			if !ok || final.StartedAt == nil || final.CompletedAt == nil || final.LeaseOwner != "" || d.running != 0 || len(d.activeTaskIDs()) != 0 || final.Result != "" {
				t.Fatal("task lifecycle incomplete or probe output escaped")
			}
			exit := -1
			if final.ExitCode != nil {
				exit = *final.ExitCode
			}
			events := store.RunnerTaskEvents(task.ID)
			var started, finished, stopped bool
			for _, event := range events {
				if event.Type == "system" && event.Data == "cancel requested by platform" {
					stopped = true
					continue
				}
				var observation domain.TelemetryEvent
				if event.Type != "observation" || json.Unmarshal([]byte(event.Data), &observation) != nil || observation.Message != observation.Name || strings.Contains(event.Data, "probe-") || strings.Contains(event.Data, ".codex") {
					t.Fatal("raw output or command arguments reached the platform")
				}
				switch observation.Name {
				case "process.started":
					started = true
					if len(children) > 0 && observation.Attributes["pid"] != float64(children[0]) {
						t.Fatal("observed process tree is not the task's Codex process")
					}
				case "process.finished":
					finished = true
				default:
					t.Fatal("unexpected observation")
				}
			}
			if !started || !finished {
				t.Fatalf("process lifecycle missing; status=%s exit=%d error=%s", final.Status, exit, final.Error)
			}
			switch mode {
			case "read":
				if exit != 0 || final.Status != domain.RunnerTaskFailed || !strings.Contains(final.Error, "ChatGPT") {
					t.Fatalf("probe must stop before login; status=%s exit=%d", final.Status, exit)
				}
			case "locked":
				if exit <= 0 || final.Status != domain.RunnerTaskFailed {
					t.Fatalf("nonzero exit not preserved; status=%s exit=%d", final.Status, exit)
				}
			case "cancel":
				run, _ := store.RunState(task.RunID)
				if !stopped || final.Status != domain.RunnerTaskCanceled || run.Status != "cancelled" {
					t.Fatalf("cancel control=%t task=%s run=%s", stopped, final.Status, run.Status)
				}
				waitFor(t, 3*time.Second, "process cleanup", func() bool {
					for _, pid := range children {
						h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
						if err != nil {
							if err == windows.ERROR_INVALID_PARAMETER {
								continue
							}
							return false
						}
						status, err := windows.WaitForSingleObject(h, 0)
						windows.CloseHandle(h)
						if err != nil || status != windows.WAIT_OBJECT_0 {
							return false
						}
					}
					return true
				})
				t.Log("cancel control received, run cancelled, process tree gone")
			}
			left, err := filepath.Glob(filepath.Join(filepath.Dir(workspace), ".codex-home-*"))
			if err != nil || len(left) != 0 {
				t.Fatal("private HOME left behind")
			}
			t.Logf("start=%s complete=%s task_exit=%d (absent=-1) status=%s events=%d private_home_removed=true", final.StartedAt.Format(time.RFC3339Nano), final.CompletedAt.Format(time.RFC3339Nano), exit, final.Status, len(events))
		})
	}
}

func boundWindowsTask(runnerID, runID string) domain.RunnerTask {
	const gate = ".agentflow/gate-results/read/attempt-1.json"
	selected := &domain.WindowsCodexSelection{RunnerID: runnerID, OwnerUserID: 1, ProjectID: "fixture", NodeID: "read", AgentID: "reader", AgentVersion: 1, CLIVersion: "0.179.0", Model: "synthetic", Effort: "high", GateResultPath: gate}
	selected.Identity = domain.WindowsCodexIdentity{AccountAlias: "111111111111111111111111", WorkspaceAlias: "222222222222222222222222"}
	const prompt = "Read 材料 A/库存.txt and call submit_gate_result"
	selected.MaterialPath, selected.MaterialSHA256 = "材料 A/库存.txt", runtime.WorkspaceContentSHA("synthetic")
	selected.RunnerVersion, selected.AuthMode = Version(), domain.RuntimeAuthLocal
	selected.WorkflowID, selected.WorkflowRevision, selected.SandboxProfileID = "wf", 1, "native"
	selected.AgentPromptHash = domain.ContentHash(prompt)
	until := time.Now().Add(time.Minute)
	return domain.RunnerTask{
		ID: "rt-" + runID, RunnerID: runnerID, RunID: runID, NodeID: "read", Provider: "codex", Prompt: prompt,
		Workspace: "runs/" + runID + "/workspace", Status: domain.RunnerTaskLeased, LeaseOwner: runnerID, LeaseUntil: &until, Attempt: 1, MaxAttempts: 1,
		Sandbox: &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: "native", ProjectID: "fixture", Driver: domain.SandboxDriverNative}},
		Invocation: &domain.RunnerInvocation{
			WindowsCodex: selected, RunID: runID, NodeID: "read", InvocationID: "invocation", CredentialSource: domain.RuntimeAuthLocal,
			Executor:       domain.ExecutorDefinition{ID: "codex", Kind: "codex", Protocol: "jsonl", Model: selected.Model, Effort: selected.Effort},
			Agent:          domain.AgentDefinition{ID: "reader", Version: 1, ProjectID: "fixture", ExecutionRunnerID: runnerID, WindowsMaterialPath: selected.MaterialPath, Prompt: prompt, ExecutorID: "codex", Model: selected.Model, Effort: selected.Effort},
			DisableBrowser: true, ReportOutputs: true, GateResultPath: gate, OutputFiles: []string{gate},
		},
	}
}

func windowsTestChildren(t *testing.T, parent uint32) []uint32 {
	t.Helper()
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	pids := map[uint32][]uint32{}
	shells := map[uint32]bool{}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ParentProcessID == parent && !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "codex.exe") {
			continue
		}
		pids[entry.ParentProcessID] = append(pids[entry.ParentProcessID], entry.ProcessID)
		if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "powershell.exe") {
			shells[entry.ProcessID] = true
		}
	}
	children := pids[parent]
	for i := 0; i < len(children); i++ {
		children = append(children, pids[children[i]]...)
	}
	for _, pid := range children {
		if shells[pid] {
			return children
		}
	}
	return nil
}
