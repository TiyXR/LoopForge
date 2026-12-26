package httpapi

import (
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// The stream and the browser that last checked a run can disappear
// independently. Keep only recovery timing, never a user's run data.
type runRecoveryWindows struct {
	mu     sync.Mutex
	serial uint64
	byRun  map[string]*runRecoveryWindow
}

type runRecoveryWindow struct {
	claim string
	until time.Time
	limit time.Time
	delay int64
	timer *time.Timer
}

// Called with mu held. Replacing the entry fences a callback which has
// already started and a late receipt for a different read.
func (w *runRecoveryWindows) replace(id string, next *runRecoveryWindow) {
	if w.byRun == nil {
		w.byRun = make(map[string]*runRecoveryWindow)
	}
	if old := w.byRun[id]; old != nil {
		old.timer.Stop()
	}
	w.byRun[id] = next
	// Remember the last delay across a change of browser, even if the
	// minimum interval has just elapsed. No polling is needed for cleanup.
	keep := max(6*time.Hour, time.Until(next.until), time.Until(next.limit))
	next.timer = time.AfterFunc(keep, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.byRun[id] == next {
			delete(w.byRun, id)
		}
	})
}

// HEAD /wait coordinates automatic reads without loading the run. Reserve
// before GET, then record the actual next delay, including Retry-After.
// A lost receipt leaves the reservation until the six-hour watch deadline.
func (h *streamHandlers) runObserverWindow(c *gin.Context) {
	id := c.Param("id")
	ms, err := strconv.ParseInt(c.GetHeader("X-LoopForge-Wait-Ms"), 10, 64)
	c.Header("Cache-Control", "no-store")
	if id == "" || err != nil || ms < 5000 || ms > 300000 {
		c.Status(400)
		return
	}
	w := &h.recoveryWindows
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	current := w.byRun[id]
	claim, backoff := c.GetHeader("X-LoopForge-Wait-Claim"), c.GetHeader("X-LoopForge-Backoff-Ms")
	if claim != "" || backoff != "" {
		delay, err := strconv.ParseInt(backoff, 10, 64)
		if err != nil || delay < 5000 || delay > (1<<63-1)/int64(time.Millisecond) {
			c.Status(400)
			return
		}
		until := now.Add(time.Duration(max(ms, delay)) * time.Millisecond)
		if claim == "" {
			// A stream or an event-triggered read may itself be rate
			// limited. It can extend but never release another read.
			if current == nil {
				w.replace(id, &runRecoveryWindow{limit: until})
			} else if current.limit.Before(until) {
				w.replace(id, &runRecoveryWindow{
					claim: current.claim, until: current.until, delay: current.delay, limit: until,
				})
			}
		} else if current == nil || current.claim != claim || !now.Before(current.until) {
			c.Status(409)
			return
		} else {
			if remaining := current.limit.Sub(now); remaining > 0 {
				c.Header("Retry-After", strconv.FormatInt(int64((remaining-1)/time.Second)+1, 10))
			}
			w.replace(id, &runRecoveryWindow{until: until, limit: current.limit, delay: ms})
		}
		c.Header("X-LoopForge-Run-Observer", "recorded")
	} else if current != nil && (now.Before(current.until) || now.Before(current.limit)) {
		c.Header("X-LoopForge-Run-Observer", "follower")
	} else {
		w.serial++
		claim = strconv.FormatUint(w.serial, 10)
		if current != nil {
			ms = max(ms, current.delay)
		}
		w.replace(id, &runRecoveryWindow{claim: claim, until: now.Add(6 * time.Hour)})
		c.Header("X-LoopForge-Wait-Claim", claim)
		c.Header("X-LoopForge-Wait-Ms", strconv.FormatInt(ms, 10))
		c.Header("X-LoopForge-Run-Observer", "leader")
	}
	c.Status(204)
}
