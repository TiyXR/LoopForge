package repo

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Exercise the run transaction separately from template authentication.
// The catalog and nodes come from the real legacy queue fixture.
func (q *windowsQueue) focusRevision(id, previous string, revision int) domain.Run {
	q.t.Helper()
	wf, _ := q.Workflow(q.run.WorkflowID)
	b, err := domain.ParseWindowsDesignBrief(wf.Nodes[0].NodePrompt)
	q.check(err)
	b.Revision = revision
	b.Focus = &domain.WindowsFocus{Version: 1, PreviousRunID: previous, NonGoals: []string{"unrelated"},
		StopWhen: []string{"done"}, Supersedes: []string{"R2/A"}, References: []string{}}
	wf.Nodes[0].NodePrompt = string(mustJSON(b))
	q.check(q.PutWorkflow(wf))
	wf, err = q.PublishWorkflow(wf.ID)
	q.check(err)
	s := *q.run.ExecutionContext.WindowsCodex
	s.WorkflowRevision, s.RequirementID, s.RequirementRevision, s.PreviousRunID = wf.Revision, b.RequirementID, revision, previous
	run := q.run
	run.ID, run.Generation, run.WorkflowSnapshot, run.ExecutionContext.WindowsCodex = id, 0, wf, &s
	return run
}

func TestWindowsRevisionAdmission(t *testing.T) {
	q := newWindowsQueue(t)
	initial := q.run
	initial.Status = "succeeded"
	q.check(q.PutRun(initial))
	q.check(q.ReleaseRunLease(initial.ID, "engine", 1))
	old := q.focusRevision("old", "", 2)
	q.check(q.PutRun(old))
	stored, _ := q.RunState(old.ID)
	if stored.Status != "running" {
		t.Fatal(stored.Status)
	}
	wf := old.WorkflowSnapshot
	wf.Name += " (draft)"
	q.check(q.PutWorkflow(wf))
	if _, err := q.PublishWorkflow(wf.ID); err == nil {
		t.Fatal("published while prior attempt was active")
	}
	if _, err := q.RequestRunCancelAtRevision(old.ID, stored.Revision+1); !errors.Is(err, ErrRunDecisionStale) {
		t.Fatal("stale cancel", err)
	}
	_, err := q.RequestRunCancelAtRevision(old.ID, stored.Revision)
	q.check(err)
	if err := q.PutRun(stored); !errors.Is(err, ErrRunDecisionStale) {
		t.Fatal("worker overwrote cancellation", err)
	}
	stored, _ = q.RunState(old.ID)
	stored.Status = "cancelled"
	q.check(q.PutRunSettlement(stored))
	for _, previous := range []string{"", "unknown", q.run.ID} {
		bad := q.focusRevision("new", previous, 3)
		if q.CheckWindowsPredecessor(bad.WorkflowSnapshot, *bad.ExecutionContext.WindowsCodex) == nil || q.PutRun(bad) == nil {
			t.Fatalf("accepted unrelated predecessor %q", previous)
		}
	}
	good := q.focusRevision("new", old.ID, 3)
	q.check(q.CheckWindowsPredecessor(good.WorkflowSnapshot, *good.ExecutionContext.WindowsCodex))
	h, err := q.WindowsHistory(old.ID)
	q.check(err)
	b, _ := domain.WindowsRunBrief(good)
	s := *good.ExecutionContext.WindowsCodex
	b.Focus.Supersedes = []string{"R1/A"}
	if h.CheckSuccessor(b, s) == nil {
		t.Fatal("accepted a revision without a replaced clause from the previous brief")
	}
	b.Revision, s.RequirementRevision = 2, 2
	q.check(h.CheckSuccessor(b, s))
	b.Goal += " changed"
	if h.CheckSuccessor(b, s) == nil {
		t.Fatal("changed goal without raising revision")
	}
	var wg sync.WaitGroup
	results := make(chan string, 2)
	for _, id := range []string{"new", "duplicate"} {
		wg.Go(func() {
			r := good
			r.ID = id
			if q.PutRun(r) == nil {
				results <- id
			}
		})
	}
	wg.Wait()
	if len(results) != 1 {
		t.Fatalf("accepted %d concurrent successors", len(results))
	}
	history, err := q.WindowsPredecessors(<-results)
	q.check(err)
	if len(history) != 1 || history[0].Run.ID != old.ID || history[0].Brief.Revision != 2 || len(history[0].Tasks) != 0 {
		t.Fatal("lost original run snapshot")
	}
	if q.CheckWindowsPredecessor(good.WorkflowSnapshot, *good.ExecutionContext.WindowsCodex) == nil {
		t.Fatal("preflight accepted a branch from an obsolete run")
	}
}

