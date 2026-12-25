package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
)

var (
	errWindowsLogin    = errors.New("Windows Codex 需要同用户有效的 ChatGPT 文件登录，未采用 API Key 或其他身份")
	errWindowsProvider = errors.New("Windows Codex 只支持官方提供方、文件登录和默认服务地址")
	errWindowsIdentity = errors.New("Windows Codex 账号或工作区发生变化，或无法核验")
	errWindowsModels   = errors.New("Windows Codex 未返回可用的账号模型和推理等级")
)

// The source is local to the current user. Never consult another CLI,
// keyring or key, and never copy a host configuration into a task.
func windowsLoginSource() (runnerLoginSource, error) {
	for _, key := range []string{"CODEX_API_KEY", "OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_REFRESH_TOKEN_URL_OVERRIDE", "CODEX_APP_SERVER_LOGIN_CLIENT_ID", "CODEX_CHATGPT_BASE_URL", "CODEX_AUTH_TOKEN", "CODEX_ACCESS_TOKEN"} {
		if os.Getenv(key) != "" {
			return runnerLoginSource{}, errWindowsProvider
		}
	}
	home := os.Getenv("CODEX_HOME")
	login, _ := runnerLoginSpec("codex")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return runnerLoginSource{}, errWindowsLogin
		}
		home = filepath.Join(user, login.dir)
	}
	if !filepath.IsAbs(home) {
		return runnerLoginSource{}, errWindowsLogin
	}
	return fileRunnerLoginSource(login, home), nil
}

func windowsLoginIdentity(snapshot runnerLoginSnapshot) (domain.WindowsCodexIdentity, error) {
	var doc struct {
		Mode   string `json:"auth_mode"`
		APIKey string `json:"OPENAI_API_KEY"`
		Tokens struct {
			ID         string                   `json:"id_token"`
			Account    string                   `json:"account_id"`
			Provenance *struct{ Issuer string } `json:"oauth_provenance"`
		}
	}
	if snapshot.identity == "" || !snapshot.expiry.After(time.Now()) || json.Unmarshal(snapshot.raw, &doc) != nil ||
		doc.Mode != "chatgpt" || doc.APIKey != "" || doc.Tokens.Account == "" ||
		doc.Tokens.Provenance != nil && strings.TrimRight(doc.Tokens.Provenance.Issuer, "/") != "https://auth.openai.com" {
		return domain.WindowsCodexIdentity{}, errWindowsLogin
	}
	claims := jwtRunnerClaims(doc.Tokens.ID).Auth
	user := claims.User
	if user == "" {
		user = claims.UserID
	}
	if user == "" || claims.Account != "" && claims.Account != doc.Tokens.Account {
		return domain.WindowsCodexIdentity{}, errWindowsIdentity
	}
	active := jwtRunnerClaims(snapshot.access).Auth
	if active.User != "" && active.User != user || active.UserID != "" && active.User == "" && active.UserID != user || active.Account != "" && active.Account != doc.Tokens.Account {
		return domain.WindowsCodexIdentity{}, errWindowsIdentity
	}
	return windowsAliases(user, doc.Tokens.Account), nil
}

// A PATH rescan must drop stale identities without contacting a model
// service or proactively renewing a host credential.
func WindowsCodexLoginCurrent(expected domain.WindowsCodexIdentity) bool {
	source, err := windowsLoginSource()
	if err != nil {
		return false
	}
	current, err := source.read()
	if err != nil {
		return false
	}
	id, err := windowsLoginIdentity(current)
	return err == nil && id == expected
}

func windowsAliases(user, workspace string) domain.WindowsCodexIdentity {
	return domain.WindowsCodexIdentity{
		AccountAlias:   loginDigest([]byte("codex/user/" + user))[:24],
		WorkspaceAlias: loginDigest([]byte("codex/workspace/" + workspace))[:24],
	}
}

// A short-lived stdio session only. Callers keep responses local, including
// server errors and config sources, and return fixed public diagnostics.
type windowsAppServer struct {
	send    *json.Encoder
	scanner *bufio.Scanner
	id      int
}

