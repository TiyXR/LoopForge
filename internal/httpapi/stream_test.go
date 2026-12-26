package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

func TestRunStreamDeliversLiveSnapshots(t *testing.T) {
	dir := t.TempDir()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	wf := domain.WorkflowDefinition{ID: "live", Name: "Live", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "work", Name: "Work", Type: "command", Command: "printf live", MaxAttempts: 1}}}
	if err := s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	e := engine.New(s, runtime.NewManager(filepath.Join(dir, "workspaces")))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := e.Drain(ctx); err != nil {
			t.Error(err)
		}
	})
	run, err := e.Start(wf.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		current, ok := s.Run(run.ID)
		if ok && current.LogSequence > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not produce a log before the SSE assertion deadline")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := &Server{deps: &deps{repo: s, engine: e}}
	srv.stream = &streamHandlers{deps: srv.deps}
	g := gin.New()
	g.GET("/api/runs/:id/stream", srv.stream.streamRun)
	req := httptest.NewRequest("GET", "/api/runs/"+run.ID+"/stream", nil).WithContext(ctx)
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		g.ServeHTTP(recorder, req)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content type = %q", got)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "event: run") || !strings.Contains(body, run.ID) || !strings.Contains(body, "telemetryDelta") || !strings.Contains(body, "logDelta") {
		t.Fatalf("stream missing live snapshot: %s", body)
	}
	if !strings.Contains(body, `"logDelta":[{`) {
		t.Fatalf("stream did not deliver incremental logs: %s", body)
	}
}

func TestDeleteRunEndpoint(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutWorkflow(domain.WorkflowDefinition{ID: "wf", Name: "WF", SandboxProfileID: "test-native"}); err != nil {
		t.Fatal(err)
	}
	h := New(st, engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")
	if err := st.PutRun(domain.Run{ID: "done-run", WorkflowID: "wf", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutRun(domain.Run{ID: "live-run", WorkflowID: "wf", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	requestJSON[map[string]string](t, h, http.MethodDelete, "/api/runs/live-run", nil, http.StatusBadRequest)
	if _, ok := st.Run("live-run"); !ok {
		t.Fatal("live run was deleted")
	}
	requestJSON[map[string]string](t, h, http.MethodDelete, "/api/runs/done-run", nil, http.StatusOK)
	if _, ok := st.Run("done-run"); ok {
		t.Fatal("settled run was not deleted")
	}
}

func TestWindowsFocusObserverSelection(t *testing.T) {
	h := &streamHandlers{}
	claim := func(id, want string) func() {
		t.Helper()
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		stop := h.observeWorkbenchRun(ctx, id)
		if rec.Header().Get("X-LoopForge-Run-Observer") != want {
			t.Fatalf("wrong recovery owner for %s", id)
		}
		return stop
	}
	active := claim("a", "leader")
	claim("a", "follower")()
	claim("b", "leader")()
	claim("a", "follower")()
	active()
	claim("a", "leader")()
	w := domain.WorkflowDefinition{Tags: []string{"internal", "long-build"}}
	got := publicRun(domain.Run{WorkflowSnapshot: w}, true)
	if tags := got.WorkflowSnapshot.Tags; len(tags) != 1 || tags[0] != "long-build" {
		t.Fatal("lost build delay")
	}
}

func TestWindowsFocusStaggeredBrowserRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &streamHandlers{}
		g := gin.New()
		g.HEAD("/api/runs/:id/wait", h.runObserverWindow)
		check := func(id, delay, want string, code int, receipt ...string) string {
			t.Helper()
			r := httptest.NewRequest(http.MethodHead, "/api/runs/"+id+"/wait", nil)
			r.Header.Set("X-LoopForge-Wait-Ms", delay)
			if len(receipt) == 2 {
				r.Header.Set("X-LoopForge-Wait-Claim", receipt[0])
				r.Header.Set("X-LoopForge-Backoff-Ms", receipt[1])
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if w.Code != code || w.Body.Len() != 0 || w.Header().Get("X-LoopForge-Run-Observer") != want {
				t.Fatalf("observer: %d %v", w.Code, w.Header())
			}
			return w.Header().Get("X-LoopForge-Wait-Claim")
		}
		check("a", "4999", "", 400)
		first := check("a", "5000", "leader", 204)
		if first == "" {
			t.Fatal("missing claim")
		}
		time.Sleep(time.Second)
		check("a", "5000", "follower", 204)
		build := check("b", "60000", "leader", 204)
		check("b", "60000", "recorded", 204, build, "5000")
		time.Sleep(4 * time.Second)
		synctest.Wait()
		// A slow read is still outstanding after the original five seconds.
		check("a", "5000", "follower", 204)
		check("a", "5000", "recorded", 204, first, "10000")
		time.Sleep(8 * time.Second)
		check("a", "5000", "follower", 204)
		time.Sleep(2 * time.Second)
		second := check("a", "5000", "leader", 204)
		check("a", "5000", "", 409, first, "5000")
		check("a", "5000", "recorded", 204, second, "420000")
		check("b", "60000", "follower", 204)
		time.Sleep(420*time.Second - time.Millisecond)
		check("a", "5000", "follower", 204)
		time.Sleep(time.Millisecond)
		check("a", "5000", "leader", 204)
		check("a", "5000", "follower", 204)
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		check("a", "5000", "leader", 204)
	})
}

func TestWindowsFocusSharedRecoveryLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &streamHandlers{}
		g := gin.New()
		g.HEAD("/api/runs/:id/wait", h.runObserverWindow)
		request := func(ms, claim, backoff, want string) http.Header {
			t.Helper()
			req := httptest.NewRequest(http.MethodHead, "/api/runs/a/wait", nil)
			req.Header.Set("X-LoopForge-Wait-Ms", ms)
			req.Header.Set("X-LoopForge-Wait-Claim", claim)
			req.Header.Set("X-LoopForge-Backoff-Ms", backoff)
			w := httptest.NewRecorder()
			g.ServeHTTP(w, req)
			if w.Code != 204 || w.Header().Get("X-LoopForge-Run-Observer") != want {
				t.Fatalf("unexpected recovery %d %v", w.Code, w.Header())
			}
			return w.Header()
		}
		request("5000", "", "420000", "recorded")
		time.Sleep(4 * time.Second)
		request("5000", "", "5000", "recorded")
		request("5000", "", "", "follower")
		time.Sleep(416 * time.Second)
		claim := request("5000", "", "", "leader").Get("X-LoopForge-Wait-Claim")
		request("5000", "", "480000", "recorded")
		time.Sleep(10 * time.Second)
		if request("10000", claim, "10000", "recorded").Get("Retry-After") != "470" {
			t.Fatal("in-flight status lost the stream limit")
		}
		time.Sleep(469 * time.Second)
		request("5000", "", "", "follower")
		time.Sleep(time.Second)
		if request("5000", "", "", "leader").Get("X-LoopForge-Wait-Ms") != "10000" {
			t.Fatal("successor failed to inherit the previous backoff")
		}
	})
}

func TestWindowsFocusLongBuildSummary(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := domain.Run{ID: "tagged", WorkflowID: "build", Status: "queued", WorkflowSnapshot: domain.WorkflowDefinition{ID: "build", Tags: []string{"long-build", "unrelated"}}}
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	rows, err := st.RunSummaries()
	if err != nil || len(rows) != 1 {
		t.Fatalf("summary: %v rows=%d", err, len(rows))
	}
	if tags := publicRun(rows[0], true).WorkflowSnapshot.Tags; len(tags) != 1 || tags[0] != "long-build" {
		t.Fatalf("summary tags=%v", tags)
	}
}
