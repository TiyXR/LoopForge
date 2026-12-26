package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/domain"
)

var errWindowsPrivateHome = errors.New("Windows Codex 任务临时登录环境不可用")

// Only fixed errors may cross the runner connection, never native paths,
// grant/issuer diagnostics or CLI output.
func WindowsCodexError(err error) string {
	for _, known := range []error{errWindowsLogin, errWindowsProvider, errWindowsIdentity, errWindowsModels, ErrWindowsEventDelivery,
		errWindowsEvents, errWindowsRerouted, errWindowsRead, errWindowsGate, errWindowsUsage, errWindowsModel, errWindowsMaterial,
		errWindowsCheckout, errWindowsCheckoutChange, errWindowsTest, errWindowsCleanup, errWindowsPrivateHome} {
		if errors.Is(err, known) || err != nil && err.Error() == known.Error() {
			return known.Error()
		}
	}
	return "Windows Codex CLI 或 MXC 沙箱检查失败"
}

// Stage just the approved material. The source and the private login
// directory are outside the one-shot MXC workspace.
func (s *WindowsCodex) stageMaterial(base string, selection domain.WindowsCodexSelection) error {
	s.selection = selection
	text, err := windowsMaterial(filepath.Join(base, "materials"), selection)
	if err != nil {
		return err
	}
	rel := filepath.FromSlash(selection.MaterialPath)
	if err := os.MkdirAll(filepath.Join(s.workspace, filepath.Dir(rel)), 0700); err != nil {
		return errWindowsMaterial
	}
	if digest, err := WriteWorkspaceFile(s.workspace, rel, text, "missing"); err != nil || digest != selection.MaterialSHA256 {
		return errWindowsMaterial
	}
	return nil
}

func windowsMaterial(base string, selection domain.WindowsCodexSelection) (string, error) {
	if !selection.ValidMaterial() {
		return "", errWindowsMaterial
	}
	root, rel, err := openWorkspacePath(base, filepath.Join(base, filepath.FromSlash(selection.MaterialPath)))
	if err != nil {
		return "", errWindowsMaterial
	}
	defer root.Close()
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return "", errWindowsMaterial
	}
	raw, err := root.ReadFile(rel)
	if err != nil || strings.TrimSpace(string(raw)) == "" || WorkspaceContentSHA(string(raw)) != selection.MaterialSHA256 {
		return "", errWindowsMaterial
	}
	return string(raw), nil
}

func (s *WindowsCodex) material() (string, error) {
	if s.role != nil {
		raw, err := readWorkspaceFile(s.home.Path(), filepath.Join(s.home.Path(), windowsRoleSchema))
		if err != nil || string(raw) != s.role.Schema {
			return "", errWindowsMaterial
		}
		return "", nil
	}
	return windowsMaterial(s.workspace, s.selection)
}

// This is deliberately a managed-only path. Do not fall back to copying
// the source login, promoting a private HOME file or using a personal key.
func (s *WindowsCodex) stageLogin(ctx context.Context, manager *runnerLoginManager) (func() error, error) {
	source, err := windowsLoginSource()
	if err != nil {
		s.requiresProbe = ctx.Err() == nil
		return nil, err
	}
	lease, err := newRunnerLoginLease(ctx, manager, source, false)
	if err != nil {
		if ctx.Err() == nil && !WindowsCodexLoginCurrent(s.selection.Identity) {
			s.requiresProbe = true
			return nil, errWindowsLogin
		}
		return nil, errWindowsPrivateHome
	}
	identity, err := windowsLoginIdentity(lease.snapshot)
	if err != nil || identity != s.selection.Identity {
		lease.close()
		s.requiresProbe = ctx.Err() == nil
		return nil, errWindowsIdentity
	}
	credential, err := lease.credential()
	if err != nil {
		lease.close()
		return nil, errWindowsPrivateHome
	}
	home := s.home
	home.Rel = filepath.Join(home.Rel, ".codex")
	dir, err := openAgentCLIHome(home)
	if err != nil {
		lease.close()
		return nil, errWindowsPrivateHome
	}
	if err := dir.WriteFile("auth.json", credential, 0600); err != nil {
		dir.Close()
		lease.close()
		return nil, errWindowsPrivateHome
	}
	command := s.command
	s.command = WithCommandEnvironment(command, lease.environment())
	return func() error {
		lease.close()
		s.command = command
		err := dir.Remove("auth.json")
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return errors.Join(err, dir.Close())
	}, nil
}

// Only owner verification may withdraw the shared catalog. Errors from the
// task's private home and per-turn usage lookup stay local to its invocation.
func (s *WindowsCodex) checkOwner(ctx context.Context) (err error) {
	tmp := filepath.Join(s.home.Path(), "tmp")
	if info, statErr := os.Stat(tmp); statErr != nil || !info.IsDir() {
		return errWindowsPrivateHome
	}
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	defer func() {
		if err != nil && probe.Err() == nil {
			s.requiresProbe = true
		}
	}()
	catalog, err := windowsOwnerCatalog(probe, s.binary, tmp)
	if err != nil {
		return err
	}
	if catalog.Identity != s.selection.Identity {
		return errWindowsIdentity
	}
	if !catalog.Matches(s.selection) {
		return errWindowsModels
	}
	return nil
}

func (s *WindowsCodex) finishLogin(ctx context.Context, cleanup func() error) error {
	err := cleanup()
	if !WindowsCodexLoginCurrent(s.selection.Identity) {
		s.requiresProbe = ctx.Err() == nil
		return errWindowsIdentity
	}
	if err != nil {
		return errWindowsCleanup
	}
	return nil
}

