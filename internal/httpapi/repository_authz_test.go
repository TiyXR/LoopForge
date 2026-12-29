package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRepositoryWritesRequireProjectOwner(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")
	session := func(login string) *http.Cookie {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0]
	}
	call := func(cookie *http.Cookie, method, path, body string) int {
		r := httptest.NewRequest(method, "http://localhost"+path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	session("admin")
	owner, other := session("owner"), session("other")
	ownerUser, _ := s.UserByLoginName("owner")
	otherUser, _ := s.UserByLoginName("other")
	if err := s.PutProject(domain.Project{ID: "p1", Name: "P1", OwnerID: ownerUser.ID, Members: []domain.ProjectMember{{UserID: otherUser.ID, Role: "member"}}}); err != nil {
		t.Fatal(err)
	}
	add := `{"id":"r1","projectId":"p1","repoUrl":"https://github.com/acme/app","defaultBranch":"main","localPath":"/etc"}`
	if code := call(other, "POST", "/api/repositories", add); code != 403 {
		t.Fatalf("non-owner add: %d", code)
	}
	if code := call(owner, "POST", "/api/repositories", add); code != 200 {
		t.Fatalf("owner add: %d", code)
	}
	if saved, _ := s.Repository("r1"); saved.LocalPath != "" {
		t.Fatal("only platform administrators may point a repository at a host directory")
	}
	if code := call(other, "PUT", "/api/repositories", add); code != 403 {
		t.Fatalf("non-owner update: %d", code)
	}
	if code := call(other, "DELETE", "/api/repositories?id=r1", ""); code != 403 {
		t.Fatalf("non-owner delete: %d", code)
	}
	if _, ok := s.Repository("r1"); !ok {
		t.Fatal("repository must survive rejected writes")
	}

	if err := s.PutRunner(domain.Runner{ID: "local-git-runner", OwnerUserID: otherUser.ID, OS: "windows"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerSharedProjects("local-git-runner", otherUser.ID, []string{"p1"}); err != nil {
		t.Fatal(err)
	}
	source := `{"id":"r1","projectId":"p1","provider":"runner-local-git","localGit":{"runnerId":"local-git-runner"}}`
	if code := call(owner, "PUT", "/api/repositories", source); code != 403 {
		t.Fatalf("another runner's source selection: %d", code)
	}
	if code := call(other, "PUT", "/api/repositories", source[:len(source)-1]+`,"localPath":"fixture"}`); code != 400 {
		t.Fatalf("raw path accepted: %d", code)
	}
	withIntegration := add[:len(add)-1] + `,"integrateBranch":"integration"}`
	if code := call(owner, "PUT", "/api/repositories", withIntegration); code != 200 {
		t.Fatalf("set integration on the remote repository: %d", code)
	}
	if code := call(other, "PUT", "/api/repositories", source); code != 409 {
		t.Fatalf("switched a repository with an integration branch: %d", code)
	}
	if saved, _ := s.Repository("r1"); saved.IntegrateBranch != "integration" || saved.LocalGit != nil {
		t.Fatal("refused source selection changed the repository")
	}
	if code := call(owner, "PUT", "/api/repositories", add); code != 200 {
		t.Fatalf("clear integration on the remote repository: %d", code)
	}
	if code := call(other, "PUT", "/api/repositories", source); code != 200 {
		t.Fatalf("shared runner owner could not select its source: %d", code)
	}
	if saved, _ := s.Repository("r1"); saved.LocalGit == nil || saved.LocalGit.OwnerUserID != otherUser.ID ||
		saved.LocalGit.RunnerID != "local-git-runner" || saved.CloneURL != "" || saved.LocalPath != "" ||
		saved.Provider != domain.RepositoryProviderRunnerLocalGit || saved.DefaultBranch != "main" {
		t.Fatalf("source selection did not preserve the intended repository: %+v", saved)
	}
	rename := `{"id":"r1","projectId":"p1","provider":"runner-local-git","name":"renamed"}`
	if code := call(other, "PUT", "/api/repositories", rename); code != 403 {
		t.Fatalf("runner ownership extended repository edit permissions: %d", code)
	}
	if code := call(owner, "PUT", "/api/repositories", rename); code != 200 {
		t.Fatalf("repository owner cannot rename the local Git repository: %d", code)
	}
	for _, field := range []string{`,"localPath":"fixture"`, `,"localGit":{"runnerId":"elsewhere","ownerUserId":1}`, `,"integrateBranch":"integration"`} {
		if code := call(owner, "PUT", "/api/repositories", rename[:len(rename)-1]+field+"}"); code != 409 {
			t.Fatalf("regular edit accepted incompatible source settings: %d", code)
		}
	}
	if saved, _ := s.Repository("r1"); saved.ID != "r1" || saved.ProjectID != "p1" || saved.Name != "renamed" ||
		saved.LocalGit == nil || saved.LocalGit.OwnerUserID != otherUser.ID || saved.LocalGit.RunnerID != "local-git-runner" ||
		saved.DefaultBranch != "main" || saved.LocalPath != "" || saved.IntegrateBranch != "" {
		t.Fatal("rename or rejected edits changed the repository identity or source")
	}
	if code := call(owner, "PUT", "/api/repositories", `{"id":"r1","projectId":"p1","repoUrl":"https://github.com/acme/app","name":"renamed"}`); code != 409 {
		t.Fatalf("regular repository editing restored a remote source: %d", code)
	}
	if code := call(owner, "DELETE", "/api/repositories?id=r1", ""); code != 200 {
		t.Fatalf("owner delete: %d", code)
	}
}