func (a *windowsAppServer) call(method string, params, result any) bool {
	a.id++
	return a.send.Encode(map[string]any{"id": a.id, "method": method, "params": params}) == nil &&
		json.Unmarshal(codexLoginResult(a.scanner, a.id), result) == nil
}

func withWindowsAppServer(cmd *exec.Cmd, read func(*windowsAppServer) error) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return errWindowsLogin
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return errWindowsLogin
	}
	defer out.Close()
	prepareCommandProcess(cmd)
	cmd.WaitDelay = processWaitDelay
	cleanup, err := startCommandProcess(cmd)
	if err != nil {
		return errWindowsLogin
	}
	defer func() { _ = in.Close(); _ = cmd.Cancel(); _ = cmd.Wait(); cleanup() }()
	a := &windowsAppServer{send: json.NewEncoder(in), scanner: bufio.NewScanner(io.LimitReader(out, 4<<20))}
	a.scanner.Buffer(nil, 1<<20)
	if !a.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "loopforge", "version": "1.0.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, &struct{}{}) || a.send.Encode(map[string]string{"method": "initialized"}) != nil {
		return errWindowsLogin
	}
	return read(a)
}

func (a *windowsAppServer) checkProvider() error {
	var reply struct {
		Config *struct {
			Store     string                     `json:"cli_auth_credentials_store"`
			Provider  json.RawMessage            `json:"model_provider"`
			Base      string                     `json:"chatgpt_base_url"`
			APIBase   *string                    `json:"openai_base_url"`
			Catalog   string                     `json:"model_catalog_json"`
			Providers map[string]json.RawMessage `json:"model_providers"`
		}
	}
	if !a.call("config/read", map[string]bool{"includeLayers": false}, &reply) || reply.Config == nil {
		return errWindowsProvider
	}
	cfg := reply.Config
	// Codex 0.179.0 reports a required nullable model_provider. Only
	// JSON null means "use the default", not a missing field or "".
	switch string(cfg.Provider) {
	case "null", `"openai"`:
	default:
		return errWindowsProvider
	}
	if cfg.Store != "file" || cfg.APIBase != nil ||
		cfg.Catalog != "" || cfg.Providers["openai"] != nil || strings.TrimRight(cfg.Base, "/") != "https://chatgpt.com/backend-api" {
		return errWindowsProvider
	}
	// Managed requirements may select a different effective default.
	var providers struct {
		DefaultProviderID string
		Data              []struct {
			ID       string
			BaseURL  json.RawMessage
			Settings struct{ Type string }
		}
	}
	if !a.call("modelProvider/list", struct{}{}, &providers) || providers.DefaultProviderID != "openai" {
		return errWindowsProvider
	}
	found := false
	for _, p := range providers.Data {
		if p.ID == "openai" {
			if found || string(p.BaseURL) != "null" || p.Settings.Type != "openai" {
				return errWindowsProvider
			}
			found = true
		}
	}
	if !found {
		return errWindowsProvider
	}
	return nil
}

func (a *windowsAppServer) checkAccount(expected domain.WindowsCodexIdentity) error {
	var r struct {
		Account            *struct{ Type string }
		UserID             string
		RequiresOpenAIAuth bool
		WorkspaceRouting   *struct{ ChatGPTAccountID, BackendOrigin string }
	}
	if !a.call("account/read", map[string]bool{"refreshToken": false}, &r) || r.Account == nil || r.Account.Type != "chatgpt" || !r.RequiresOpenAIAuth {
		return errWindowsLogin
	}
	routing := r.WorkspaceRouting
	if r.UserID == "" || routing == nil || routing.ChatGPTAccountID == "" || strings.TrimRight(routing.BackendOrigin, "/") != "https://chatgpt.com" ||
		windowsAliases(r.UserID, routing.ChatGPTAccountID) != expected {
		return errWindowsIdentity
	}
	return nil
}

