package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// WindowsCodex owns one run's workspace lease and a fresh CLI HOME beside
// the workspace. It is never registered as a general native sandbox.
type WindowsCodex struct {
	id, workspace, binary string
	home                  AgentCLIHome
	lock                  *os.File
	command               CommandSpec
	selection             domain.WindowsCodexSelection
	role                  *windowsRoleTurn
	checkout              *windowsCheckout
	outputs               *domain.RunnerTaskOutputs
	requiresProbe         bool
}

const windowsCodexVersion = domain.WindowsCodexVersion
const windowsCodexProfile = "loopforge-read"

// Use the same CLI overrides for the probe, Gate and subsequent exec.
// Any legacy sandbox_mode or --sandbox could supersede a named profile.
func windowsCodexConfig() []string {
	return windowsProfile(nil).config(false)
}

type windowsMXC struct{ name, filesystem string }

func windowsProfile(role *windowsRoleTurn) windowsMXC {
	if role != nil && role.profile.name != "" {
		return role.profile
	}
	return windowsMXC{windowsCodexProfile, `{":minimal"="read",":workspace_roots"="read"}`}
}

func (p windowsMXC) config(liveSearch bool) []string {
	search := `web_search="disabled"`
	if liveSearch {
		search = `web_search="live"`
	}
	return []string{
		"-c", `windows.sandbox="mxc"`,
		"-c", `default_permissions="` + p.name + `"`,
		"-c", "permissions." + p.name + ".filesystem=" + p.filesystem,
		"-c", "permissions." + p.name + ".network.enabled=false",
		"-c", `approval_policy="never"`,
		"-c", `cli_auth_credentials_store="file"`,
		"-c", "project_doc_max_bytes=0",
		"-c", "project_root_markers=[]",
		"-c", "allow_login_shell=false",
		"-c", "skills.include_instructions=false",
		"-c", search,
		"-c", "features.apps=false",
		"-c", "features.plugins=false",
		"-c", "features.multi_agent=false",
		"-c", "features.statsig_gates=false",
		"-c", "analytics.enabled=false",
		"-c", "check_for_update_on_startup=false",
	}
}

func (s *WindowsCodex) ID() string          { return s.id }
func (s *WindowsCodex) Workspace() string   { return s.workspace }
func (s *WindowsCodex) RequiresProbe() bool { return s.requiresProbe }

func (s *WindowsCodex) Close(context.Context) error {
	if s.lock == nil {
		return nil
	}
	lease := s.lock
	s.lock = nil
	s.command = CommandSpec{}
	checkoutErr := s.checkout.close()
	s.role, s.outputs, s.checkout = nil, nil, nil
	return errors.Join(checkoutErr, s.removeHome(), unlockFile(lease))
}

func (s *WindowsCodex) removeHome() error {
	if s.home.Rel == "" {
		return nil
	}
	if err := RemoveWorkspaceTree(s.home.Path()); err != nil {
		return err
	}
	s.home = AgentCLIHome{}
	return nil
}

// OpenWindowsCodex receives the local inventory, not the paths reported
// to the server. Never resolve an executable from a task or its workspace.
func OpenWindowsCodex(ctx context.Context, base, runnerID string, inventory []domain.RunnerRuntime, task domain.RunnerTask) (*WindowsCodex, error) {
	if goruntime.GOOS != "windows" || goruntime.GOARCH != "amd64" || task.Action != "" {
		return nil, errors.ErrUnsupported
	}
	if err := task.CheckWindowsCodexTask(runnerID, inventory); err != nil {
		return nil, err
	}
	cli := inventory[0]
	if !filepath.IsAbs(cli.BinaryPath) || !strings.EqualFold(filepath.Base(cli.BinaryPath), "codex.exe") || cli.Version != windowsCodexVersion {
		return nil, errors.New("Windows Codex CLI 版本或安装路径不匹配")
	}
	if !filepath.IsAbs(base) || !filepath.IsLocal(task.RunID) || !filepath.IsLocal(task.Invocation.GateResultPath) {
		return nil, errors.New("Windows Codex 工作区路径无效")
	}
	lease, err := (&Manager{root: base}).acquireLock(ctx, task.RunID)
	if err != nil {
		return nil, err
	}
	dir := AgentCLIHome{Base: base, Rel: filepath.FromSlash(task.Workspace)}
	s := &WindowsCodex{id: task.ID, workspace: dir.Path(), binary: cli.BinaryPath, lock: lease}
	if err := s.open(dir); err != nil {
		return nil, errors.Join(err, s.Close(ctx))
	}
	// Role inputs are downloaded before opening the owner's checkout.
	if task.Invocation.WindowsRole != nil {
		return s, nil
	}
	if err := s.stageMaterial(base, *task.Invocation.WindowsCodex); err != nil {
		return nil, errors.Join(err, s.Close(ctx))
	}
	return s, nil
}

