package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func syntheticAppServer(results ...string) (*windowsAppServer, *bytes.Buffer) {
	var in, out bytes.Buffer
	for i, result := range results {
		fmt.Fprintf(&out, "{\"id\":%d,\"result\":%s}\n", i+1, result)
	}
	return &windowsAppServer{send: json.NewEncoder(&in), scanner: bufio.NewScanner(&out)}, &in
}

const windowsTestConfig = `{"config":{"cli_auth_credentials_store":"file","model_provider":null,"chatgpt_base_url":"https://chatgpt.com/backend-api/"}}`
const windowsTestProviders = `{"defaultProviderId":"openai","data":[{"id":"openai","baseUrl":null,"settings":{"type":"openai"}}]}`

func TestWindowsCodexEffectiveProvider(t *testing.T) {
	const cfg, providers = windowsTestConfig, windowsTestProviders
	explicit := strings.ReplaceAll(cfg, "null", `"openai"`)
	for _, config := range []string{cfg, explicit} {
		a, sent := syntheticAppServer(config, providers)
		if a.checkProvider() != nil || !strings.Contains(sent.String(), `"method":"modelProvider/list"`) {
			t.Fatal("official provider not verified")
		}
	}
	for name, config := range map[string]string{
		"keyring":          strings.ReplaceAll(cfg, "file", "keyring"),
		"missing":          strings.ReplaceAll(cfg, `"model_provider":null,`, ""),
		"empty":            strings.ReplaceAll(cfg, "null", `""`),
		"external":         strings.ReplaceAll(cfg, "null", `"other"`),
		"external-url":     strings.ReplaceAll(cfg, "chatgpt.com", "example.test"),
		"api-override":     strings.ReplaceAll(cfg, "null", `null,"openai_base_url":"https://example.test"`),
		"openai-override":  strings.ReplaceAll(cfg, "null", `null,"model_providers":{"openai":{}}`),
		"catalog-override": strings.ReplaceAll(cfg, "null", `null,"model_catalog_json":"other"`),
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := syntheticAppServer(config, providers)
			if a.checkProvider() != errWindowsProvider {
				t.Fatal("invalid config accepted")
			}
		})
	}
	for name, list := range map[string]string{
		"missing-default":  strings.ReplaceAll(providers, `"defaultProviderId":"openai",`, ""),
		"policy-reroute":   strings.ReplaceAll(providers, `"defaultProviderId":"openai"`, `"defaultProviderId":"other"`),
		"missing-openai":   strings.ReplaceAll(providers, `"id":"openai"`, `"id":"other"`),
		"missing-settings": strings.ReplaceAll(providers, `"type":"openai"`, ""),
		"gateway":          strings.ReplaceAll(providers, `"type":"openai"`, `"type":"customGateway"`),
		"missing-url":      strings.ReplaceAll(providers, `"baseUrl":null,`, ""),
		"custom-url":       strings.ReplaceAll(providers, "null", `"https://example.test"`),
		"duplicate":        strings.ReplaceAll(providers, "[", `[{"id":"openai","baseUrl":null,"settings":{"type":"openai"}},`),
	} {
		t.Run(name, func(t *testing.T) {
			for _, config := range []string{cfg, explicit} {
				a, _ := syntheticAppServer(config, list)
				if a.checkProvider() != errWindowsProvider {
					t.Fatal("unknown effective provider accepted")
				}
			}
		})
	}
}

