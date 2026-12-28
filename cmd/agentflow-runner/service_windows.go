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
	"strings"
	"time"

	"agentflow/internal/runner"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName    = "AgentFlowRunner"
	serviceAccount = `NT AUTHORITY\LocalService`
	badConfig      = 2
	scmFailure     = 3
	needsBinding   = 4
	offline        = 5
	unknownBinding = 6
	stopTimeout    = 7
)

func parseService(args []string) (runner.Config, bool) {
	var cfg runner.Config
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.ServerURL, "server", "", "site root")
	fs.StringVar(&cfg.StatePath, "state", "", "machine state.json")
	fs.StringVar(&cfg.DefaultWorkspaceRoot, "workspace", "", "workspace")
	update := fs.Bool("auto-update", false, "unsupported by service")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *update {
		return runner.Config{}, false
	}
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return runner.Config{}, false
	}
	if !filepath.IsAbs(cfg.StatePath) || filepath.Base(cfg.StatePath) != "state.json" || !filepath.IsAbs(cfg.DefaultWorkspaceRoot) {
		return runner.Config{}, false
	}
	cfg.ServerURL = "https://" + u.Host
	cfg.DisableAutoUpdate = true
	return cfg, true
}

func serviceArgs(c runner.Config) []string {
	return []string{"service", "run", "-server", c.ServerURL, "-state", c.StatePath, "-workspace", c.DefaultWorkspaceRoot, "-auto-update=false"}
}

func installedConfig(c mgr.Config, exe string) (runner.Config, bool) {
	args, err := windows.DecomposeCommandLine(c.BinaryPathName)
	if err != nil || len(args) < 3 || !strings.EqualFold(args[0], exe) || !slices.Equal(args[1:3], []string{"service", "run"}) ||
		!strings.EqualFold(c.ServiceStartName, serviceAccount) || c.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED || c.StartType != mgr.StartAutomatic || c.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS {
		return runner.Config{}, false
	}
	return parseService(args[3:])
}

func serviceCLI(args []string) int {
	code := serviceCommand(args)
	if code != 0 {
		fmt.Fprintln(os.Stderr, "service:", map[int]string{badConfig: "invalid configuration or unsupported option", scmFailure: "SCM or service storage failure", needsBinding: "binding required", offline: "heartbeat not confirmed", unknownBinding: "registration uncertain; check platform", stopTimeout: "stop unconfirmed"}[code])
	}
	return code
}

func serviceCommand(args []string) int {
	if len(args) == 0 {
		return badConfig
	}
	action := args[0]
	var cfg runner.Config
	var ok bool
	timeout := 30 * time.Second
	switch action {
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
		fs := flag.NewFlagSet(action, flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.DurationVar(&timeout, "timeout", timeout, "wait for confirmation")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || timeout <= 0 {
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
	s, err := m.OpenService(serviceName)
	if action == "install" && errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		s, err = m.CreateService(serviceName, exe, mgr.Config{SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED, StartType: mgr.StartAutomatic, ServiceStartName: serviceAccount}, serviceArgs(cfg)...)
	}
	if err != nil {
		return scmFailure
	}
	defer s.Close()
	info, err := s.Config()
	if err != nil {
		return scmFailure
	}
	installed, valid := installedConfig(info, exe)
	if !valid {
		return badConfig
	}
	if action == "install" {
		if !slices.Equal(serviceArgs(cfg), serviceArgs(installed)) {
			return badConfig
		}
		return 0
	}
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
	return waitService(s, action, installed, timeout)
}

type serviceControl interface {
	Query() (svc.Status, error)
	Control(svc.Cmd) (svc.Status, error)
}

func waitService(s serviceControl, action string, installed runner.Config, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	sentStop := false
	for {
		st, err := s.Query()
		if err != nil {
			return scmFailure
		}
		if st.State == svc.Stopped {
			if action == "status" {
				printStatus("stopped", presence{})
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
				if p := readPresence(installed.StatePath, st.ProcessId); p.Online {
					printStatus("running", p)
					return 0
				}
			}
		}
		if time.Now().After(deadline) {
			if action == "stop" {
				return stopTimeout
			}
			if action == "status" && st.State == svc.Running {
				p := readPresence(installed.StatePath, st.ProcessId)
				printStatus("running", p)
				if p.Online {
					return 0
				}
				return offline
			}
			return scmFailure
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A successful SCM start says nothing about the platform connection.
func printStatus(state string, p presence) {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"scm": state, "runnerId": p.ID, "online": p.Online, "executionEnabled": false})
}

type presence struct {
	PID     uint32
	Started int64
	ID      string
	Online  bool
	At      time.Time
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
	if err != nil || json.Unmarshal(raw, &p) != nil || p.PID != pid || p.ID == "" {
		return presence{}
	}
	started, err := processStart(pid)
	if err != nil || started != p.Started {
		return presence{}
	}
	if age := time.Since(p.At); age < 0 || age > 60*time.Second {
		p.Online = false
	}
	return p
}

func serve(ctx context.Context, cfg runner.Config) error {
	pid := uint32(os.Getpid())
	started, err := processStart(pid)
	if err != nil {
		return err
	}
	return runner.RunServicePresence(ctx, cfg, func(id string, online bool) error {
		raw, err := json.Marshal(presence{pid, started, id, online, time.Now()})
		if err != nil {
			return err
		}
		return os.WriteFile(cfg.StatePath+".presence", raw, 0600)
	})
}

type serviceHandler struct {
	cfg runner.Config
}

func (h *serviceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	return runHandler(requests, changes, `Global\`+serviceName, func(ctx context.Context) error { return serve(ctx, h.cfg) })
}

func runHandler(requests <-chan svc.ChangeRequest, changes chan<- svc.Status, name string, run func(context.Context) error) (bool, uint32) {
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
			case svc.Interrogate:
				changes <- status
			case svc.Stop, svc.Shutdown:
				if status.State != svc.StopPending {
					status = svc.Status{State: svc.StopPending, WaitHint: 12000}
					changes <- status
					cancel()
					timeout = time.After(10 * time.Second)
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
