package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/desktop"
	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName       = "AgentFlowRunner"
	serviceAccount    = `NT SERVICE\AgentFlowRunner`
	workerName        = "AgentFlowRunnerWorker"
	workerAccount     = `NT AUTHORITY\LocalService`
	badConfig         = 2
	scmFailure        = 3
	needsBinding      = 4
	offline           = 5
	unknownBinding    = 6
	stopTimeout       = 7
	workerUnavailable = 8
)

type serviceConfig struct {
	runner.Config
	desktopSID      string
	desktopCodexExe string
}

func parseService(args []string) (serviceConfig, bool) {
	var cfg serviceConfig
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Func(desktop.UserSIDFlag, "designated interactive user SID", func(value string) error {
		sid, err := windows.StringToSid(value)
		if err != nil || !sid.IsValid() || sid.String() != value || cfg.desktopSID != "" {
			return desktop.ErrUser
		}
		cfg.desktopSID = value
		return nil
	})
	fs.Func(desktop.CodexExeFlag, "absolute path of the designated user's Codex executable", func(value string) error {
		if cfg.desktopCodexExe != "" || !desktop.ValidCodexExe(value) {
			return fmt.Errorf("invalid or repeated desktop Codex path")
		}
		cfg.desktopCodexExe = value
		return nil
	})
	fs.StringVar(&cfg.ServerURL, "server", "", "site root")
	fs.StringVar(&cfg.StatePath, "state", "", "machine state.json")
	fs.StringVar(&cfg.DefaultWorkspaceRoot, "workspace", "", "workspace")
	fs.BoolVar(&cfg.SystemOperations, "system-operations", false, "allow explicitly selected system operations")
	update := fs.Bool("auto-update", false, "unsupported by service")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *update {
		return serviceConfig{}, false
	}
	if cfg.desktopCodexExe != "" && cfg.desktopSID == "" {
		return serviceConfig{}, false
	}
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return serviceConfig{}, false
	}
	if u.Scheme != "https" {
		// Only a canonical, explicitly ported local endpoint may use HTTP.
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 || cfg.ServerURL != "http://127.0.0.1:"+strconv.FormatUint(port, 10) {
			return serviceConfig{}, false
		}
	}
	if !filepath.IsAbs(cfg.StatePath) || filepath.Base(cfg.StatePath) != "state.json" || !filepath.IsAbs(cfg.DefaultWorkspaceRoot) {
		return serviceConfig{}, false
	}
	cfg.ServerURL = u.Scheme + "://" + u.Host
	cfg.DisableAutoUpdate = true
	return cfg, true
}

func serviceArgs(c serviceConfig) []string {
	args := []string{"service", "run", "-server", c.ServerURL, "-state", c.StatePath, "-workspace", c.DefaultWorkspaceRoot, "-auto-update=false"}
	if c.SystemOperations {
		args = append(args, "-system-operations")
	}
	if c.desktopSID != "" {
		args = append(args, desktop.TaskArgs(c.desktopSID, c.desktopCodexExe)...)
	}
	return args
}

func installedConfig(c mgr.Config, exe string) (serviceConfig, bool) {
	args, err := windows.DecomposeCommandLine(c.BinaryPathName)
	if err != nil || len(args) < 3 || !strings.EqualFold(args[0], exe) || !slices.Equal(args[1:3], []string{"service", "run"}) ||
		!strings.EqualFold(c.ServiceStartName, serviceAccount) || c.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED || c.StartType != mgr.StartAutomatic || c.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS {
		return serviceConfig{}, false
	}
	return parseService(args[3:])
}

func serviceCLI(args []string) int {
	code := serviceCommand(args)
	if code != 0 {
		fmt.Fprintln(os.Stderr, "service:", map[int]string{badConfig: "invalid configuration or unsupported option", scmFailure: "SCM or service storage failure", needsBinding: "binding required", offline: "heartbeat not confirmed", unknownBinding: "registration uncertain; check platform", stopTimeout: "stop unconfirmed", workerUnavailable: "worker not ready",
			desktopWaiting: "waiting for desktop", desktopConflict: "ambiguous desktop session", desktopUnconfirmed: "desktop not confirmed", desktopDenied: "desktop access denied"}[code])
	}
	return code
}