func TestWindowsRevisionCancelQueued(t *testing.T) {
	q := newWindowsQueue(t)
	q.check(q.SetRunnerRunLimit(q.machine.ID, 1))
	r := q.focusRevision("queued", "", 2)
	q.check(q.PutRun(r))
	queued, _ := q.RunState(r.ID)
	if ok, err := q.CancelQueuedRunAtRevision(r.ID, queued.Revision+1); ok || !errors.Is(err, ErrRunDecisionStale) {
		t.Fatal("stale cancellation", err)
	}
	if ok, err := q.CancelQueuedRunAtRevision(r.ID, queued.Revision); !ok || err != nil {
		t.Fatal("cancel before dispatch", err)
	}
	if ok, err := q.CancelQueuedRunAtRevision(r.ID, queued.Revision); ok || !errors.Is(err, ErrRunDecisionStale) {
		t.Fatal("duplicate cancellation", err)
	}
	next := q.focusRevision("new", r.ID, 3)
	q.check(q.PutRun(next))
}

func TestWindowsRevisionRecheckedAtRetryAndPromotion(t *testing.T) {
	for _, when := range []string{"before retry", "while queued"} {
		t.Run(when, func(t *testing.T) {
			q := newWindowsQueue(t)
			q.check(q.SetRunnerRunLimit(q.machine.ID, 1))
			run := q.focusRevision("retained", "", 2)
			run.Status = "failed"
			q.check(q.PutRun(run))
			run, _ = q.RunState(run.ID)
			before := run.Revision
			run.Status = "running"
			if when == "while queued" {
				q.check(q.PutRunAtRevision(run, before))
				if queued, _ := q.RunState(run.ID); queued.Status != "queued" || queued.AdmissionState != "retained" {
					t.Fatalf("failed recovery did not queue: %+v", queued)
				}
			}
			wf := run.WorkflowSnapshot
			wf.Name += " (edited)"
			q.check(q.PutWorkflow(wf))
			if when == "before retry" {
				if err := q.PutRunDecisionWithLease(run, "engine", time.Minute); err == nil {
					t.Fatal("queued a retry against a changed brief")
				}
				if got, _ := q.RunState(run.ID); got.Status != "failed" || got.Revision != before || got.Generation != run.Generation || got.OwnerInstanceID != run.OwnerInstanceID || !got.LeaseUntil.Equal(run.LeaseUntil) || len(got.Events) != 0 {
					t.Fatalf("rejected retry changed the run: %+v", got)
				}
				return
			}
			q.check(q.PutRun(personalRun("next", "proj", q.machine.ID)))
			q.run.Status = "succeeded"
			q.check(q.PutRun(q.run))
			promoted, err := q.PromoteQueuedRuns()
			q.check(err)
			if len(promoted) != 1 || promoted[0] != "next" {
				t.Fatalf("obsolete retry consumed capacity: %v", promoted)
			}
			if got, _ := q.RunState(run.ID); got.Status != "failed" || got.AdmissionState != "retained" ||
				len(got.Events) != 2 || got.Events[1].Type != domain.RunEventFailed || got.Events[1].Message != staleWindowsRevision {
				t.Fatalf("failed retry lost its checkout or decision: %+v", got)
			}
		})
	}
}