// Both outcomes require the same CLI proof. Check the account around the
// single bounded usage lookup, including when the service returns null.
func (s *WindowsCodex) actualModel(ctx context.Context, turn *windowsTurn) (windowsCodexEvidence, error) {
	proof, err := turn.checkRollout(s.selection)
	if err != nil {
		return windowsCodexEvidence{}, err
	}
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err = withWindowsAppServer(s.cli(check, append(windowsCodexConfig(), "app-server", "--listen", "stdio://")...), func(a *windowsAppServer) error {
		return a.verifyUsage(turn.thread, s.selection.Identity, &proof)
	})
	if err != nil {
		return windowsCodexEvidence{}, err
	}
	if check.Err() != nil {
		return windowsCodexEvidence{}, windowsEvidenceError{errWindowsUsage, "rpc_timeout"}
	}
	return proof, nil
}

func (a *windowsAppServer) verifyUsage(thread string, identity domain.WindowsCodexIdentity, proof *windowsCodexEvidence) error {
	if err := a.checkProvider(); err != nil {
		return err
	}
	if err := a.checkAccount(identity); err != nil {
		return err
	}
	source, err := a.checkUsage(thread, *proof)
	after := a.checkAccount(identity)
	if err != nil {
		return err
	}
	if after != nil {
		return after
	}
	proof.source = source
	return nil
}

func (t *windowsTurn) emitFailure(err error) {
	attrs := map[string]any{"turnStarted": t.started, "commandStarted": t.commandID != "", "turnCompleted": t.finished}
	if t.role != nil {
		attrs["commandStarted"] = t.role.commandStarted
		t.attachReceipt(attrs)
	}
	var evidence windowsEvidenceError
	if errors.As(err, &evidence) {
		attrs["detail"] = evidence.detail
		err = evidence.error
	}
	kind := "execution"
	if failure, ok := err.(windowsEventFailure); ok {
		kind = string(failure)
	} else {
		switch err {
		case errWindowsRerouted:
			kind = "model_rerouted"
		case errWindowsRead:
			kind = "material_read"
		case errWindowsMaterial:
			kind = "material_input"
		case errWindowsGate:
			kind = "gate_result"
		case errWindowsUsage:
			kind = "missing_usage_proof"
		case errWindowsModel:
			kind = "model_mismatch"
		}
	}
	// A verified Gate answer is useful for comparison, but cannot prove
	// which model ran or turn a failed attribution check into success.
	if t.cliSucceeded && (err == errWindowsUsage || err == errWindowsModel) {
		if line, resultErr := t.result(); resultErr == nil {
			if t.role != nil {
				line = t.role.answer
			}
			attrs["gateVerified"] = true
			attrs["answerSHA256"] = WorkspaceContentSHA(line)
		}
	}
	t.emit(domain.TelemetryEvent{
		Category: "error", Name: "model.error", Phase: "finish", Level: "error",
		Error:      &domain.ErrorObservation{Type: kind},
		Attributes: attrs,
	})
}

func (s *WindowsCodex) runTurn(ctx context.Context, sink EventSink) (line string, err error) {
	material, err := s.material()
	if err != nil {
		return "", err
	}
	if err = s.checkOwner(ctx); err != nil {
		return "", err
	}
	cleanup, err := s.stageLogin(ctx, nativeRunnerLogins)
	if err != nil {
		return "", err
	}
	var outputs *domain.RunnerTaskOutputs
	turn := newWindowsTurn(material, s.selection.MaterialPath, sink)
	turn.home, turn.role = s.home.Path(), s.role
	defer func() {
		if loginErr := s.finishLogin(ctx, cleanup); loginErr != nil {
			line, err = "", loginErr
		}
		if err == nil && ctx.Err() != nil {
			line, err = "", ctx.Err()
		}
		if err == nil {
			s.outputs = outputs
			turn.completed()
		} else if turn.role != nil {
			turn.emitFailure(err)
		}
	}()
	if _, err = s.material(); err != nil {
		return "", err
	}
	process, stop := context.WithCancel(ctx)
	defer stop()
	cmd := s.cli(process, s.command.Argv[1:]...)
	cmd.Stdin = s.command.Stdin
	if err = turn.bindInput(cmd); err != nil {
		return "", err
	}
	_, processErr := runCommand(cmd, func(e domain.TelemetryEvent) {
		turn.observe(e)
		if turn.failure != nil {
			stop()
		}
	})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if turn.input != nil && !turn.input.sent && turn.failure == nil {
		turn.failure = windowsEvidenceError{errWindowsMaterial, "stdin_incomplete"}
	}
	if ownerErr := s.checkOwner(ctx); ownerErr != nil {
		return "", ownerErr
	}
	if _, err = s.material(); err != nil {
		return "", err
	}
	line, err = turn.result()
	var proof windowsCodexEvidence
	if processErr != nil && turn.failure == nil {
		err = processErr
	}
	if err == nil && turn.role != nil {
		outputs, err = turn.roleOutputs(s.workspace, s.selection.GateResultPath)
	}
	if err == nil {
		proof, err = s.actualModel(ctx, turn)
	}
	if turn.finished {
		event := domain.TelemetryEvent{Category: "usage", Name: "usage.final", Phase: "finish", Usage: &turn.usage, Metrics: usageMetrics(turn.usage)}
		if err == nil {
			event.Model = proof.model
			event.Attributes = map[string]any{"source": proof.source, "effort": proof.effort, "authMode": "local", "identity": s.selection.Identity}
		}
		turn.emit(event)
	}
	if err != nil {
		if turn.role == nil {
			turn.emitFailure(err)
		}
		return "", err
	}
	return line, nil
}
