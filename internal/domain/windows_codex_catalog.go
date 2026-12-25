package domain

import (
	"encoding/hex"
	"reflect"
	"slices"
)

const WindowsCodexVersion = "0.179.0"

// A live login catalog proves discovery only. It cannot lease a LOOP.
const RuntimeCapabilityWindowsCatalog = "windows_codex_catalog_v1"

// Only opaque aliases cross the machine boundary. They identify the same
// login across probes without carrying a user ID, email or workspace name.
type WindowsCodexIdentity struct {
	AccountAlias   string `json:"accountAlias"`
	WorkspaceAlias string `json:"workspaceAlias"`
}

func (id WindowsCodexIdentity) Valid() bool {
	for _, alias := range []string{id.AccountAlias, id.WorkspaceAlias} {
		if _, err := hex.DecodeString(alias); err != nil || len(alias) != 24 {
			return false
		}
	}
	return true
}

type WindowsCodexCatalog struct {
	Identity WindowsCodexIdentity `json:"identity"`
	Version  string               `json:"version"`
	Models   []CLIModel           `json:"models"`
}

func (c WindowsCodexCatalog) Valid() bool {
	if c.Version != WindowsCodexVersion || !c.Identity.Valid() || len(c.Models) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, m := range c.Models {
		if seen[m.ID] || m.DiscoveredReasoningEfforts == nil || len(*m.DiscoveredReasoningEfforts) == 0 ||
			m.ReasoningEfforts != nil || m.Name != "" || m.DefaultEffort != "" || m.ContextWindow != 0 || len(m.Efforts) != 0 {
			return false
		}
		seen[m.ID] = true
		for _, effort := range *m.DiscoveredReasoningEfforts {
			if !(WindowsCodexSelection{Model: m.ID, Effort: effort}).validModel() {
				return false
			}
		}
	}
	return true
}

func (c WindowsCodexCatalog) Matches(s WindowsCodexSelection) bool {
	if c.Identity != s.Identity || c.Version != s.CLIVersion || !c.Valid() {
		return false
	}
	for _, m := range c.Models {
		if m.ID == s.Model && slices.Contains(*m.DiscoveredReasoningEfforts, s.Effort) {
			return true
		}
	}
	return false
}

func (c WindowsCodexCatalog) Runtime(binary string) RunnerRuntime {
	rt := RunnerRuntime{Provider: "codex", AuthMode: RuntimeAuthLocal, BinaryPath: binary, Status: RuntimeStatusOffline}
	if c.Valid() {
		rt.Status, rt.Version, rt.WindowsIdentity = RuntimeStatusOnline, c.Version, c.Identity
		rt.Capabilities = []string{RuntimeCapabilityWindowsCatalog}
	}
	return rt
}

func (r RunnerWorkspaceRequest) WindowsCodexProbe() bool {
	return reflect.DeepEqual(r, RunnerWorkspaceRequest{Operation: RunnerWorkspaceOperationLoginModels, ModelProvider: "codex"})
}

func (r Runner) CanProbeWindowsCodex() bool {
	return r.IsWindows() && r.Arch == "amd64" && r.RunnerVersion == RunnerVersionWindowsCodex &&
		r.Status == RunnerStatusOnline && r.OwnerUserID > 0 && len(r.Runtimes) == 1 &&
		r.Runtimes[0].Provider == "codex" && r.Runtimes[0].AuthMode == RuntimeAuthLocal &&
		r.Runtimes[0].Status != RuntimeStatusDisabled
}

func (rt RunnerRuntime) WindowsCatalogReady() bool {
	return rt.Provider == "codex" && rt.Status == RuntimeStatusOnline && rt.AuthMode == RuntimeAuthLocal &&
		rt.WindowsIdentity.Valid() && rt.Version == WindowsCodexVersion && len(rt.Capabilities) == 1 &&
		(rt.Capabilities[0] == RuntimeCapabilityWindowsCatalog || rt.Capabilities[0] == RuntimeCapabilityWindowsCodex)
}