func TestWindowsRevisionCommitLease(t *testing.T) {
	q := newWindowsQueue(t)
	q.complete("requirement", queueRequirements)
	q.complete("design", queueDesign)
	task := q.next("change")
	q.check(q.enqueue(task))
	q.claim(task.ID)
	q.check(q.StartRunnerTask(task.ID, "pc", time.Now().UTC()))
	// Exercise the same running-task check with the synthetic role set.
	row, ok := takeRunnerTask(q.DB, task.ID)
	if !ok {
		t.Fatal("missing active task")
	}
	active, generation := decodeRunnerTask(row)
	check := func() error {
		return q.checkWindowsLease(q.DB, q.machine, active, generation, time.Now().UTC())
	}
	q.check(check())
	wf, _ := q.Workflow(q.run.WorkflowID)
	wf.Name += " (draft)"
	q.check(q.PutWorkflow(wf))
	if check() == nil {
		t.Fatal("commit allowed after brief changed")
	}
}

func TestWindowsRevisionRequiresExit(t *testing.T) {
	for _, stage := range []string{"queued", "running", "candidate"} {
		t.Run(stage, func(t *testing.T) {
			q := newWindowsQueue(t)
			q.complete("requirement", queueRequirements)
			if stage == "candidate" {
				q.complete("design", queueDesign)
				q.complete("change", queueStatement("development")+`"candidateSha":null,"files":["reader.go"],"dependencies":[],"removeDependencies":[],"removals":[],"localTests":[],"risks":[],"openIssues":[]}`)
			}
			id := "design"
			if stage == "candidate" {
				id = "review"
			}
			task := q.next(id)
			q.check(q.enqueue(task))
			if stage == "running" {
				q.claim(task.ID)
				q.check(q.StartRunnerTask(task.ID, "pc", time.Now().UTC()))
			}
			_, err := q.CancelRunnerTasksForRun(q.run.ID, time.Now().UTC())
			q.check(err)
			q.run.Nodes[id].Status, q.run.Status = "cancelled", "cancelled"
			q.check(q.PutRun(q.run))
			var h domain.WindowsRunHistory
			load := func() bool {
				h.Run, _ = q.RunState(q.run.ID)
				h.Tasks, err = q.windowsRunTasks(q.run.ID, "")
				q.check(err)
				events := map[string][]domain.RunnerTaskEvent{}
				for _, t := range h.Tasks {
					events[t.ID] = q.RunnerTaskEvents(t.ID)
				}
				return h.ConfirmedExit(events)
			}
			if load() {
				t.Fatal("ignored active lease")
			}
			q.check(q.ReleaseRunLease(q.run.ID, "engine", 1))
			if stage == "running" {
				if load() {
					t.Fatal("cancel request is not proof of exit")
				}
				q.check(q.CompleteRunnerTask(task.ID, "pc", domain.RunnerTaskCanceled, new(int), "", "", nil, nil, time.Now().UTC()))
				if load() {
					t.Fatal("accepted missing process events")
				}
				events := q.RunnerTaskEvents("task-requirement-1")[:4]
				for i := range events {
					events[i].Data = strings.ReplaceAll(events[i].Data, "requirement", id)
				}
				_, err = q.AppendRunnerTaskEvents(task.ID, events)
				q.check(err)
			}
			if !load() {
				t.Fatal("confirmed attempts rejected")
			}
			if h.ConfirmedExit(nil) {
				t.Fatal("missing earlier exit evidence accepted")
			}
		})
	}
}

