package domain

import (
	"fmt"
	"slices"
	"strings"
)

// Windows direct execution is an explicit, unisolated project choice.
// The profile ID is also the workflow's opt-in. Never infer it from the OS.
const (
	SandboxDriverWindowsDirect = "windows-direct"
	WindowsDirectCapability    = "windows-direct-v1"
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

func (r Runner) SupportsWindowsDirect() bool {
	if r.OS != "windows" || r.Status != RunnerStatusOnline || !versionAtLeast(r.RunnerVersion, RunnerVersionDockerExit) {
		return false
	}
	for _, rt := range r.Runtimes {
		if rt.Provider == "terminal" && rt.Status == RuntimeStatusOnline && slices.Contains(rt.Capabilities, WindowsDirectCapability) {
			return true
		}
	}
	return false
}
