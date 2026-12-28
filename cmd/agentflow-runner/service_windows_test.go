package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func TestServiceConfigRoundTrip(t *testing.T) {
	args := []string{"-server", "https://example.invalid/", "-state", `C:\Test 目录\state.json`, "-workspace", `D:\work space\`}
	cfg, ok := parseService(args)
	if !ok || !cfg.DisableAutoUpdate || cfg.BootstrapToken != "" {
		t.Fatal("config")
	}
	exe := `C:\Test Dir\runner.exe`
	c := mgr.Config{SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED, ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic, ServiceStartName: serviceAccount, BinaryPathName: windows.ComposeCommandLine(append([]string{exe}, serviceArgs(cfg)...))}
	got, ok := installedConfig(c, exe)
	if !ok || got.StatePath != cfg.StatePath || got.DefaultWorkspaceRoot != cfg.DefaultWorkspaceRoot {
		t.Fatal("invalid round trip")
	}
	c.ServiceStartName = "LocalSystem"
	if _, ok := installedConfig(c, exe); ok {
		t.Fatal("wrong account")
	}
	for _, extra := range []string{"-auto-update=true", "-token=fixture", "-server=https://user@example.invalid", "-state=state.json", "-direct", "-terminal-only"} {
		if _, ok := parseService(append(args, extra)); ok {
			t.Fatal("unsupported flag accepted")
		}
	}
}

func TestServiceControlAndSingleInstance(t *testing.T) {
	name := fmt.Sprintf(`Local\RunnerTest-%d`, os.Getpid())
	for _, cmd := range []svc.Cmd{svc.Stop, svc.Shutdown} {
		requests := make(chan svc.ChangeRequest, 4)
		states := make(chan svc.Status, 8)
		done := make(chan uint32, 1)
		go func() {
			_, code := runHandler(requests, states, name, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
			done <- code
		}()
		expect := func(want svc.State) {
			t.Helper()
			select {
			case got := <-states:
				if got.State != want {
					t.Fatalf("got %v want %v", got.State, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing status")
			}
		}
		expect(svc.StartPending)
		expect(svc.Running)
		other := make(chan svc.Status, 4)
		if _, code := runHandler(nil, other, name, func(context.Context) error { t.Error("duplicate instance"); return nil }); code != scmFailure {
			t.Fatal("duplicate")
		}
		requests <- svc.ChangeRequest{Cmd: svc.Interrogate}
		expect(svc.Running)
		requests <- svc.ChangeRequest{Cmd: cmd}
		expect(svc.StopPending)
		select {
		case code := <-done:
			if code != 0 {
				t.Fatal(code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("stop timed out")
		}
	}
}

func TestServicePresenceFreshness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	pid := uint32(os.Getpid())
	start, err := processStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range []presence{{pid, start, "fixture", true, time.Now()}, {pid, start + 1, "fixture", true, time.Now()}, {pid, start, "fixture", true, time.Now().Add(-2 * time.Minute)}} {
		raw, _ := json.Marshal(p)
		if err := os.WriteFile(path+".presence", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if readPresence(path, pid).Online != (i == 0) {
			t.Fatal("stale status", i)
		}
	}
}