func parseServiceWait(action string, args []string) (timeout time.Duration, requireReady, ok bool) {
	timeout = 30 * time.Second
	if action == "stop" {
		timeout = controllerStopBudget + 5*time.Second
	}
	fs := flag.NewFlagSet(action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.DurationVar(&timeout, "timeout", timeout, "wait for confirmation")
	if action == "status" {
		fs.BoolVar(&requireReady, "require-ready", false, "wait for execution readiness")
	}
	ok = fs.Parse(args) == nil && fs.NArg() == 0 && timeout > 0
	return
}

func serviceCommand(args []string) int {
	if len(args) == 0 {
		return badConfig
	}
	action := args[0]
	var requireReady bool
	var cfg serviceConfig
	var ok bool
	var timeout time.Duration
	switch action {
	case "worker":
		if len(args) != 1 {
			return badConfig
		}
		if svc.Run(workerName, &serviceHandler{worker: true}) != nil {
			return scmFailure
		}
		return 0
	case "run", "install":
		cfg, ok = parseService(args[1:])
		if !ok {
			return badConfig
		}
		if action == "run" {
			if svc.Run(serviceName, &serviceHandler{cfg: cfg}) != nil {
				return scmFailure
			}
			return 0
		}
	case "start", "stop", "status":
		timeout, requireReady, ok = parseServiceWait(action, args[1:])
		if !ok {
			return badConfig
		}
	default:
		return badConfig
	}
	exe, err := os.Executable()
	if err != nil {
		return scmFailure
	}
	m, err := mgr.Connect()
	if err != nil {
		return scmFailure
	}
	defer m.Disconnect()
	// Check both installed entries before creating either. An incomplete
	// installation may be retried without overwriting an unrelated service.
	var installed serviceConfig
	entries := []struct {
		name, account string
		args          []string
		matches       func(mgr.Config) bool
		handle        *mgr.Service
	}{
		{serviceName, serviceAccount, serviceArgs(cfg), func(info mgr.Config) bool {
			var valid bool
			installed, valid = installedConfig(info, exe)
			return valid && (action != "install" || slices.Equal(serviceArgs(cfg), serviceArgs(installed)))
		}, nil},
		{workerName, workerAccount, []string{"service", "worker"}, func(info mgr.Config) bool { return workerConfigOK(info, exe) }, nil},
	}
	result := 0
	for i := range entries {
		entry := &entries[i]
		h, openErr := m.OpenService(entry.name)
		if errors.Is(openErr, windows.ERROR_SERVICE_DOES_NOT_EXIST) && (action == "install" || action == "stop") {
			continue
		}
		if openErr != nil {
			result = scmFailure
			continue
		}
		defer h.Close()
		info, queryErr := h.Config()
		if queryErr != nil {
			result = scmFailure
			continue
		}
		if !entry.matches(info) {
			result = badConfig
			continue
		}
		entry.handle = h
	}
	if action == "stop" {
		// Always try both valid entries even when one is missing or failed.
		for _, entry := range entries {
			if entry.handle != nil {
				if code := changeService(entry.handle, action, timeout); code != 0 && result == 0 {
					result = code
				}
			}
		}
		if result == 0 && installed.desktopSID != "" {
			return desktopResult(desktop.StopCurrent(context.Background(), installed.desktopSID, installed.desktopCodexExe))
		}
		return result
	}
	if result != 0 {
		return result
	}
	if action == "install" {
		return installServices(cfg, func() int {
			for _, entry := range entries {
				if entry.handle != nil {
					continue
				}
				h, createErr := m.CreateService(entry.name, exe, mgr.Config{SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED, StartType: mgr.StartAutomatic, ServiceStartName: entry.account}, entry.args...)
				if createErr != nil {
					return scmFailure
				}
				defer h.Close()
				info, queryErr := h.Config()
				if queryErr != nil || !entry.matches(info) {
					return scmFailure
				}
			}
			return 0
		}, desktop.Install)
	}
	if action == "start" {
		for _, entry := range entries {
			if code := changeService(entry.handle, action, timeout); code != 0 {
				return code
			}
		}
		if installed.desktopSID != "" {
			return waitService(entries[0].handle, "activate", installed, timeout)
		}
		return 0
	}
	if requireReady {
		action = "ready"
	}
	return waitService(entries[0].handle, action, installed, timeout, entries[1].handle)
}

func changeService(s *mgr.Service, action string, timeout time.Duration) int {
	st, err := s.Query()
	if err != nil {
		return scmFailure
	}
	// An already stopped service needs no new stop. Its old exit code
	// belongs to the previous run, not this idempotent request.
	if action == "stop" && st.State == svc.Stopped {
		return 0
	}
	if action == "start" && st.State == svc.Stopped {
		if err = s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return scmFailure
		}
	}
	return waitService(s, action, serviceConfig{}, timeout)
}