func TestWindowsCodexCatalogSession(t *testing.T) {
	const config, providers = windowsTestConfig, windowsTestProviders
	const identity = `{"account":{"type":"chatgpt","email":"hidden@example.test"},"userId":"user-a","requiresOpenaiAuth":true,"workspaceRouting":{"chatgptAccountId":"account-a","backendOrigin":"https://chatgpt.com"}}`
	const page = `{"data":[{"model":"one","displayName":"hidden","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"unknown"}]},{"model":"legacy"},{"model":"internal","hidden":true}],"nextCursor":"seek"}`
	const last = `{"data":[{"model":"two","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]}`
	id := windowsAliases("user-a", "account-a")
	a, requests := syntheticAppServer(config, providers, identity, page, last, identity)
	c, err := a.catalog(id)
	if err != nil || !c.Valid() || len(c.Models) != 2 || c.Models[0].ID != "one" || c.Models[1].ID != "two" || !slices.Equal(*c.Models[0].DiscoveredReasoningEfforts, []string{"high"}) ||
		!strings.Contains(requests.String(), `"cursor":"seek"`) || strings.Count(requests.String(), `"refreshToken":false`) != 2 || strings.Contains(requests.String(), "turn/") {
		t.Fatal("missing live paged account discovery")
	}
	payload, _ := json.Marshal(c)
	for _, private := range []string{"user-a", "account-a", "hidden", "unknown", "legacy", "@", "internal"} {
		if strings.Contains(string(payload), private) {
			t.Fatal("unexpected metadata reached the platform")
		}
	}
	s := domain.WindowsCodexSelection{Identity: c.Identity, CLIVersion: c.Version, Model: "one", Effort: "high"}
	if !c.Matches(s) {
		t.Fatal("valid model rejected")
	}
	s.Effort = "low"
	if c.Matches(s) {
		t.Fatal("undiscovered effort accepted")
	}
	for name, results := range map[string][]string{
		"api-key":         {strings.ReplaceAll(identity, "\"chatgpt\"", "\"apiKey\"")},
		"workspace":       {strings.ReplaceAll(identity, "account-a", "account-b")},
		"missing-account": {`{"account":null}`},
		"switch":          {identity, page, last, strings.ReplaceAll(identity, "user-a", "user-b")},
		"cycle":           {identity, page, page},
		"empty":           {identity, `{"data":[]}`, identity},
		"no-efforts":      {identity, `{"data":[{"model":"one"}]}`, identity},
		"default":         {identity, strings.ReplaceAll(last, "two", "default"), identity},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := syntheticAppServer(append([]string{config, providers}, results...)...)
			if c, err := a.catalog(id); err == nil || c.Valid() {
				t.Fatal("accepted invalid login or catalog")
			}
		})
	}
}

func TestWindowsCodexPrivateFailuresPreserveCatalog(t *testing.T) {
	source, _, _ := managedLoginFixture(t, "codex")
	t.Setenv("CODEX_HOME", filepath.Dir(source.path))
	t.Setenv("OPENAI_API_KEY", "")
	tmp := t.TempDir()
	s := WindowsCodex{home: HostAgentCLIHome(tmp), workspace: filepath.Join(tmp, "missing"),
		selection: domain.WindowsCodexSelection{Identity: windowsAliases("user-a", "account-a")}}
	if err := s.checkIsolation(t.Context(), nil); err == nil || s.RequiresProbe() {
		t.Fatal("temporary probe marker failure revoked the machine")
	}
	if err := s.checkOwner(t.Context()); err != errWindowsPrivateHome || s.RequiresProbe() {
		t.Fatal("missing task directory revoked the machine")
	}
	// Block the private write without touching the synthetic source.
	if err := os.MkdirAll(filepath.Join(tmp, ".codex", "auth.json"), 0700); err != nil {
		t.Fatal(err)
	}
	manager := &runnerLoginManager{stateDir: t.TempDir()}
	if cleanup, err := s.stageLogin(t.Context(), manager); cleanup != nil || err != errWindowsPrivateHome || s.RequiresProbe() {
		t.Fatalf("private write failed with %v, reprobe=%t", err, s.RequiresProbe())
	}
	if err := s.finishLogin(t.Context(), func() error { return os.ErrPermission }); err != errWindowsCleanup || s.RequiresProbe() {
		t.Fatal("private cleanup failure revoked the machine")
	}
	s.selection.Identity = windowsAliases("other-user", "account-a")
	if err := s.finishLogin(t.Context(), func() error { return nil }); err != errWindowsIdentity || !s.RequiresProbe() {
		t.Fatal("owner identity change kept the old catalog")
	}
}

