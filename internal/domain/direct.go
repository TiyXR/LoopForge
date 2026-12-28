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
	if !direct || n.Type != "script" || (n.WindowsExecution != WindowsExecutionBackground && n.WindowsExecution != WindowsExecutionSystem) {
		return fmt.Errorf("node %s requires a Windows direct script with windowsExecution background or system", n.ID)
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

func (r Runner) SupportsWindowsDirect() bool {
	return r.supportsWindowsTerminal(false)
}

func (r Runner) SupportsWindowsSystem() bool {
	return r.supportsWindowsTerminal(true)
}

func (r Runner) supportsWindowsTerminal(system bool) bool {
	if r.OS != "windows" || r.Status != RunnerStatusOnline || !versionAtLeast(r.RunnerVersion, RunnerVersionDockerExit) {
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
