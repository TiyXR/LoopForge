package engine

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"gorm.io/gorm"
)

func TestSubscribeDuringFirstSnapshot(t *testing.T) {
	e, s := cvEEngine(t)
	const id = "first-snapshot"
	if err := s.PutRun(domain.Run{ID: id, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	// The snapshot read already has revision 1. A worker publishes 2
	// before the first snapshot is handed to the subscriber.
	if err := s.DB.Callback().Query().After("gorm:query").Register("advance_during_read", func(tx *gorm.DB) {
		if tx.Statement.Table == "run_logs" {
			e.publishRun(domain.Run{ID: id, Revision: 2, Status: "cancelled"})
		}
	}); err != nil {
		t.Fatal(err)
	}
	ch, release, err := e.Subscribe(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if got := <-ch; got.Revision != 2 || got.Status != "cancelled" {
		t.Fatalf("first update lost, got revision %d", got.Revision)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(release)
	}
	wg.Wait()
	if _, ok := <-ch; ok || len(e.subs) != 0 {
		t.Fatal("stale subscriber")
	}
}

func TestSubscriptionSkipsUnchangedRunPayloads(t *testing.T) {
	t.Parallel()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.PutRun(domain.Run{ID: "poll-query", Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	var childReads atomic.Int64
	if err := s.DB.Callback().Query().After("gorm:query").Register("count_poll_children", func(tx *gorm.DB) {
		switch tx.Statement.Table {
		case "run_nodes", "run_artifacts", "run_logs", "run_telemetry":
			childReads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	e := New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	updates, cancel, err := e.Subscribe("poll-query")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	initial := <-updates
	before := childReads.Load()
	select {
	case <-updates:
		t.Fatal("unchanged revision was republished")
	case <-time.After(750 * time.Millisecond):
	}
	if childReads.Load() != before {
		t.Fatal("idle subscription reread run payloads")
	}
	if err := s.DB.Exec("UPDATE runs SET revision=revision+1, status='failed' WHERE id=?", "poll-query").Error; err != nil {
		t.Fatal(err)
	}
	select {
	case next := <-updates:
		if next.Revision != initial.Revision+1 || next.Status != "failed" {
			t.Fatal("external update was not observed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("subscription did not observe revision change")
	}
}

func TestSubscribeWindowsFocusWaitsForWorkerRelease(t *testing.T) {
	e, s := cvEEngine(t)
	const id = "settling-on-another-worker"
	r := domain.Run{ID: id, Status: "running"}
	if err := s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	if err := s.TryAcquireRunLease(id, "remote-worker", 0, time.Minute); err != nil {
		t.Fatal(err)
	}
	r, _ = s.RunState(id)
	r.Status = "failed"
	r.ExecutionContext.WindowsCodex = &domain.WindowsCodexSelection{RequirementID: "A"}
	if err := s.PutRunSettlement(r); err != nil {
		t.Fatal(err)
	}
	before, _ := s.RunState(id)
	updates, release, err := e.Subscribe(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	select {
	case <-updates:
		t.Fatal("premature terminal notification while worker is settling")
	default:
	}
	if err := s.ReleaseRunLease(id, "remote-worker", before.Generation); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-updates:
		if got.Revision != before.Revision || got.OwnerInstanceID != "" || got.Status != "failed" {
			t.Fatal("wrong final snapshot")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lease release without revision change not observed")
	}
}