func (s *WindowsCodex) open(dir AgentCLIHome) error {
	root, err := openAgentCLIHome(dir)
	if err != nil {
		return err
	}
	// A fresh one-shot workspace must not inherit files from another run.
	if entries, err := os.ReadDir(dir.Path()); err != nil || len(entries) != 0 {
		root.Close()
		return errors.New("Windows Codex 需要全新工作区")
	}
	if err := root.Close(); err != nil {
		return err
	}
	path, err := os.MkdirTemp(filepath.Dir(s.workspace), ".codex-home-")
	if err != nil {
		return err
	}
	s.home = HostAgentCLIHome(path)
	for _, name := range []string{".codex", "tmp"} {
		if err := os.Mkdir(filepath.Join(path, name), 0700); err != nil {
			return err
		}
	}
	return nil
}

// Prepare builds only the fixed one-shot command. The empty executor path
// stays empty in run-context.json. Never expose the installation or HOME.
func (s *WindowsCodex) Prepare(r *ExecutorRunner, task domain.RunnerTask) (CommandSpec, error) {
	return s.prepare(r, task, nil)
}

func (s *WindowsCodex) prepare(r *ExecutorRunner, task domain.RunnerTask, role *windowsRoleTurn) (CommandSpec, error) {
	inv := task.Invocation
	if s.lock == nil || task.ID != s.id || inv == nil || inv.WindowsCodex == nil || inv.Executor.Kind != "codex" || len(inv.Executor.Args) != 0 || inv.Executor.Binary != "" {
		return CommandSpec{}, errors.ErrUnsupported
	}
	if s.role != nil || task.Prompt == "" || len(task.Prompt) > maxArgvPromptBytes || role == nil && (inv.WindowsRole != nil || s.checkout != nil || task.Prompt != inv.Agent.Prompt) {
		return CommandSpec{}, errors.ErrUnsupported
	}
	// Names are editable independently of the role version. Keep display
	// metadata out of developer_instructions and effort option detection.
	agent := inv.Agent
	agent.Name = "Codex"
	var instructions string
	if role != nil {
		instructions = role.instructions
	}
	remote, err := r.PrepareRemote(s.workspace, RemoteInvocation{
		InvocationID: inv.InvocationID, Executor: inv.Executor, Agent: agent, Assets: inv.Assets, Prompt: task.Prompt,
		Driver: domain.SandboxDriverNative, Options: InvocationOptions{fixedCodexPrompt: true, windowsCodexInstructions: instructions,
			RunID: inv.RunID, NodeID: inv.NodeID, Language: inv.Language, GateResultPath: inv.GateResultPath, DisableBrowser: true, RunnerLogin: true,
		},
	})
	if err != nil {
		return CommandSpec{}, err
	}
	cmd := remote.Command
	if cmd.Provider != "codex" || len(cmd.Argv) < 2 || cmd.Argv[0] != "" || cmd.HookOutput != "" || cmd.Argv[len(cmd.Argv)-1] != task.Prompt {
		return CommandSpec{}, errors.ErrUnsupported
	}
	args := []string{s.binary, "exec", "--json", "--skip-git-repo-check"}
	args = append(args, windowsProfile(role).config(role != nil)...)
	args = append(args, cmd.Argv[1:len(cmd.Argv)-1]...)
	if role != nil {
		if _, err := WriteWorkspaceFile(s.home.Path(), windowsRoleSchema, role.Schema, "missing"); err != nil {
			return CommandSpec{}, errWindowsMaterial
		}
		args = append(args, "--output-schema", filepath.Join(s.home.Path(), windowsRoleSchema))
	}
	if role != nil || inv.WindowsCodex.ValidMaterial() {
		// Expose only the Gate submission directly, outside Code Mode.
		const gate = "mcp_servers." + gateMCPServerID + "."
		args = append(args, "-c", gate+`enabled_tools=["submit_gate_result"]`,
			"-c", gate+`omit_tools_from=["deferred","code_mode"]`)
	}
	// A positional "-" reads stdin. Do not let prompt text become an option.
	prompt := task.Prompt
	if role != nil {
		prompt += role.localContext
	}
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Argv = append(args, "-")
	cmd.CredentialBindings = []CredentialBinding{BindCodex}
	cmd.environment = nil
	cmd = cmd.WithPrivateHomeDir(s.home.Path())
	s.command = cmd
	s.role = role
	s.selection = *inv.WindowsCodex
	s.command.Argv = slices.Clone(cmd.Argv)
	return cmd, nil
}

