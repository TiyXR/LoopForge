package domain

import (
	"encoding/hex"
	"reflect"
	"slices"
)

const WindowsCodexVersion = "0.179.0"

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
	return c.RuntimeForRunner(binary, RunnerVersionWindowsCodex)
}

// The CLI reports a catalog, never the runner's execution protocol.
func (c WindowsCodexCatalog) RuntimeForRunner(binary, runnerVersion string) RunnerRuntime {
	rt := RunnerRuntime{Provider: "codex", AuthMode: RuntimeAuthLocal, BinaryPath: binary, Status: RuntimeStatusOffline}
	if capability := WindowsCodexCapability(runnerVersion); capability != "" && c.Valid() {
		rt.Status, rt.Version, rt.WindowsIdentity = RuntimeStatusOnline, c.Version, c.Identity
		rt.Capabilities = []string{capability}
	}
	return rt
}

func (r RunnerWorkspaceRequest) WindowsCodexProbe() bool {
	return reflect.DeepEqual(r, RunnerWorkspaceRequest{Operation: RunnerWorkspaceOperationLoginModels, ModelProvider: "codex"})
}

func (r Runner) CanProbeWindowsCodex() bool {
	return r.IsWindows() && r.Arch == "amd64" && r.Status == RunnerStatusOnline && r.OwnerUserID > 0 &&
		!r.NativeSandboxAvailable && (!r.SerialWindowsRunner() || r.MaxConcurrency == 1 && r.RunLimit == 1) && len(r.Runtimes) == 1 &&
		r.Runtimes[0].WindowsCodexInventoryFor(r.RunnerVersion)
}

// An installation awaiting its owner probe carries no account or capability.
func (rt RunnerRuntime) WindowsCodexInventoryFor(version string) bool {
	if rt.Status == RuntimeStatusOffline {
		return WindowsCodexCapability(version) != "" && rt.Provider == "codex" && rt.AuthMode == RuntimeAuthLocal &&
			len(rt.Capabilities) == 0 && rt.WindowsIdentity == (WindowsCodexIdentity{}) && rt.Version == ""
	}
	return rt.WindowsCodexReadyFor(version)
}
