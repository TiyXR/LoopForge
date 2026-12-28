package domain

import (
	"fmt"
	"slices"
	"strings"
)

// Windows direct execution is an explicit, unisolated project choice.
// Profile IDs alone never opt an existing workflow into direct execution.
const (
	SandboxDriverWindowsDirect = "windows-direct"
	WindowsDirectCapability    = "windows-direct-v1"
	WindowsSystemCapability    = "windows-system-v1"
	WindowsExecutionBackground = "background"
	WindowsExecutionSystem     = "system"
	WindowsExecutionDesktop    = "desktop"
	WindowsDesktopProvider     = "windows-desktop"
	WindowsDirectPrefix        = "windows-direct-"
)

func (p SandboxProfile) ValidateWindowsDirect() error {
	if p.Driver != SandboxDriverWindowsDirect || strings.TrimSpace(p.DirectRunnerID) == "" || p.Shared ||
		strings.TrimSpace(p.ProjectID) == "" || p.ProjectID == "platform" || p.ID != WindowsDirectPrefix+p.ProjectID+"-"+p.DirectRunnerID {
		return fmt.Errorf("Windows direct execution requires a private project profile named windows-direct-<projectId>-<runnerId> and directRunnerId")
	}
	if p.NetworkDisabled || p.ReadOnlyRootFS || p.Privileged || p.DependencyCache || p.Dockerfile != nil || p.DockerfileID != "" {
		return fmt.Errorf("Windows direct execution is unisolated and cannot apply sandbox settings")
	}
	return p.ValidateResourceLimits()
}

func (n WorkflowNode) ValidateWindowsExecution(direct bool) error {
	if n.WindowsExecution == "" {
		return nil
	}
	if !direct || n.Type != "script" {
		return fmt.Errorf("node %s windowsExecution requires a Windows direct script", n.ID)
	}
	switch n.WindowsExecution {
	case WindowsExecutionBackground, WindowsExecutionSystem:
	case WindowsExecutionDesktop:
		for _, output := range n.ArtifactOutputs {
			if !SafeWorkspaceRelPath(output.Path) || strings.Contains(output.Path, ":") || !strings.HasSuffix(strings.ToLower(output.Path), ".png") {
				return fmt.Errorf("node %s requires workspace-relative desktop PNG outputs", n.ID)
			}
		}
	default:
		return fmt.Errorf("node %s has invalid windowsExecution %q", n.ID, n.WindowsExecution)
	}
	return nil
}

func (wf WorkflowDefinition) ValidateDirectSelection(p SandboxProfile) error {
	for _, node := range wf.Nodes {
		if err := node.ValidateWindowsExecution(p.Driver == SandboxDriverWindowsDirect); err != nil {
			return err
		}
	}
	if p.Driver != SandboxDriverWindowsDirect {
		if wf.DirectRunnerID != "" {
			return fmt.Errorf("directRunnerId requires a fixed Windows direct profile")
		}
		return nil
	}
	if err := p.ValidateWindowsDirect(); err != nil {
		return err
	}
	if wf.DirectRunnerID != p.DirectRunnerID || wf.AutoSelectSandbox || wf.Generic || wf.Shared || wf.ProjectID != p.ProjectID || wf.SandboxProfileID != p.ID {
		return fmt.Errorf("Windows direct execution requires explicit directRunnerId %q on a private workflow in the same project", p.DirectRunnerID)
	}
	return nil
}

// Offline means the configured desktop is waiting for an interactive session.
// An absent or disabled provider cannot accept desktop workflows.
func (r Runner) WindowsDesktopStatus() string {
	if !r.windowsRunnerOnline() {
		return RuntimeStatusDisabled
	}
	for _, rt := range r.Runtimes {
		if rt.Provider != WindowsDesktopProvider {
			continue
		}
		// Offline records configuration even during Worker pipe rotation.
		// Only an online direct terminal can make a desktop claimable.
		if rt.Status == RuntimeStatusOffline || (rt.Status == RuntimeStatusOnline && r.SupportsWindowsDirect()) {
			return rt.Status
		}
	}
	return RuntimeStatusDisabled
}

func (r Runner) SupportsWindowsDirect() bool {
	return r.supportsWindowsTerminal(false)
}

func (r Runner) SupportsWindowsSystem() bool {
	return r.supportsWindowsTerminal(true)
}

func (r Runner) windowsRunnerOnline() bool {
	return r.OS == "windows" && r.Status == RunnerStatusOnline && versionAtLeast(r.RunnerVersion, RunnerVersionDockerExit)
}

func (r Runner) supportsWindowsTerminal(system bool) bool {
	if !r.windowsRunnerOnline() {
		return false
	}
	for _, rt := range r.Runtimes {
		if rt.Provider == "terminal" && rt.Status == RuntimeStatusOnline && slices.Contains(rt.Capabilities, WindowsDirectCapability) &&
			(!system || slices.Contains(rt.Capabilities, WindowsSystemCapability)) {
			return true
		}
	}
	return false
}