// Start from Windows system paths only. The Codex and tool processes
// must not inherit the daemon's credentials, overrides or user directory.
func (s *WindowsCodex) cli(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.binary, args...)
	cmd.Dir = s.workspace
	win := os.Getenv("SystemRoot")
	system := filepath.Join(win, "System32")
	home := s.home.Path()
	cmd.Env = appendEnvironment(nil, s.command.environment, map[string]string{
		"SystemRoot": win, "SystemDrive": filepath.VolumeName(win), "WINDIR": win, "ComSpec": filepath.Join(system, "cmd.exe"),
		"PATH": strings.Join([]string{system, filepath.Join(system, "WindowsPowerShell", "v1.0")}, ";"),
		"HOME": home, "USERPROFILE": home, "CODEX_HOME": filepath.Join(home, ".codex"),
		"LOCALAPPDATA": filepath.Join(home, "tmp"), "APPDATA": filepath.Join(home, "tmp"),
		"TMP": filepath.Join(home, "tmp"), "TEMP": filepath.Join(home, "tmp"),
		"GIT_CEILING_DIRECTORIES": filepath.Dir(s.workspace),
	})
	return cmd
}

// No role or material binding means a no-model MXC probe. Catalog-only
// machines cannot open an invocation or claim a LOOP.
func (s *WindowsCodex) Exec(ctx context.Context, command CommandSpec, sink EventSink) (string, error) {
	if s.lock == nil || len(s.command.Argv) == 0 || command.Provider != "codex" || !slices.Equal(s.command.Argv, command.Argv) || command.WorkingDir != "" {
		return "", errors.ErrUnsupported
	}
	if s.role != nil {
		if s.role.used {
			return "", errors.ErrUnsupported
		}
		s.role.used = true
	}
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	version, err := runCommand(s.cli(probe, "--version"), nil)
	if err != nil || strings.TrimSpace(version) != "codex-cli "+windowsCodexVersion {
		if _, statErr := os.Stat(s.binary); err == nil || errors.Is(statErr, os.ErrNotExist) {
			s.requiresProbe = ctx.Err() == nil
		}
		return "", errors.New("Windows Codex CLI 版本检查失败")
	}
	if err := s.checkIsolation(probe, sink); err != nil {
		return "", err
	}
	if s.role == nil && s.selection.MaterialPath == "" && s.selection.MaterialSHA256 == "" {
		return "", nil
	}
	if s.checkout != nil && s.role.Key == "test" {
		if err := s.runRoleTests(ctx, sink); err != nil {
			// This branch cannot fall through to runTurn. Pair the decision
			// with the test process receipt, including on cancellation.
			if sink != nil && s.selection.RequirementID != "" {
				sink(domain.TelemetryEvent{Category: "lifecycle", Name: domain.WindowsTestStopped, Phase: "finish", Timestamp: time.Now().UTC(),
					Attributes: map[string]any{"role": s.role.Key, "roleSHA256": s.role.SHA256, "taskId": s.id}})
			}
			return "", err
		}
	}
	return s.runTurn(ctx, sink)
}
