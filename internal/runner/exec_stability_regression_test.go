package runner

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestStreamPipeHandlesLineLargerThan1MiB(t *testing.T) {
	batcher := newEventBatcher(domain.RunnerTask{ID: "task-big-line"}, nil)
	bigLine := strings.Repeat("a", (1<<20)+128) + "\ntail-line\n"
	done := make(chan struct{}, 1)
	streamPipe(bytes.NewBufferString(bigLine), "stdout", batcher, done)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("streamPipe hung on >1MiB line")
	}
	joined := batcher.result()
	if !strings.Contains(joined, "tail-line") {
		t.Fatalf("expected tail-line after >1MiB line, got %q", joined)
	}
}
