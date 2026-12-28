package runner

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var (
	ErrServiceBinding = errors.New("valid runner binding required")
	ErrServiceUnknown = errors.New("check registration before binding again")
	ErrServiceStorage = errors.New("service state unavailable")
)

// RunServicePresence runs only the machine connection. No runtime discovery,
// claims or control dispatch until the execution identity is wired.
func RunServicePresence(ctx context.Context, cfg Config, report func(string, bool) error) error {
	if cfg.BootstrapToken != "" || cfg.ServerURL == "" || !filepath.IsAbs(cfg.StatePath) {
		return ErrServiceBinding
	}
	cfg.ServerURL = trimTrailingSlash(cfg.ServerURL)
	cfg.DisableAutoUpdate = true
	// Only the native state and HTTP client are needed for presence. New also
	// initializes execution workspaces and the process-wide repository cache.
	d := &Daemon{cfg: cfg, client: NewClient(cfg.ServerURL)}
	d.client.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if err := d.serviceSession(ctx); err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = d.client.Disconnect(closeCtx)
	}()
	for ctx.Err() == nil {
		hb, cancel := context.WithTimeout(ctx, 20*time.Second)
		reply, err := d.client.Heartbeat(hb, HeartbeatRequest{Status: "idle", Version: runnerVersion})
		cancel()
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, ErrUnauthorized) {
			return ErrServiceBinding
		}
		if err == nil {
			d.refreshSessionExpiry(reply.ExpiresAt)
		}
		if report != nil && report(d.state.RunnerID, err == nil) != nil {
			return ErrServiceStorage
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(30 * time.Second):
		}
	}
	return nil
}

func (d *Daemon) serviceSession(ctx context.Context) error {
	dir := filepath.Dir(d.cfg.StatePath)
	once, pending := filepath.Join(dir, "bind.once"), filepath.Join(dir, "bind.pending")
	st, err := d.loadState()
	if err == nil {
		if !st.usable() || st.ServerURL != d.cfg.ServerURL {
			return ErrServiceBinding
		}
		if info, err := os.Lstat(pending); err == nil {
			if !info.Mode().IsRegular() || info.Size() != 0 || os.Remove(pending) != nil {
				return ErrServiceStorage
			}
		} else if !os.IsNotExist(err) {
			return ErrServiceStorage
		}
		d.client.SetSession(st.SessionToken)
		return nil
	}
	if !os.IsNotExist(err) {
		return ErrServiceBinding
	}
	if _, err := os.Lstat(pending); err == nil {
		return ErrServiceUnknown
	} else if !os.IsNotExist(err) {
		return ErrServiceStorage
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	raw, err := os.ReadFile(once)
	if err != nil {
		return ErrServiceBinding
	}
	code := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(code, "bind-") || len(code) <= 5 || strings.ContainsAny(code, " \t\r\n") {
		return ErrServiceBinding
	}
	// Keep an empty marker across lost replies, crashes and persistence failures.
	// Remove the secret before the one and only network attempt.
	f, err := os.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrServiceStorage
	}
	if f.Close() != nil || os.Remove(once) != nil {
		return ErrServiceStorage
	}
	name, _ := os.Hostname()
	reply, err := d.client.Register(ctx, code, RegisterRequest{Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH, Version: runnerVersion, MaxConcurrency: 1})
	if err != nil {
		// The native handler rejects invalid or consumed codes before
		// persisting a runner. Only a fresh code can start a new attempt.
		var response *runnerHTTPError
		if errors.As(err, &response) && response.status == http.StatusUnauthorized {
			if os.Remove(pending) != nil {
				return ErrServiceStorage
			}
			return ErrServiceBinding
		}
		return ErrServiceUnknown
	}
	st = daemonState{RunnerID: reply.RunnerID, ServerURL: d.cfg.ServerURL, SessionToken: reply.SessionToken, ExpiresAt: reply.ExpiresAt}
	if !st.usable() || d.saveState(st) != nil {
		return ErrServiceUnknown
	}
	if os.Remove(pending) != nil {
		return ErrServiceStorage
	}
	d.client.SetSession(st.SessionToken)
	return nil
}
