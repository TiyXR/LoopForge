package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"encoding/json"
	"strings"
	"testing"
)

func TestWindowsCodexMaterialFromOwnerRole(t *testing.T) {
	f, wf, _ := windowsCodexVersionFixture(t, domain.RunnerVersionWindowsRoles, true)
	role, _ := f.s.Agent(wf.Nodes[0].AgentID)
	for _, name := range []string{"../notes.csv", "workspace/../../other", "C:/outside.txt", "inputs/.codex/session", "*.csv", "./a.txt", "docs\\bad.txt"} {
		role.WindowsMaterialPath = name
		role.Prompt = "Read " + name + " and call submit_gate_result"
		if res := cvBRequest(t, f, "PUT", "/api/agents", role, true); res.Code != 400 {
			t.Fatalf("accepted material %q", name)
		}
	}
	role.WindowsMaterialPath = "本周/编码/示例.csv"
	role.Prompt = "Read " + role.WindowsMaterialPath + " and call submit_gate_result"
	if res := cvBRequest(t, f, "PUT", "/api/agents", role, true); res.Code != 200 {
		t.Fatalf("role %d", res.Code)
	}
	catalog := catalogAgents([]domain.AgentDefinition{role})
	if catalog[0].ExecutionRunnerID != role.ExecutionRunnerID || catalog[0].WindowsMaterialPath != "" {
		t.Fatal("the compact catalog should include the binding but not the material")
	}
	req := map[string]any{"projectId": wf.ProjectID, "workflowId": wf.ID, "materialSHA256": strings.Repeat("d", 64)}
	check := cvBRequest(t, f, "POST", "/api/runs/preflight", req, true)
	var p engine.SOPRunPreflight
	if check.Code != 200 || json.Unmarshal(check.Body.Bytes(), &p) != nil || p.Blocker != "" || p.WindowsCodex == nil ||
		p.WindowsCodex.MaterialPath != role.WindowsMaterialPath || !p.WindowsCodex.ValidMaterial() {
		t.Fatalf("material preflight failed: %d %s", check.Code, p.Blocker)
	}
	delete(req, "materialSHA256")
	req["windowsCodex"] = p.WindowsCodex
	p.WindowsCodex.MaterialPath = "other.csv"
	if res := cvBRequest(t, f, "POST", "/api/runs", req, true); res.Code != 409 || len(f.s.RunnerTasks()) != 0 {
		t.Fatalf("changed material accepted %d", res.Code)
	}
}