func TestWindowsRevisionRefusedBeforeDispatch(t *testing.T) {
	for _, status := range []string{"failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			q := newWindowsQueue(t)
			initial := q.run
			initial.Status = "succeeded"
			q.check(q.PutRun(initial))
			q.check(q.ReleaseRunLease(initial.ID, "engine", 1))
			r := q.focusRevision("guarded", "", 2)
			q.check(q.PutRun(r))
			r, _ = q.RunState(r.ID)
			id := "requirement"
			n := r.Nodes[id]
			now := time.Now().UTC()
			n.StartedAt, n.Status, n.Attempt = now, "running", 1
			r.Events = append(r.Events, domain.RunEvent{ID: "started", RunID: r.ID, NodeID: id, Type: "node.started", Timestamp: now})
			q.check(q.PutRun(r))
			r, _ = q.RunState(r.ID)
			r.Status, r.Nodes[id].Status = status, status
			q.check(q.PutRunSettlement(r))
			if q.DeleteRun(r.ID) == nil {
				t.Fatal("deleted correction history")
			}
			h, err := q.WindowsHistory(r.ID)
			q.check(err)
			if !h.ConfirmedExit(nil) {
				t.Fatalf("refusal not recognized %s, events %v", h.Run.Status, h.Run.Events)
			}
			ev := h.Run.Events[len(h.Run.Events)-1]
			if ev.Type != domain.WindowsNotDispatched || ev.Message != "1" {
				t.Fatal("missing dispatch receipt")
			}
			h.Run.Events[len(h.Run.Events)-1].Message = "2"
			if h.ConfirmedExit(nil) {
				t.Fatal("accepted mismatched dispatch receipt")
			}
			h.Run.Events[len(h.Run.Events)-1] = ev
			if status == "failed" {
				if domain.CheckWindowsRestart(h.Brief, []domain.WindowsRunHistory{h}) == nil {
					t.Fatal("accepted unverified restart")
				}
				b := h.Brief
				f := *b.Focus
				f.References = []string{"verified/current"}
				b.Focus = &f
				q.check(domain.CheckWindowsRestart(b, []domain.WindowsRunHistory{h}))
			}
			next := q.focusRevision("fixed", r.ID, 3)
			q.check(q.PutRun(next))
		})
	}
}

func TestWindowsRevisionRetryChecksExit(t *testing.T) {
	q := newWindowsQueue(t)
	initial := q.run
	initial.Status = "succeeded"
	q.check(q.PutRun(initial))
	q.check(q.ReleaseRunLease(initial.ID, "engine", 1))
	r := q.focusRevision("retry", "", 2)
	q.check(q.PutRun(r))
	q.check(q.TryAcquireRunLease(r.ID, "worker", 0, time.Minute))
	r, _ = q.RunState(r.ID)
	r.Status = "failed"
	q.check(q.PutRunSettlement(r))
	latest, _ := q.RunState(r.ID)
	if _, err := q.WindowsRetryHistory(r.ID, latest.Revision); !errors.Is(err, errWindowsExit) {
		t.Fatal("accepted active lease", err)
	}
	q.check(q.ReleaseRunLease(r.ID, "worker", latest.Generation))
	if _, err := q.WindowsRetryHistory(r.ID, latest.Revision-1); !errors.Is(err, ErrRunDecisionStale) {
		t.Fatal("accepted stale retry", err)
	}
	_, err := q.WindowsRetryHistory(r.ID, latest.Revision)
	q.check(err)
	n := latest.Nodes["requirement"]
	n.Status, n.Attempt = "failed", 2
	q.check(q.PutRun(latest))
	if _, err := q.WindowsRetryHistory(r.ID, latest.Revision+1); !errors.Is(err, errWindowsExit) {
		t.Fatal("accepted missing previous attempt", err)
	}
}

func TestWindowsRevisionStaleFirstLaunchCanBeReplaced(t *testing.T) {
	q := newWindowsQueue(t)
	q.check(q.SetRunnerRunLimit(q.machine.ID, 1))
	first := q.focusRevision("initial", "", 2)
	q.check(q.PutRun(first))
	wf := first.WorkflowSnapshot
	wf.Name += " (edited)"
	q.check(q.PutWorkflow(wf))
	q.run.Status = "succeeded"
	q.check(q.PutRun(q.run))
	ids, err := q.PromoteQueuedRuns()
	q.check(err)
	stale, _ := q.RunState(first.ID)
	if len(ids) != 0 || stale.Status != "cancelled" || stale.AdmissionState != "unstarted" {
		t.Fatalf("stale first launch became a failed attempt: %s/%s", stale.Status, stale.AdmissionState)
	}
	next := q.focusRevision("replacement", first.ID, 2)
	q.check(q.CheckWindowsPredecessor(next.WorkflowSnapshot, *next.ExecutionContext.WindowsCodex))
	q.check(q.PutRun(next))
}
