package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"agentflow/internal/desktop"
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
	desktop        bool
	mu             sync.Mutex
	idle           *localConn
	peerPID        uint32
	seen           int64
	changes        chan struct{}
	consoleFailure *desktop.Failure
}

func (e *LocalEndpoint) ConsoleFailure() *desktop.Failure {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.consoleFailure
}

type localConn struct {
	net.Conn
	codex   bool // guarded by LocalEndpoint.mu, meaningful only while idle
	replies chan localReply
	done    chan struct{}
}
type localReply struct {
	CodexReady    *bool `json:",omitempty"`
	PrepareInputs bool  `json:",omitempty"`
	Event         *domain.RunnerTaskEvent
	Complete      *CompleteRequest
}

type localCommand struct {
	domain.RunnerTask
	InputError *string `json:",omitempty"`
}

func (e *LocalEndpoint) CodexReady() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.desktop && e.idle != nil && e.idle.codex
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
	return e.peerPID != 0
}

// Changes coalesces transitions. Read the latest instance and readiness together.
func (e *LocalEndpoint) Changes() <-chan struct{} { return e.changes }

func (e *LocalEndpoint) Snapshot() (pid uint32, seen int64, ready bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.peerPID, e.seen, e.idle != nil
}

func (e *LocalEndpoint) changedLocked() {
	select {
	case e.changes <- struct{}{}:
	default:
	}
}

