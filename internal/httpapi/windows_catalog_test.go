package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"github.com/gorilla/websocket"
)

func windowsTestCatalog() domain.WindowsCodexCatalog {
	return domain.WindowsCodexCatalog{
		Identity: domain.WindowsCodexIdentity{AccountAlias: "111111111111111111111111", WorkspaceAlias: "222222222222222222222222"}, Version: domain.WindowsCodexVersion,
		Models: []domain.CLIModel{{ID: "live", DiscoveredReasoningEfforts: &[]string{"high"}}},
	}
}

func TestWindowsCodexRefuseExecutionCapability(t *testing.T) {
	f, wf, headers := windowsCodexFixture(t, false)
	rt := windowsTestCatalog().Runtime("codex.exe")
	runtimes := []domain.RunnerRuntime{rt}
	bind := cvBRequest(t, f, "POST", "/api/runners/bind-codes", map[string]any{}, true)
	var issued struct{ Code string }
	if json.Unmarshal(bind.Body.Bytes(), &issued) != nil || issued.Code == "" {
		t.Fatal("missing binding")
	}
	reg := requestWithHeaders(t, f.h, "POST", "/api/runners/register", map[string]any{
		"name": "premature", "os": "windows", "arch": "amd64", "version": domain.RunnerVersionWindowsCodex, "runtimes": runtimes,
	}, map[string]string{"X-Bootstrap-Token": issued.Code})
	if reg.Code != 409 || len(f.s.Runners()) != 1 {
		t.Fatal("registration enabled execution")
	}
	rec := requestWithHeaders(t, f.h, "POST", "/api/runners/heartbeat", domain.RunnerHeartbeat{Version: domain.RunnerVersionWindowsCodex, Runtimes: runtimes}, headers)
	r, _ := f.s.Runner(wf.Nodes[0].ExecutionRunnerID)
	if rec.Code != 200 || r.WindowsCodexReady() || len(r.LoginModels) != 0 {
		t.Fatal("heartbeat enabled execution")
	}
	rt.Capabilities = []string{"windows_codex_catalog_v1"}
	rec = requestWithHeaders(t, f.h, "POST", "/api/runners/heartbeat", domain.RunnerHeartbeat{Version: domain.RunnerVersionWindowsCodex, Runtimes: []domain.RunnerRuntime{rt}}, headers)
	if rec.Code != 409 {
		t.Fatal("legacy discovery accepted")
	}
	r.ID = "new-binding"
	r.Runtimes = []domain.RunnerRuntime{windowsTestCatalog().Runtime("codex.exe")}
	if err := f.s.RegisterRunner(r, false); err != nil {
		t.Fatal(err)
	}
	fresh, _ := f.s.Runner(r.ID)
	if len(fresh.Runtimes) != 1 || fresh.Runtimes[0].WindowsIdentity.Valid() || fresh.Runtimes[0].Status != domain.RuntimeStatusOffline {
		t.Fatal("registration published an unverified catalog")
	}
}