func (a *windowsAppServer) catalog(id domain.WindowsCodexIdentity) (domain.WindowsCodexCatalog, error) {
	var c domain.WindowsCodexCatalog
	if err := a.checkProvider(); err != nil {
		return c, err
	}
	if err := a.checkAccount(id); err != nil {
		return c, err
	}
	models := readCodexLoginModels(func(params, result any) bool { return a.call("model/list", params, result) })
	if models == nil {
		return c, errWindowsModels
	}
	if err := a.checkAccount(id); err != nil {
		return c, err
	}
	c.Identity, c.Version = id, windowsCodexVersion
	for _, model := range models {
		if model.DiscoveredReasoningEfforts == nil {
			continue
		}
		var levels []string
		for _, level := range *model.DiscoveredReasoningEfforts {
			if slices.Contains(domain.ExecutorEffortLevels["codex"], level) && !slices.Contains(levels, level) {
				levels = append(levels, level)
			}
		}
		if len(levels) > 0 {
			c.Models = append(c.Models, domain.CLIModel{ID: model.ID, DiscoveredReasoningEfforts: &levels})
		}
	}
	if !c.Valid() {
		return domain.WindowsCodexCatalog{}, errWindowsModels
	}
	return c, nil
}

// Check the effective host environment and CLI in a fresh working directory.
// Do not open a refresh lease, start a thread, or request a token refresh.
func windowsOwnerCatalog(ctx context.Context, binary, dir string) (domain.WindowsCodexCatalog, error) {
	var empty domain.WindowsCodexCatalog
	source, err := windowsLoginSource()
	if err != nil {
		return empty, err
	}
	before, err := source.read()
	if err != nil {
		return empty, errWindowsLogin
	}
	id, err := windowsLoginIdentity(before)
	if err != nil {
		return empty, err
	}
	status := exec.CommandContext(ctx, binary, "login", "status")
	status.Dir = dir
	text, err := runCommand(status, nil)
	if err != nil || !slices.Contains(strings.Split(strings.TrimSpace(text), "\n"), "Logged in using ChatGPT") {
		return empty, errWindowsLogin
	}
	server := exec.CommandContext(ctx, binary, "app-server", "--listen", "stdio://")
	server.Dir = dir
	var catalog domain.WindowsCodexCatalog
	err = withWindowsAppServer(server, func(a *windowsAppServer) error {
		var e error
		catalog, e = a.catalog(id)
		return e
	})
	if err != nil {
		return empty, err
	}
	after, err := source.read()
	if err != nil || after.identity != before.identity {
		return empty, errWindowsIdentity
	}
	if current, err := windowsLoginIdentity(after); err != nil || current != id {
		return empty, errWindowsIdentity
	}
	return catalog, nil
}

func DiscoverWindowsCodex(ctx context.Context, binary string) (result domain.WindowsCodexCatalog, err error) {
	if goruntime.GOOS != "windows" || goruntime.GOARCH != "amd64" || !filepath.IsAbs(binary) || !strings.EqualFold(filepath.Base(binary), "codex.exe") {
		return result, errors.ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("", "loopforge-codex-check-")
	if err != nil {
		return result, errors.New("Windows Codex 无法创建探测目录")
	}
	defer func() {
		if RemoveWorkspaceTree(root) != nil {
			result, err = domain.WindowsCodexCatalog{}, errors.New("Windows Codex 探测目录清理失败")
		}
	}()
	work := AgentCLIHome{Base: root, Rel: "workspace"}
	s := &WindowsCodex{binary: binary, workspace: work.Path()}
	if s.open(work) != nil {
		return result, errors.New("Windows Codex 探测目录不可用")
	}
	version, err := runCommand(s.cli(ctx, "--version"), nil)
	if err != nil || strings.TrimSpace(version) != "codex-cli "+windowsCodexVersion {
		return result, errors.New("Windows Codex CLI 版本检查失败")
	}
	if s.checkIsolation(ctx, nil) != nil {
		return result, errors.New("Windows Codex 官方只读沙箱探测失败")
	}
	return windowsOwnerCatalog(ctx, binary, s.workspace)
}