func (e *LocalEndpoint) accept(ctx context.Context, c net.Conn, pid uint32, seen int64) {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	dec := json.NewDecoder(c)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var ready bool
	if dec.Decode(&ready) != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	link := &localConn{Conn: c, replies: make(chan localReply), done: make(chan struct{})}
	e.mu.Lock()
	e.consoleFailure = nil
	e.peerPID, e.seen = pid, seen
	if ready {
		e.idle = link
	}
	e.changedLocked()
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.peerPID, e.seen, e.idle = 0, 0, nil
		e.changedLocked()
		e.mu.Unlock()
		close(link.replies)
	}()
	if !ready {
		// No adapter is wired. Keep the verified peer idle, never claim work.
		var unused bool
		_ = dec.Decode(&unused)
		return
	}
	for {
		var reply localReply
		if dec.Decode(&reply) != nil {
			return
		}
		if v := reply.CodexReady; v != nil {
			if !e.desktop || reply.PrepareInputs || reply.Event != nil || reply.Complete != nil {
				return
			}
			e.mu.Lock()
			// A change may cross an outgoing task. Never restore a busy link.
			if e.idle == link && link.codex != *v {
				link.codex = *v
				e.changedLocked()
			}
			e.mu.Unlock()
			continue
		}
		e.mu.Lock()
		unsolicited := e.idle == link
		e.mu.Unlock()
		if unsolicited || (reply.PrepareInputs && (reply.Event != nil || reply.Complete != nil)) ||
			(!reply.PrepareInputs && (reply.Event == nil) == (reply.Complete == nil)) {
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
	if !desktop {
		projected, err := ProjectBackgroundTask(t)
		if err != nil {
			return domain.RunnerTask{}, ErrLocalTask
		}
		return projected, nil
	}
	projected, err := ProjectDesktopTask(t)
	if err != nil {
		return domain.RunnerTask{}, ErrLocalTask
	}
	return projected, nil
}

func projectLocalTask(t domain.RunnerTask, desktop, codex bool) (domain.RunnerTask, error) {
	if t.Provider != "codex" {
		return localTask(t, desktop)
	}
	if desktop && codex {
		if projected, err := ProjectDesktopCodexTask(t); err == nil {
			return projected, nil
		}
	}
	return domain.RunnerTask{}, ErrLocalTask
}

func (e *LocalEndpoint) Execute(ctx context.Context, task domain.RunnerTask, emit func(domain.RunnerTaskEvent) error) (CompleteRequest, error) {
	var empty CompleteRequest
	input, err := projectLocalTask(task, e.desktop, task.Provider == "codex" && e.CodexReady())
	if err != nil {
		return empty, err
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	e.mu.Lock()
	link := e.idle
	if task.Provider == "codex" && (link == nil || !link.codex) {
		e.mu.Unlock()
		return empty, ErrLocalUnavailable
	}
	e.idle = nil
	if link != nil {
		e.changedLocked()
	}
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
	var prepared <-chan error
	var inputFailure error
	requested, inputsReady := false, false
	prepCtx, stopPreparation := context.WithCancel(ctx)
	defer stopPreparation()
	// Allow only one outstanding callback. Never run it on the goroutine
	// responsible for sending cancellation and enforcing its deadline.
	replies := link.replies
	var emitted <-chan error
	var next *domain.RunnerTaskEvent
	startEmit := func(ev domain.RunnerTaskEvent) {
		finished := make(chan error, 1)
		replies, emitted = nil, finished
		go func() { finished <- emit(ev) }()
	}
	for {
		select {
		case <-cancel:
			cancel = nil
			timeout = time.After(10 * time.Second)
			// A cancellation confirmation can arrive before the last
			// output sink returns. Read ahead by at most one message.
			replies = link.replies
			link.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if enc.Encode(domain.RunnerTask{ID: input.ID, RunID: input.RunID, NodeID: input.NodeID, Attempt: input.Attempt, DesiredState: domain.RunnerTaskDesiredCancel}) != nil {
				return empty, ErrLocalUnknown
			}
		case <-timeout:
			return empty, ErrLocalUnknown
		case err := <-prepared:
			prepared = nil
			inputFailure = err
			if ctx.Err() != nil {
				continue
			}
			message := ""
			if err != nil {
				message = "could not prepare task inputs"
			}
			link.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if enc.Encode(localCommand{InputError: &message}) != nil {
				return empty, ErrLocalUnknown
			}
			inputsReady = err == nil
		case err := <-emitted:
			if err != nil {
				return empty, ErrLocalUnknown
			}
			replies, emitted = link.replies, nil
			if next != nil {
				startEmit(*next)
				next = nil
			}
		case reply, ok := <-replies:
			if !ok {
				return empty, ErrLocalUnknown
			}
			if reply.PrepareInputs {
				prepare, _ := ctx.Value(desktopInputPreparationKey{}).(prepareDesktopInputs)
				if requested || input.Provider != "codex" || !hasDesktopInputs(input.Invocation) || prepare == nil {
					return empty, ErrLocalUnknown
				}
				requested = true
				finished := make(chan error, 1)
				prepared = finished
				go func() { finished <- prepare(prepCtx) }()
				continue
			}
			if r := reply.Complete; r != nil {
				if input.Provider == "codex" && hasDesktopInputs(input.Invocation) && r.Status == domain.RunnerTaskSuccess && !inputsReady {
					return empty, ErrLocalUnknown
				}
				if prepared != nil {
					// A Desktop can report cancellation while the Controller
					// still holds an input request. Do not report confirmed
					// completion until that request has stopped too.
					stopPreparation()
					select {
					case <-prepared:
					case <-time.After(5 * time.Second):
						return empty, ErrLocalUnknown
					}
				}
				if input.Provider == "codex" && !validDesktopCodexResult(input.Invocation, *r) {
					return empty, ErrLocalUnknown
				}
				switch r.Status {
				case domain.RunnerTaskSuccess, domain.RunnerTaskFailed, domain.RunnerTaskCanceled:
					if r.Status == domain.RunnerTaskFailed && inputFailure != nil {
						r.Error = "prepare workspace: " + inputFailure.Error()
					}
					return *r, nil
				default:
					return empty, ErrLocalUnknown
				}
			}
			if emitted != nil {
				next, replies = reply.Event, nil
			} else if emit != nil {
				startEmit(*reply.Event)
			}
		}
	}
}

type codexSource struct {
	ready   func() bool
	changes <-chan struct{}
}

// Keep the original boolean handshake. Only an opted-in desktop sends
// capability changes, and only until it receives its single request.
func (s codexSource) receive(enc *json.Encoder, dec *json.Decoder) (domain.RunnerTask, bool) {
	var raw domain.RunnerTask
	if s.ready == nil {
		err := dec.Decode(&raw)
		return raw, err == nil
	}
	read := make(chan error, 1)
	go func() { read <- dec.Decode(&raw) }()
	advertised := false
	for {
		if ready := s.ready(); ready != advertised {
			if enc.Encode(localReply{CodexReady: &ready}) != nil {
				return domain.RunnerTask{}, false
			}
			advertised = ready
		}
		select {
		case err := <-read:
			return raw, err == nil && (raw.Provider != "codex" || (advertised && s.ready()))
		case _, ok := <-s.changes:
			if !ok {
				return domain.RunnerTask{}, false
			}
		}
	}
}

func serveLocal(parent context.Context, c net.Conn, desktop bool, execute LocalExecute, source codexSource) {
	stop := context.AfterFunc(parent, func() { c.Close() })
	defer stop()
	enc, dec := json.NewEncoder(c), json.NewDecoder(c)
	if enc.Encode(execute != nil) != nil {
		return
	}
	if !desktop || execute == nil {
		source = codexSource{}
	}
	raw, ok := source.receive(enc, dec)
	if !ok || execute == nil {
		return
	}
	task, err := projectLocalTask(raw, desktop, source.ready != nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var writes sync.Mutex
	var inputResult chan string
	if task.Provider == "codex" && hasDesktopInputs(task.Invocation) {
		inputResult = make(chan string, 1)
		ctx = context.WithValue(ctx, desktopInputPreparationKey{}, prepareDesktopInputs(func(ctx context.Context) error {
			writes.Lock()
			err := enc.Encode(localReply{PrepareInputs: true})
			writes.Unlock()
			if err != nil {
				return err
			}
			select {
			case message := <-inputResult:
				if message != "" {
					return errors.New(message)
				}
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}))
	}
	go func() {
		defer cancel()
		acknowledged := false
		for {
			var req localCommand
			if dec.Decode(&req) != nil {
				c.Close()
				return
			}
			if req.InputError != nil && inputResult != nil && !acknowledged && req.ID == "" && req.DesiredState == "" {
				acknowledged = true
				inputResult <- *req.InputError
				continue
			}
			if req.InputError != nil || req.DesiredState != domain.RunnerTaskDesiredCancel || req.ID != task.ID || req.RunID != task.RunID || req.NodeID != task.NodeID || req.Attempt != task.Attempt {
				c.Close()
			}
			return
		}
	}()
	result, err := execute(ctx, task, func(ev domain.RunnerTaskEvent) error {
		writes.Lock()
		defer writes.Unlock()
		return enc.Encode(localReply{Event: &ev})
	})
	if err == nil && parent.Err() == nil && (raw.Provider != "codex" || validDesktopCodexResult(raw.Invocation, result)) {
		_ = enc.Encode(localReply{Complete: &result})
	}
}