func TestWindowsCodexPrivateLease(t *testing.T) {
	source, original, renewed := managedLoginFixture(t, "codex")
	t.Setenv("CODEX_HOME", filepath.Dir(source.path))
	t.Setenv("OPENAI_API_KEY", "")
	s := WindowsCodex{home: HostAgentCLIHome(t.TempDir()), command: CommandSpec{Provider: "codex"}, selection: domain.WindowsCodexSelection{Identity: windowsAliases("user-a", "account-a")}}
	manager := &runnerLoginManager{stateDir: t.TempDir(), refresh: func(context.Context, string, []byte) ([]byte, error) { return renewed, nil }}
	cleanup, err := s.stageLogin(t.Context(), manager)
	if err != nil {
		t.Fatal(err)
	}
	lease := s.command.runnerLogin
	if lease == nil || lease.closed.Load() {
		t.Fatal("missing active local login lease")
	}
	private := filepath.Join(s.home.Path(), ".codex", "auth.json")
	raw, err := os.ReadFile(private)
	if err != nil || bytes.Equal(raw, original) || bytes.Contains(raw, []byte("host-refresh")) || !bytes.Contains(raw, []byte(lease.id)) ||
		s.command.environment[runnerLoginLeaseEnv] != "" || !strings.HasPrefix(s.command.environment["CODEX_REFRESH_TOKEN_URL_OVERRIDE"], "http://127.0.0.1:") {
		t.Fatal("unexpected credential staging")
	}
	if err := os.WriteFile(private, []byte(`{"OPENAI_API_KEY":"synthetic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if cleanup() != nil || !lease.closed.Load() || s.command.runnerLogin != nil {
		t.Fatal("lease cleanup failed")
	}
	if _, alive := runnerLoginLeases.Load(lease.id); alive {
		t.Fatal("stale renewal endpoint")
	}
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatal("private login not removed")
	}
	if current, err := source.read(); err != nil || !bytes.Equal(current.raw, original) {
		t.Fatal("private change reached host")
	}
	if !WindowsCodexLoginCurrent(s.selection.Identity) {
		t.Fatal("same login no longer recognized")
	}
	if err := os.WriteFile(source.path, bytes.ReplaceAll(original, []byte("account-a"), []byte("account-b")), 0600); err != nil {
		t.Fatal(err)
	}
	if WindowsCodexLoginCurrent(s.selection.Identity) {
		t.Fatal("account switch ignored")
	}
	if cleanup, err := s.stageLogin(t.Context(), manager); err == nil || cleanup != nil {
		t.Fatal("changed account staged")
	}
	for _, broken := range [][]byte{[]byte(`{"OPENAI_API_KEY":"synthetic"}`), bytes.ReplaceAll(original, []byte("chatgpt"), []byte("api_key")), bytes.ReplaceAll(original, []byte("host-refresh-0"), nil)} {
		if err := os.WriteFile(source.path, broken, 0600); err != nil {
			t.Fatal(err)
		}
		if WindowsCodexLoginCurrent(s.selection.Identity) {
			t.Fatal("incomplete, unmanaged or key login accepted")
		}
	}
}

func TestWindowsCodexLoginFileChanges(t *testing.T) {
	for _, scenario := range []string{"logout", "switch", "logout-during-exchange", "switch-during-exchange"} {
		t.Run(scenario, func(t *testing.T) {
			source, original, renewed := managedLoginFixture(t, "codex")
			other, replacement, _ := managedLoginForUser(t, "codex", "user-b")
			detached := filepath.Join(filepath.Dir(source.path), "detached")
			change := func() {
				if err := os.Rename(source.path, detached); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(scenario, "switch") {
					if err := os.Rename(other.path, source.path); err != nil {
						t.Fatal(err)
					}
				}
			}
			during := strings.HasSuffix(scenario, "during-exchange")
			calls := 0
			manager := &runnerLoginManager{stateDir: t.TempDir(), refresh: func(context.Context, string, []byte) ([]byte, error) {
				calls++
				if !during {
					t.Fatal("attempted to refresh a different or deleted login")
				}
				change()
				return renewed, nil
			}}
			stale, err := manager.current(t.Context(), source)
			if err != nil {
				t.Fatal(err)
			}
			if !during {
				change()
			}
			if _, err := manager.renew(t.Context(), source, stale); err == nil || during != (calls == 1) {
				t.Fatal("continued a detached login")
			}
			// Include recovery of a rotation that was in progress.
			restarted := &runnerLoginManager{stateDir: manager.stateDir}
			_, _ = restarted.current(t.Context(), source)
			if raw, err := os.ReadFile(detached); err != nil || !bytes.Equal(raw, original) {
				t.Fatal("detached login overwritten")
			}
			if raw, err := os.ReadFile(source.path); strings.HasPrefix(scenario, "switch") {
				if err != nil || !bytes.Equal(raw, replacement) {
					t.Fatal("replacement login overwritten")
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("deleted login restored")
			}
		})
	}
}
