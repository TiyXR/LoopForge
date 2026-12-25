package httpapi

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func TestWindowsFocusInputTransfer(t *testing.T) {
	for _, blob := range []bool{false, true} {
		store, err := repo.OpenTest()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.Close)
		h := runnersHandlers{deps: &deps{repo: store}}
		prompt := `{"requirementId":"R","revision":3,"repository":"r","service":"inventory","goal":"当前目标","ruleId":"common","taskBranch":"codex/scope","acceptanceIds":["A"],"baselineSha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","ruleSha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","ruleVersion":"cccccccccccccccccccccccccccccccccccccccc","allowedFiles":[],"dependencies":[],"removeDependencies":[],"focus":{"version":1,"nonGoals":["format"],"stopWhen":["done"],"supersedes":[],"references":[]}}`
		b, err := domain.ParseWindowsDesignBrief(prompt)
		if err != nil {
			t.Fatal(err)
		}
		raw := `{"requirementId":"R","revision":3,"candidateSha":null,"summary":"旧要求","files":["示例.py"],"risks":["答案"]}`
		a := domain.Artifact{ID: "change", RunID: "r", Name: "change", Path: "change.json", NodeID: "dev", Attempt: 1, Size: int64(len(raw)), Content: raw, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))}
		view, err := b.WindowsInput("review", a)
		if err != nil {
			t.Fatal(err)
		}
		if blob {
			id := domain.RunnerOutputBlobID("task", a.Path)
			if _, err := store.SaveArtifactBlob(t.Context(), "r", id, strings.NewReader(raw)); err != nil {
				t.Fatal(err)
			}
			a.BlobID = id
			a.Content = ""
		}
		if err = store.PutRun(domain.Run{ID: "r", Status: "running", Artifacts: []domain.Artifact{a}}); err != nil {
			t.Fatal(err)
		}
		task := domain.RunnerTask{RunID: "r", Prompt: prompt, Invocation: &domain.RunnerInvocation{WindowsRole: &domain.WindowsCodexRole{Key: "review"}}}
		for _, digest := range []string{view.SHA256, a.SHA256} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/", nil)
			h.transferInput(c, task, domain.RunnerInputFile{ArtifactID: "change", SHA256: digest})
			body := w.Body.String()
			if digest == view.SHA256 {
				if w.Code != 200 || body != view.Content || !strings.Contains(body, "示例.py") || strings.Contains(body, "答案") {
					t.Fatalf("transfer blob=%t code=%d body=%s", blob, w.Code, body)
				}
			} else if w.Code != 409 || strings.Contains(body, "旧要求") {
				t.Fatal("received unprojected input")
			}
		}
	}
}
