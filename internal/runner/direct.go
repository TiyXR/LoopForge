package runner

import (
	"fmt"
	"runtime"
	"strings"

	"agentflow/internal/domain"
)

func (cfg Config) ValidateMode() error {
	if cfg.TerminalOnly && (!cfg.Direct || strings.TrimSpace(cfg.ManagedCLIRoot) != "") {
		return fmt.Errorf("terminal-only requires direct mode without managed CLIs")
	}
	if cfg.Direct && runtime.GOOS != "windows" {
		return fmt.Errorf("direct mode requires Windows")
	}
	return nil
}

func (d *Daemon) validateDirectTask(t domain.RunnerTask) error {
	if t.Sandbox == nil || t.Sandbox.Profile.Driver != domain.SandboxDriverWindowsDirect {
		if d.cfg.Direct && t.Sandbox != nil && (strings.TrimSpace(t.Sandbox.Profile.Driver) == "" || strings.TrimSpace(t.Sandbox.Profile.Driver) == domain.SandboxDriverLocal) {
			return fmt.Errorf("direct mode cannot use legacy local profiles")
		}
		if d.cfg.TerminalOnly {
			return fmt.Errorf("terminal-only requires a Windows direct task")
		}
		return nil
	}
	if err := d.validateDirectWorkspace(t); err != nil {
		return err
	}
	if t.Action == domain.RunnerTaskActionCleanupRun {
		return nil
	}
	if t.Command != "" && (t.Provider != terminalProviderKind || t.Invocation == nil || t.Invocation.DirectScriptLanguage == "" || t.Invocation.RunID != t.RunID || t.Invocation.NodeID == "" || t.Invocation.NodeID != t.NodeID) {
		return fmt.Errorf("Windows direct commands require a typed workflow script")
	}
	if d.cfg.TerminalOnly && (t.Action != "" || t.Command == "" || len(invocationRepositories(t.Invocation)) != 0) {
		return fmt.Errorf("terminal-only accepts only repository-free workflow scripts")
	}
	return nil
}

func (d *Daemon) validateDirectWorkspace(t domain.RunnerTask) error {
	p := t.Sandbox.Profile
	if err := domain.ValidateFrozenSandbox(p); err != nil {
		return err
	}
	if runtime.GOOS != "windows" || !d.cfg.Direct || p.DirectRunnerID != d.runnerID() || t.RunnerID != p.DirectRunnerID ||
		!validWorkspaceOwner(t.RunID) || t.Sandbox.Dockerfile != nil || preparesBorrowedCheckout(t.Invocation) {
		return fmt.Errorf("Windows direct task does not match this runner or its frozen workspace")
	}
	root := "runs/" + t.RunID
	if t.Action == domain.RunnerTaskActionCleanupRun && t.Provider == terminalProviderKind && t.Workspace == root {
		return nil
	}
	if t.Action == domain.RunnerTaskActionCleanupRun || t.Workspace != root+"/workspace" {
		return fmt.Errorf("direct task must use its own run workspace")
	}
	return nil
}