// The HTTP owner endpoint talks to the real control hub over a loopback
// WebSocket. Only the CLI catalog reply is synthetic.
func TestWindowsCodexOwnerCatalogSocket(t *testing.T) {
	f, wf, headers := windowsCodexFixture(t, false)
	server := httptest.NewServer(f.h)
	defer server.Close()
	socket, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/runners/connect", http.Header{"Authorization": []string{headers["Authorization"]}})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	id := wf.Nodes[0].ExecutionRunnerID
	path := "/api/runners/" + id + "/models"
	body := map[string]any{"provider": "codex", "useSaved": true}
	member := f
	member.user, _ = f.s.User(602)
	if rec := cvBRequest(t, member, "POST", path+"/probe", body, true); rec.Code != 403 {
		t.Fatalf("other member probe %d", rec.Code)
	}
	if rec := cvBRequest(t, f, "POST", path+"/probe", map[string]string{"provider": "claude-code"}, true); rec.Code != 409 {
		t.Fatalf("other CLI probe %d", rec.Code)
	}
	if rec := cvBRequest(t, f, "PUT", path, map[string]any{"provider": "codex", "models": []domain.CLIModel{{ID: "manual"}}}, true); rec.Code != 409 {
		t.Fatalf("manual catalog %d", rec.Code)
	}
	probe := func(response domain.RunnerWorkspaceResponse) *httptest.ResponseRecorder {
		t.Helper()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- cvBRequest(t, f, "POST", path+"/probe", body, true) }()
		_ = socket.SetReadDeadline(time.Now().Add(3 * time.Second))
		var msg runnerControlMessage
		if socket.ReadJSON(&msg) != nil || msg.Type != "workspace.request" || msg.WorkspaceRequest == nil || !msg.WorkspaceRequest.WindowsCodexProbe() {
			t.Fatal("owner discovery did not send exactly one bare Codex query")
		}
		if err := socket.WriteJSON(runnerControlMessage{Type: "workspace.response", RequestID: msg.RequestID, WorkspaceResponse: &response}); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-done:
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("probe failed to settle")
		}
		return nil
	}
	c := windowsTestCatalog()
	payload, _ := json.Marshal(c)
	success := domain.RunnerWorkspaceResponse{Status: 200, Payload: payload}
	rec := probe(success)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"source":"runner"`) || strings.Contains(rec.Body.String(), "synthetic") {
		t.Fatalf("discovery failed or used saved models: %d", rec.Code)
	}
	runner, _ := f.s.Runner(id)
	if !runner.Runtimes[0].WindowsCodexReady() || runner.Runtimes[0].WindowsIdentity != c.Identity || len(runner.LoginModels["codex"]) != 1 || runner.LoginModels["codex"][0].ID != "live" ||
		!runner.WindowsCodexReady() || !runner.SupportsProvider("codex") {
		t.Fatal("incorrect catalog or unavailable verified runner")
	}
	if r := runnerViewForUser(runner, 602); r.LoginModels != nil || r.Runtimes[0].WindowsIdentity.Valid() {
		t.Fatal("non-owner received account metadata")
	}
	if rec := cvBRequest(t, f, "POST", "/api/runs", map[string]string{"projectId": wf.ProjectID, "workflowId": wf.ID}, true); rec.Code != 409 || len(f.s.RunnerTasks()) != 0 {
		t.Fatal("catalog enabled a model task")
	}
	rec = probe(domain.RunnerWorkspaceResponse{Status: 502, Error: "private backend error"})
	if rec.Code != 502 || strings.Contains(rec.Body.String(), "private") {
		t.Fatal("private error leaked or stale fallback used")
	}
	runner, _ = f.s.Runner(id)
	if runner.Runtimes[0].WindowsCodexReady() || len(runner.LoginModels) != 0 {
		t.Fatal("failed discovery kept stale credentials")
	}
	if rec = probe(success); rec.Code != 200 {
		t.Fatal("recovery failed")
	}
	c.Identity.WorkspaceAlias = "333333333333333333333333"
	switched, _ := json.Marshal(c)
	if rec = probe(domain.RunnerWorkspaceResponse{Status: 200, Payload: switched}); rec.Code != 502 {
		t.Fatal("workspace switched silently")
	}
	runner, _ = f.s.Runner(id)
	if runner.Runtimes[0].WindowsCodexReady() || len(runner.LoginModels) != 0 {
		t.Fatal("stale login after workspace switch")
	}
}

func TestWindowsCodexStaleCatalogResponse(t *testing.T) {
	f, wf, _ := windowsCodexFixture(t, false)
	id := wf.Nodes[0].ExecutionRunnerID
	owner := f.user.ID
	c := windowsTestCatalog()
	begin := func(rev string) {
		if err := f.s.BeginWindowsCatalogProbe(id, owner, rev); err != nil {
			t.Fatal(err)
		}
	}
	beat := func(rt domain.RunnerRuntime) {
		now := time.Now().UTC()
		if err := f.s.RunnerHeartbeat(id, domain.RunnerHeartbeat{Version: domain.RunnerVersionWindowsCodex, Runtimes: []domain.RunnerRuntime{rt}}, now, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	begin("old")
	begin("new")
	if err := f.s.FinishWindowsCatalogProbe(id, owner, "new", domain.WindowsCodexCatalog{}); err == nil {
		t.Fatal("accepted an empty response")
	}
	if err := f.s.FinishWindowsCatalogProbe(id, owner, "old", c); err == nil {
		t.Fatal("previous response revived catalog")
	}
	beat(c.Runtime("codex.exe"))
	r, _ := f.s.Runner(id)
	if r.Runtimes[0].WindowsCodexReady() || len(r.LoginModels) != 0 {
		t.Fatal("delayed heartbeat revived a revoked catalog")
	}
	begin("current")
	beat(c.Runtime("codex.exe"))
	if err := f.s.FinishWindowsCatalogProbe(id, owner, "current", c); err != nil {
		t.Fatal(err)
	}
	beat(c.Runtime("codex.exe"))
	r, _ = f.s.Runner(id)
	if !r.Runtimes[0].WindowsCodexReady() || len(r.LoginModels) != 1 {
		t.Fatal("ordinary heartbeat dropped a valid catalog")
	}
	for _, disconnection := range []string{"timeout", "disconnect"} {
		begin(disconnection)
		if disconnection == "timeout" {
			f.s.MarkOfflineRunners(time.Minute, time.Now().UTC().Add(2*time.Minute))
		} else if err := f.s.MarkRunnerOffline(id, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		r, _ = f.s.Runner(id)
		if r.Status != domain.RunnerStatusOffline || len(r.LoginModels) != 0 || r.Runtimes[0].WindowsIdentity.Valid() || len(r.Runtimes[0].Capabilities) != 0 {
			t.Fatal("offline machine retained login")
		}
		beat(c.Runtime("codex.exe"))
		if err := f.s.FinishWindowsCatalogProbe(id, owner, disconnection, c); err == nil {
			t.Fatal("delayed probe restored offline catalog")
		}
		r, _ = f.s.Runner(id)
		if r.Runtimes[0].WindowsCodexReady() || len(r.LoginModels) != 0 {
			t.Fatal("reconnected machine did not require a fresh probe")
		}
		begin("reconnected")
		if err := f.s.FinishWindowsCatalogProbe(id, owner, "reconnected", c); err != nil {
			t.Fatal(err)
		}
	}
	begin("lost")
	beat(domain.WindowsCodexCatalog{}.Runtime("codex.exe"))
	if err := f.s.FinishWindowsCatalogProbe(id, owner, "lost", c); err == nil {
		t.Fatal("revoked identity restored by delayed response")
	}
	begin("disabled")
	if err := f.s.SetRunnerRuntimeStatus(id, "codex", domain.RuntimeStatusDisabled, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.s.FinishWindowsCatalogProbe(id, owner, "disabled", c); err == nil {
		t.Fatal("disabled identity restored by delayed response")
	}
}