type serviceControl interface {
	Query() (svc.Status, error)
	Control(svc.Cmd) (svc.Status, error)
}

func waitService(s serviceControl, action string, installed serviceConfig, timeout time.Duration, workers ...serviceControl) int {
	deadline := time.Now().Add(timeout)
	sentStop := false
	for {
		st, err := s.Query()
		if err != nil {
			return scmFailure
		}
		if st.State == svc.Stopped {
			if action == "status" || action == "ready" {
				running, _, _ := workerStatus(presence{}, workers)
				printStatus("stopped", presence{}, running, false, false)
			}
			code := int(st.ServiceSpecificExitCode)
			if st.Win32ExitCode == uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR) && code >= badConfig && code <= stopTimeout {
				return code
			}
			if action == "stop" && st.Win32ExitCode == 0 && code == 0 {
				return 0
			}
			return scmFailure
		}
		if action == "stop" {
			if st.State == svc.Running && !sentStop {
				if _, err = s.Control(svc.Stop); err != nil {
					return scmFailure
				}
				sentStop = true
			}
		} else {
			if st.State == svc.Running {
				if action == "start" {
					return 0
				}
				p := readPresence(installed.StatePath, st.ProcessId)
				if action == "activate" {
					if p.DesktopConfigured && (p.DesktopSession != 0 || p.DesktopCode != 0) {
						ctx, cancel := context.WithDeadline(context.Background(), deadline)
						defer cancel()
						return activateDesktop(ctx, installed, p.desktopPresence, desktop.StartCurrent)
					}
					if time.Now().After(deadline) {
						return desktopUnconfirmed
					}
					time.Sleep(200 * time.Millisecond)
					continue
				}
				p.DesktopConfigured = installed.desktopSID != ""
				running, connected, ready := workerStatus(p, workers)
				code := readiness(action, p, ready)
				if code == 0 || (code >= desktopWaiting && code != desktopUnconfirmed) || time.Now().After(deadline) {
					printStatus("running", p, running, connected, ready)
					return code
				}
				time.Sleep(200 * time.Millisecond)
				continue
			}
		}
		if time.Now().After(deadline) {
			if action == "stop" {
				return stopTimeout
			}
			return scmFailure
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A successful SCM start says nothing about the platform connection.
func workerStatus(p presence, workers []serviceControl) (bool, bool, bool) {
	if len(workers) == 0 {
		return false, false, false
	}
	st, err := workers[0].Query()
	if err != nil || st.State != svc.Running {
		return false, false, false
	}
	if !p.WorkerConnected || st.ProcessId == 0 || st.ProcessId != p.WorkerPID {
		return true, false, false
	}
	// A process created after pipe verification cannot own the sampled link,
	// even when Windows has already recycled the PID.
	started, err := processStart(st.ProcessId)
	connected := err == nil && started <= p.WorkerSeen
	return true, connected, connected && p.WorkerReady
}

func readiness(action string, p presence, ready bool) int {
	if !p.Online {
		return offline
	}
	if action == "ready" && !ready {
		return workerUnavailable
	}
	if action == "ready" && p.DesktopConfigured {
		if p.DesktopCode != 0 {
			return p.DesktopCode
		}
		if !p.desktopReady(ready) {
			return desktopUnconfirmed
		}
	}
	return 0
}

func printStatus(state string, p presence, workerRunning, connected, ready bool) {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"scm": state, "runnerId": p.ID, "online": p.Online,
		"workerRunning": workerRunning, "workerConnected": connected,
		"workerReady": ready, "desktopReady": p.desktopReady(ready),
		"codexReady":        p.desktopReady(ready) && p.CodexReady,
		"desktopConfigured": p.DesktopConfigured, "desktopConnected": p.DesktopConnected, "desktopAdapterReady": p.DesktopAdapterReady,
		"desktopSession": p.DesktopSession, "desktopCode": p.DesktopCode,
		"desktopStage": p.DesktopStage, "desktopWin32": p.DesktopWin32,
		"systemOperationsConfigured": p.SystemOperations, "executionEnabled": p.Online && ready,
	})
}

