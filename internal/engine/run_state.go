package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

func (e *Engine) updateRun(id string, mutate func(*domain.Run)) {
	_ = e.updateRunAt(id, false, mutate)
}

// updateRunErr is updateRun for callers that must react to a failed write,
// such as a LOOP node whose artifact handoff did not reach the store.
func (e *Engine) updateRunErr(id string, mutate func(*domain.Run)) error {
	_, err := e.updateRunAtErr(id, false, mutate)
	return err
}

func (e *Engine) updateRunSettling(id string, mutate func(*domain.Run)) bool {
	// Recompute the settlement if a control request or decision changes the run.
	for range 3 {
		updated, err := e.updateRunAtErr(id, true, mutate)
		if !errors.Is(err, repo.ErrRunDecisionStale) {
			return updated
		}
	}
	return false
}

func (e *Engine) updateRunAt(id string, settling bool, mutate func(*domain.Run)) bool {
	updated, _ := e.updateRunAtErr(id, settling, mutate)
	return updated
}

// updateRunAtErr reports whether the run was stored and, when the store
// rejected the write, that error. A skipped update (missing run or a lease
// held elsewhere) is not an error.
func (e *Engine) updateRunAtErr(id string, settling bool, mutate func(*domain.Run)) (bool, error) {
	return e.updateRunAfterCheck(id, settling, nil, mutate)
}

// updateRunAfterCheck also allows a caller to handle a snapshot with a
// guarded header update before taking observations or writing the full run.
func (e *Engine) updateRunAfterCheck(id string, settling bool, check func(domain.Run) (handled, updated bool, err error), mutate func(*domain.Run)) (bool, error) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunProgress(id)
	if !ok {
		_ = e.takePendingObservations(id)
		return false, nil
	}
	if isLiveStatus(r.Status) && r.OwnerInstanceID != "" && !e.ownsRun(r) && !settling {
		_ = e.takePendingObservations(id)
		return false, nil
	}
	if check != nil {
		if handled, updated, err := check(r); handled {
			if updated {
				e.publish(id)
				if r.Status == "running" {
					e.PromoteQueuedRunsAsync()
				}
			}
			return updated, err
		}
	}
	pending := e.takePendingObservations(id)
	if mutate == nil && len(pending) == 0 {
		return true, nil
	}
	for _, item := range pending {
		e.applyObservation(&r, item.nodeID, item.event)
	}
	wasRunning := r.Status == "running"
	if mutate != nil {
		mutate(&r)
	}
	var err error
	if settling {
		err = e.repo.PutRunSettlement(r)
	} else {
		err = e.repo.PutRun(r)
	}
	if err != nil {
		stale := errors.Is(err, repo.ErrRunDecisionStale)
		code := runWriteLockErrorCode(err)
		if len(pending) > 0 && (stale || code == mysqlLockWaitTimeout || code == mysqlDeadlock) {
			// Restore the rolled-back observations ahead of newer observations.
			e.obsMu.Lock()
			e.obsPending = append(pending, e.obsPending...)
			e.obsMu.Unlock()
		}
		if !stale {
			log.Printf("put run %s: %v", id, err)
		}
		return false, err
	}
	if current, ok := e.repo.RunStreamView(id); ok {
		e.publishRun(current)
	}
	// An independently resumed child can be the last worker in a paused
	// tree. Wake on its settlement too. The database decides what fits.
	if wasRunning && r.Status != "running" && !r.IsWorkspace() {
		e.PromoteQueuedRunsAsync()
	}
	return true, nil
}

// watchRun only registers for this engine's coalesced notifications. An
// internal observer can share them without starting a poller per subscription.
func (e *Engine) watchRun(runID string) (chan domain.Run, func()) {
	ch := make(chan domain.Run, 1)
	e.subMu.Lock()
	if e.subs[runID] == nil {
		e.subs[runID] = map[chan domain.Run]struct{}{}
	}
	e.subs[runID][ch] = struct{}{}
	e.subMu.Unlock()
	return ch, sync.OnceFunc(func() {
		e.subMu.Lock()
		delete(e.subs[runID], ch)
		close(ch)
		if len(e.subs[runID]) == 0 {
			delete(e.subs, runID)
		}
		e.subMu.Unlock()
	})
}

// Subscribe provides provider-neutral live run snapshots. Slow clients receive
// the newest state rather than blocking execution workers.
func (e *Engine) Subscribe(runID string) (<-chan domain.Run, func(), error) {
	ch, unwatch := e.watchRun(runID)
	stop := make(chan struct{})
	cancel := sync.OnceFunc(func() { close(stop); unwatch() })
	// A worker can publish during the read. Register first and coalesce
	// under the same lock as all other sends, without locking over DB I/O.
	current, ok := e.repo.RunStreamView(runID)
	if !ok {
		cancel()
		return nil, nil, fmt.Errorf("run not found")
	}
	if finishingWindowsRun(current) {
		// A different worker may release the run lease without changing the
		// revision. Keep this terminal snapshot pending on the existing feed.
		current.Revision = -1
	} else {
		e.subMu.Lock()
		offerRunSnapshot(ch, current)
		e.subMu.Unlock()
	}
	go e.pollRun(runID, stop, current.Revision)
	return ch, cancel, nil
}

func (e *Engine) pollRun(runID string, stop <-chan struct{}, revision int) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			latestRevision, ok := e.repo.RunRevision(runID)
			if !ok {
				return
			}
			if latestRevision == revision {
				continue
			}
			current, ok := e.repo.RunStreamView(runID)
			if !ok {
				return
			}
			if current.Revision == revision || finishingWindowsRun(current) {
				continue
			}
			revision = current.Revision
			e.publishRun(current)
		}
	}
}

func (e *Engine) StartClaimLoop(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		e.ResumeInterruptedRuns()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-e.claimKick:
			}
			if !e.executes() {
				return
			}
			if resumed := e.ResumeInterruptedRuns(); len(resumed) > 0 {
				log.Printf("claimed %d run(s): %v", len(resumed), resumed)
			}
		}
	}()
}

func (e *Engine) wakeRunClaimLoop() {
	select {
	case e.claimKick <- struct{}{}:
	default:
	}
}

func (e *Engine) publish(runID string) {
	current, ok := e.repo.RunState(runID)
	if !ok {
		return
	}
	e.publishRun(current)
}

func finishingWindowsRun(r domain.Run) bool {
	s := r.ExecutionContext.WindowsCodex
	return s != nil && s.RequirementID != "" && domain.TerminalRunStatus(r.Status) && r.OwnerInstanceID != "" && r.LeaseUntil.After(time.Now())
}

func (e *Engine) publishRun(current domain.Run) {
	if finishingWindowsRun(current) {
		return
	}
	e.subMu.Lock()
	defer e.subMu.Unlock()
	for ch := range e.subs[current.ID] {
		offerRunSnapshot(ch, current)
	}
}

// All senders hold subMu. The one-slot channel therefore has room after
// this drain, even when the subscriber has not yet returned to its caller.
func offerRunSnapshot(ch chan domain.Run, current domain.Run) {
	select {
	case pending := <-ch:
		if pending.Revision > current.Revision {
			current = pending
		}
	default:
	}
	ch <- current
}
