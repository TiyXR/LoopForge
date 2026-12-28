package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/runtime"
)

func desktopTestCLI(t *testing.T, mode string) *runtime.DesktopCodex {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "desktop-fixture-"+mode)
	home := filepath.Join(profile, "工具 目录")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(key, profile)
	}
	if mode == "default" {
		home = ""
	}
	t.Setenv("CODEX_HOME", home)
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_REFRESH_TOKEN_URL_OVERRIDE", "SYNTHETIC_UNRELATED"} {
		t.Setenv(key, "must-not-inherit")
	}
	cli, err := runtime.NewDesktopCodex(exe)
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

func desktopProbeChild(mode string) {
	if len(os.Args) != 2 {
		os.Exit(30)
	}
	if mode == "timeout" {
		time.Sleep(10 * time.Second)
		os.Exit(31)
	}
	dec := json.NewDecoder(os.Stdin)
	for _, method := range []string{"initialize", "initialized", "account/read", "model/list"} {
		var req struct {
			Method string
			Params struct{ RefreshToken *bool }
		}
		if dec.Decode(&req) != nil || req.Method != method {
			os.Exit(32)
		}
		switch method {
		case "initialize":
			fmt.Println(`{"id":1,"result":{}}`)
		case "account/read":
			if req.Params.RefreshToken == nil || *req.Params.RefreshToken {
				os.Exit(33)
			}
			switch mode {
			case "missing":
				fmt.Println(`{"id":2,"result":{"account":null}}`)
				return
			case "other":
				fmt.Println(`{"id":2,"result":{"account":{"type":"apiKey"}}}`)
				return
			default:
				fmt.Println(`{"id":2,"result":{"account":{"type":"chatgpt"}}}`)
			}
		case "model/list":
			switch mode {
			case "empty":
				fmt.Println(`{"id":3,"result":{"data":[]}}`)
			case "error":
				fmt.Println(`{"id":3,"error":{"message":"synthetic detail"}}`)
			default:
				fmt.Println(`{"id":3,"result":{"data":[{"model":"gpt-6.2-sol","supportedReasoningEfforts":[{"reasoningEffort":"medium"}]}]}}`)
			}
		}
	}
}

func TestDesktopCodexProbe(t *testing.T) {
	for _, tc := range []struct{ mode, stage string }{{"missing", "account"}, {"other", "account"}, {"empty", "empty"}, {"error", "models"}, {"timeout", "超时"}} {
		t.Run(tc.mode, func(t *testing.T) {
			cli := desktopTestCLI(t, tc.mode)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := cli.Probe(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.stage) || strings.Contains(err.Error(), "synthetic detail") || strings.Contains(err.Error(), os.Getenv("USERPROFILE")) {
				t.Fatalf("unexpected diagnosis %v", err)
			}
		})
	}
	cli := desktopTestCLI(t, "invalid")
	if _, err := runtime.NewDesktopCodex("codex.exe"); err == nil {
		t.Fatal("accepted relative executable")
	}
	t.Setenv("CODEX_HOME", "relative")
	if _, err := runtime.NewDesktopCodex(cli.Binary()); err == nil {
		t.Fatal("accepted relative home")
	}
	t.Setenv("CODEX_HOME", "")
	t.Setenv("USERPROFILE", "")
	if _, err := runtime.NewDesktopCodex(cli.Binary()); err == nil {
		t.Fatal("accepted missing profile")
	}
}
