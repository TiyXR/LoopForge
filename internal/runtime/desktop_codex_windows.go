package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/domain"
)

// DesktopCodex is local to one verified user session. Only the installed CLI
// resolves and manages its saved login. The profile is never sent to the service.
type DesktopCodex struct {
	binary string
	paths  []string
}

func NewDesktopCodex(binary string) (*DesktopCodex, error) {
	if !desktop.ValidCodexExe(binary) {
		return nil, errors.New("desktop Codex executable unavailable")
	}
	cli := &DesktopCodex{binary: binary}
	for _, key := range []string{"USERPROFILE", "HOME", "CODEX_HOME", "APPDATA", "LOCALAPPDATA", "SystemRoot", "TEMP", "TMP", "PATH", "PATHEXT", "ComSpec"} {
		value := os.Getenv(key)
		if value == "" && key != "USERPROFILE" && key != "SystemRoot" && key != "PATH" {
			continue
		}
		if value == "" || (key != "PATH" && key != "PATHEXT" && !filepath.IsAbs(value)) {
			return nil, errors.New("desktop Codex user environment unavailable")
		}
		cli.paths = append(cli.paths, key+"="+value)
	}
	return cli, nil
}

func (c *DesktopCodex) Binary() string { return c.binary }

// Probe never stages login material or opens a conversation.
func (c *DesktopCodex) Probe(ctx context.Context) error {
	root, err := os.MkdirTemp("", "loopforge-desktop-probe-")
	if err != nil {
		return errors.New("desktop Codex probe directory unavailable")
	}
	defer os.RemoveAll(root)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.binary, "app-server")
	configureConsolelessCLI(cmd)
	cmd.Dir, cmd.Env = root, c.paths
	login, _ := runnerLoginSpec("codex")
	models, err := queryLoginModels(ctx, cancel, cmd, login, true)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		return errors.New("desktop Codex model list empty")
	}
	return nil
}

// OpenSandbox keeps the same user paths for exec as for the successful probe.
func (c *DesktopCodex) OpenSandbox(ctx context.Context, id, workspace string, profile domain.SandboxProfile) (Sandbox, error) {
	if profile.Driver != domain.SandboxDriverWindowsDirect || len(profile.Environment) != 0 || len(c.paths) == 0 {
		return nil, errors.New("invalid desktop Codex environment")
	}
	profile.Driver = domain.SandboxDriverLocal
	sb, err := OpenRemoteSandbox(ctx, id, workspace, profile, SandboxRequirements{}, SandboxResources{})
	if err != nil {
		return nil, err
	}
	local, ok := sb.(*localSandbox)
	if !ok {
		_ = sb.Close(ctx)
		return nil, errors.New("desktop Codex requires a local workspace")
	}
	local.baseEnvironment = c.paths
	return local, nil
}
