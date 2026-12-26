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
	timer *time.Timer
}

// Called with mu held. Replacing the entry fences a callback which has
// already started and a late receipt for a different read.
func (w *runRecoveryWindows) replace(id, claim string, until time.Time) {
	if w.byRun == nil {
		w.byRun = make(map[string]*runRecoveryWindow)
	}
	if old := w.byRun[id]; old != nil {
		old.timer.Stop()
	}
	next := &runRecoveryWindow{claim: claim, until: until}
	w.byRun[id] = next
	next.timer = time.AfterFunc(time.Until(until), func() {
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
		if claim == "" || err != nil || delay < 5000 || delay > (1<<63-1)/int64(time.Millisecond) {
			c.Status(400)
			return
		}
		if current == nil || current.claim != claim || !now.Before(current.until) {
			c.Status(409)
			return
		}
		w.replace(id, "", now.Add(time.Duration(max(ms, delay))*time.Millisecond))
		c.Header("X-LoopForge-Run-Observer", "recorded")
	} else if current != nil && now.Before(current.until) {
		c.Header("X-LoopForge-Run-Observer", "follower")
	} else {
		w.serial++
		claim = strconv.FormatUint(w.serial, 10)
		w.replace(id, claim, now.Add(6*time.Hour))
		c.Header("X-LoopForge-Wait-Claim", claim)
		c.Header("X-LoopForge-Run-Observer", "leader")
	}
	c.Status(204)
}