type presence struct {
	desktopPresence
	PID              uint32
	Started          int64
	ID               string
	Online           bool
	At               time.Time
	WorkerConnected  bool
	WorkerPID        uint32
	WorkerSeen       int64
	WorkerReady      bool
	SystemOperations bool
}

func processStart(pid uint32) (int64, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var start, end, kernel, user windows.Filetime
	err = windows.GetProcessTimes(h, &start, &end, &kernel, &user)
	return start.Nanoseconds(), err
}

func readPresence(path string, pid uint32) presence {
	var p presence
	raw, err := os.ReadFile(path + ".presence")
	if err != nil || json.Unmarshal(raw, &p) != nil || p.PID != pid || (p.ID == "" && !p.DesktopConfigured) {
		return presence{}
	}
	started, err := processStart(pid)
	if err != nil || started != p.Started {
		return presence{}
	}
	if age := time.Since(p.At); p.ID == "" || age < 0 || age > 60*time.Second {
		p.Online = false
		p.WorkerConnected, p.WorkerReady = false, false
		if p.ID != "" {
			p.DesktopConnected, p.DesktopAdapterReady = false, false
		}
	}
	return p
}

func serve(ctx context.Context, cfg serviceConfig, events <-chan uint32) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Keep the pipe open for the active attempt's cancellation and final
	// acknowledgement while the daemon stops claiming work.
	pipeCtx, stopPipe := context.WithCancel(context.WithoutCancel(ctx))
	defer stopPipe()
	worker, err := runner.ListenWorker(pipeCtx)
	if err != nil {
		return err
	}
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		return err
	}
	p := presence{PID: pid, Started: started, SystemOperations: cfg.SystemOperations}
	var updates chan desktopPresence
	if cfg.desktopSID != "" {
		host := newDesktopHost(pipeCtx, cfg.desktopSID)
		cfg.DesktopWorker = host
		updates = make(chan desktopPresence)
		done := make(chan struct{})
		go func() { defer close(done); observeDesktop(pipeCtx, host, events, updates) }()
		defer func() { stopPipe(); <-done }()
	}
	return runServiceDaemon(ctx, cfg.Config, p, worker, updates)
}

type serviceWorker interface {
	runner.BackgroundWorker
	workerSnapshot
}

func runServiceDaemon(ctx context.Context, cfg runner.Config, p presence, worker serviceWorker, updates <-chan desktopPresence) error {
	p.DesktopConfigured = cfg.DesktopWorker != nil
	cfg.BackgroundWorker = worker
	changes := make(chan struct{}, 1)
	cfg.ServiceChanges = changes
	return publishPresence(ctx, cfg.StatePath, p, worker, func(ctx context.Context, report func(string, bool) error) error {
		return runner.RunServicePresence(ctx, cfg, report)
	}, presenceSignals{wake: changes, desktop: updates})
}

type workerSnapshot interface {
	Changes() <-chan struct{}
	Snapshot() (uint32, int64, bool)
}

