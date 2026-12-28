package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"time"

	"agentflow/internal/domain"
)

// LocalExecute returns a completion only after the task and its children have
// exited. Process errors are known completions; transport loss is not.
type LocalExecute func(context.Context, domain.RunnerTask, func(domain.RunnerTaskEvent) error) (CompleteRequest, error)

var (
	ErrLocalUnavailable = errors.New("local executor unavailable")
	ErrLocalUnknown     = errors.New("local execution unconfirmed; reconcile before retry")
	ErrLocalTask        = errors.New("unsupported local task")
)

// Each connection carries at most one attempt. Never requeue a sent task on
// a replacement connection. The daemon retains ownership of leases and results.
type LocalEndpoint struct {
	desktop   bool
	mu        sync.Mutex
	idle      *localConn
	connected bool
}

type localConn struct {
	net.Conn
	replies chan localReply
	done    chan struct{}
}
type localReply struct {
	Event    *domain.RunnerTaskEvent
	Complete *CompleteRequest
}

func (e *LocalEndpoint) Ready() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.idle != nil
}

// Connected includes a verified client with no execution adapter.
func (e *LocalEndpoint) Connected() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.connected
}

func (e *LocalEndpoint) accept(ctx context.Context, c net.Conn) {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	dec := json.NewDecoder(c)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var ready bool
	if dec.Decode(&ready) != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	e.mu.Lock()
	e.connected = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.connected = false
		e.mu.Unlock()
	}()
	if !ready {
		// No adapter is wired. Keep the verified peer idle, never claim work.
		var unused bool
		_ = dec.Decode(&unused)
		return
	}
	link := &localConn{c, make(chan localReply), make(chan struct{})}
	e.mu.Lock()
	e.idle = link
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		if e.idle == link {
			e.idle = nil
		}
		e.mu.Unlock()
		close(link.replies)
	}()
	for {
		var reply localReply
		if dec.Decode(&reply) != nil {
			return
		}
		e.mu.Lock()
		unsolicited := e.idle == link
		e.mu.Unlock()
		if unsolicited || (reply.Event == nil) == (reply.Complete == nil) {
			return
		}
		select {
		case link.replies <- reply:
		case <-link.done:
			return
		case <-ctx.Done():
			return
		}
		if reply.Complete != nil {
			return
		}
	}
}

// Only forward individual execution inputs. Never marshal a claimed task
// wholesale: it may carry platform, project or login material.
func localTask(t domain.RunnerTask, desktop bool) (domain.RunnerTask, error) {
	if t.ID == "" || t.RunID == "" || t.NodeID == "" || t.Attempt <= 0 || t.Action != "" || t.DesiredState != "" || !filepath.IsAbs(t.Workspace) {
		return domain.RunnerTask{}, ErrLocalTask
	}
	out := domain.RunnerTask{ID: t.ID, RunID: t.RunID, NodeID: t.NodeID, Attempt: t.Attempt, Provider: t.Provider, Workspace: t.Workspace, Args: t.Args}
	if desktop {
		if t.Command != "" || t.Provider == terminalProviderKind || t.Provider == "" {
			return domain.RunnerTask{}, ErrLocalTask
		}
		out.Prompt = t.Prompt
	} else {
		if t.Provider != terminalProviderKind || t.Command == "" || t.Prompt != "" {
			return domain.RunnerTask{}, ErrLocalTask
		}
		out.Command = t.Command
		out.RunnerID = t.RunnerID
	}
	// The independent transport cannot interpret a frozen isolation profile.
	// Reject it until the direct-mode validator is integrated.
	if t.Sandbox != nil {
		return domain.RunnerTask{}, ErrLocalTask
	}
	return out, nil
}

func (e *LocalEndpoint) Execute(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	var empty CompleteRequest
	input, err := localTask(task, e.desktop)
	if err != nil {
		return empty, err
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	e.mu.Lock()
	link := e.idle
	e.idle = nil
	e.mu.Unlock()
	if link == nil {
		return empty, ErrLocalUnavailable
	}
	defer link.Close()
	defer close(link.done)
	enc := json.NewEncoder(link)
	link.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if enc.Encode(input) != nil {
		return empty, ErrLocalUnknown
	}
	cancel := ctx.Done()
	var timeout <-chan time.Time
	for {
		select {
		case <-cancel:
			cancel = nil
			link.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if enc.Encode(domain.RunnerTask{ID: input.ID, RunID: input.RunID, NodeID: input.NodeID, Attempt: input.Attempt, DesiredState: domain.RunnerTaskDesiredCancel}) != nil {
				return empty, ErrLocalUnknown
			}
			timeout = time.After(10 * time.Second)
		case <-timeout:
			return empty, ErrLocalUnknown
		case reply, ok := <-link.replies:
			if !ok {
				return empty, ErrLocalUnknown
			}
			if r := reply.Complete; r != nil {
				switch r.Status {
				case domain.RunnerTaskSuccess, domain.RunnerTaskFailed, domain.RunnerTaskCanceled:
					return *r, nil
				default:
					return empty, ErrLocalUnknown
				}
			}
			if emit != nil && emit(*reply.Event) != nil {
				return empty, ErrLocalUnknown
			}
		}
	}
}

func serveLocal(parent context.Context, c net.Conn, desktop bool, execute LocalExecute) {
	stop := context.AfterFunc(parent, func() { c.Close() })
	defer stop()
	enc, dec := json.NewEncoder(c), json.NewDecoder(c)
	if enc.Encode(execute != nil) != nil {
		return
	}
	var raw domain.RunnerTask
	if dec.Decode(&raw) != nil || execute == nil {
		return
	}
	task, err := localTask(raw, desktop)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		var req domain.RunnerTask
		if dec.Decode(&req) != nil || req.DesiredState != domain.RunnerTaskDesiredCancel || req.ID != task.ID || req.RunID != task.RunID || req.NodeID != task.NodeID || req.Attempt != task.Attempt {
			c.Close()
		}
		cancel()
	}()
	var writes sync.Mutex
	result, err := execute(ctx, task, func(ev domain.RunnerTaskEvent) error {
		writes.Lock()
		defer writes.Unlock()
		return enc.Encode(localReply{Event: &ev})
	})
	if err == nil && parent.Err() == nil {
		_ = enc.Encode(localReply{Complete: &result})
	}
}