// One writer samples both endpoints. A pending wake covers all changes up
// to the daemon's next snapshot. Pipe changes never renew a heartbeat.
func publishPresence(parent context.Context, path string, p presence, worker workerSnapshot, run func(context.Context, func(string, bool) error) error, sources ...presenceSignals) error {
	var signals presenceSignals
	if len(sources) > 0 {
		signals = sources[0]
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	type beat struct {
		id     string
		online bool
		at     time.Time
	}
	beats := make(chan beat)
	wake := func() {
		select {
		case signals.wake <- struct{}{}:
		default:
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, func(id string, online bool) error {
			select {
			case beats <- beat{id, online, time.Now()}:
				return nil
			case <-ctx.Done():
				// Shutdown discards an undelivered sample. Only the writer
				// below can report a storage failure.
				return nil
			}
		})
	}()
	for {
		select {
		case err := <-done:
			return err
		case b := <-beats:
			p.ID, p.Online, p.At = b.id, b.online, b.at
		case sample := <-signals.desktop:
			p.desktopPresence = sample
			wake()
		case <-worker.Changes():
			wake()
			if p.At.IsZero() {
				continue
			}
		}
		p.WorkerPID, p.WorkerSeen, p.WorkerReady = worker.Snapshot()
		p.WorkerConnected = p.WorkerPID != 0
		raw, err := json.Marshal(p)
		if err == nil {
			err = os.WriteFile(path+".presence", raw, 0600)
		}
		if err != nil {
			cancel()
			<-done
			return runner.ErrServiceStorage
		}
	}
}

type serviceHandler struct {
	cfg    serviceConfig
	worker bool
}

func (h *serviceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	if h.worker {
		return runHandlerWithin(requests, changes, `Global\`+workerName, workerStopBudget, func(ctx context.Context) error { return runner.RunWorkerClient(ctx, runner.RunBackgroundScript) })
	}
	var events chan uint32
	if h.cfg.desktopSID != "" {
		events = make(chan uint32, 1)
	}
	return runHandlerWithin(requests, changes, `Global\`+serviceName, controllerStopBudget, func(ctx context.Context) error { return serve(ctx, h.cfg, events) }, events)
}

// Bound the whole controller drain, including the dispatch fallback (12s),
// completion and fallback report (30s + 10s), sandbox close (30s) and
// disconnect (5s). Only the controller owns these platform operations.
const controllerStopBudget = 90 * time.Second
const workerStopBudget = 10 * time.Second

func runHandler(requests <-chan svc.ChangeRequest, changes chan<- svc.Status, name string, run func(context.Context) error) (bool, uint32) {
	return runHandlerWithin(requests, changes, name, controllerStopBudget, run)
}

func runHandlerWithin(requests <-chan svc.ChangeRequest, changes chan<- svc.Status, name string, budget time.Duration, run func(context.Context) error, sessions ...chan<- uint32) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending, WaitHint: 5000}
	handle, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(name))
	if handle != 0 {
		defer windows.CloseHandle(handle)
	}
	if err != nil {
		return true, scmFailure
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	status := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	var events chan<- uint32
	if len(sessions) > 0 && sessions[0] != nil {
		events = sessions[0]
		status.Accepts |= svc.AcceptSessionChange
	}
	changes <- status
	var timeout <-chan time.Time
	for {
		select {
		case req, open := <-requests:
			if !open {
				requests = nil
				req.Cmd = svc.Stop
			}
			switch req.Cmd {
			case svc.SessionChange:
				if status.State == svc.Running {
					select {
					case events <- req.EventType:
					default:
					}
				}
			case svc.Interrogate:
				changes <- status
			case svc.Stop, svc.Shutdown:
				if status.State != svc.StopPending {
					status = svc.Status{State: svc.StopPending, WaitHint: uint32((budget + 2*time.Second).Milliseconds())}
					changes <- status
					cancel()
					timeout = time.After(budget)
				}
			}
		case <-timeout:
			return true, stopTimeout
		case err := <-done:
			switch {
			case errors.Is(err, runner.ErrServiceUnknown):
				return true, unknownBinding
			case errors.Is(err, runner.ErrServiceBinding):
				return true, needsBinding
			case ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)):
				return false, 0
			default:
				return true, scmFailure
			}
		}
	}
}

func workerConfigOK(c mgr.Config, exe string) bool {
	args, err := windows.DecomposeCommandLine(c.BinaryPathName)
	return err == nil && len(args) == 3 && strings.EqualFold(args[0], exe) && slices.Equal(args[1:], []string{"service", "worker"}) &&
		strings.EqualFold(c.ServiceStartName, workerAccount) && c.SidType == windows.SERVICE_SID_TYPE_UNRESTRICTED && c.StartType == mgr.StartAutomatic && c.ServiceType == windows.SERVICE_WIN32_OWN_PROCESS
}
