package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

func desktopLocalGitFixture(base string) domain.RunnerTask {
	task := codexFixture()
	repo := task.Invocation.Repository
	repo.RepositoryID, repo.CloneURL, repo.Ref, repo.Dir = "sample", "", "refs/heads/main", "sample"
	repo.LocalGit = &domain.RunnerLocalGitSnapshot{
		RunnerLocalGitSource: domain.RunnerLocalGitSource{RunnerID: task.RunnerID, OwnerUserID: 7},
		ProjectID:            task.Sandbox.Profile.ProjectID, RepositoryID: "sample", BaseRef: repo.Ref, BaseCommit: base,
	}
	return task
}

func TestDesktopLocalGitProjection(t *testing.T) {
	base := strings.Repeat("a", 40)
	task := desktopLocalGitFixture(base)
	first, err := ProjectDesktopCodexTask(task)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ProjectDesktopCodexTask(first)
	if err != nil || !reflect.DeepEqual(first, second) || first.Invocation.Repositories[0].LocalGit == task.Invocation.Repository.LocalGit {
		t.Fatal("frozen local Git selection was not independently and consistently projected", err)
	}
	for name, edit := range map[string]func(*domain.RunnerRepository){
		"other owner":      func(r *domain.RunnerRepository) { r.LocalGit.OwnerUserID = 0 },
		"other runner":     func(r *domain.RunnerRepository) { r.LocalGit.RunnerID = "other" },
		"other project":    func(r *domain.RunnerRepository) { r.LocalGit.ProjectID = "other" },
		"other repository": func(r *domain.RunnerRepository) { r.LocalGit.RepositoryID = "other" },
		"other ref":        func(r *domain.RunnerRepository) { r.Ref = "refs/heads/other" },
		"short commit":     func(r *domain.RunnerRepository) { r.LocalGit.BaseCommit = "a" },
		"explicit path":    func(r *domain.RunnerRepository) { r.CloneURL = `D:\unregistered.git` },
		"remote branch":    func(r *domain.RunnerRepository) { r.RequireExistingWorkBranch = true },
	} {
		t.Run(name, func(t *testing.T) {
			bad := desktopLocalGitFixture(base)
			edit(bad.Invocation.Repository)
			if _, err := ProjectDesktopCodexTask(bad); err == nil {
				t.Fatal("accepted mismatched source selection")
			}
		})
	}
	if err := checkoutInvocationRepositories(t.Context(), t.TempDir(), task.Invocation); err == nil {
		t.Fatal("local source silently used the generic checkout path")
	}
}

func TestDesktopLocalGitExecution(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "original")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := gitwork.C(gitwork.WithLocalGitCheckoutCommands(t.Context()), dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git(source, "init", "--initial-branch=main", "--template=")
	if err := os.WriteFile(filepath.Join(source, "version.txt"), []byte("1.8.2.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(source, "add", "version.txt")
	git(source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Fixture baseline")
	base := git(source, "rev-parse", "HEAD")
	config := filepath.Join(root, desktopLocalGitFilename)
	data, err := json.Marshal(map[string]any{"repositories": []map[string]any{{"ownerUserId": 7, "repositoryId": "sample", "path": source}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(root, "fixture-gate.exe")
	if err := os.WriteFile(gate, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_GATE_MCP_BINARY", gate)
	for _, mode := range []string{"match", "moved", "unconfigured owner"} {
		t.Run(mode, func(t *testing.T) {
			task := desktopLocalGitFixture(base)
			task.Workspace = filepath.Join(t.TempDir(), "runs", task.RunID, "workspace")
			inv := task.Invocation
			inv.Executor.Model, inv.Executor.Effort = "gpt-6.2-sol", "medium"
			inv.GateResultPath, inv.OutputFiles = desktopGate, []string{"check.txt", desktopGate}
			inv.GitUserName, inv.GitUserEmail = "Fixture Owner", "owner@example.invalid"
			if mode == "moved" {
				inv.Repository.LocalGit.BaseCommit = strings.Repeat("a", 40)
			} else if mode == "unconfigured owner" {
				inv.Repository.LocalGit.OwnerUserID = 8
			}
			d := desktopExecutor{
				cli:          desktopTestCLI(t, "local-git"),
				checkSession: func() error { return nil },
				codexReady:   func() bool { return true },
				checkout: func(context.Context, string, *domain.RunnerInvocation, ...bool) error {
					t.Fatal("local Git used the remote checkout")
					return errors.New("unexpected fallback")
				},
				localGitSource: func(selection domain.RunnerLocalGitSnapshot) (string, error) {
					return readDesktopLocalGitSource(config, selection)
				},
			}
			result, err := d.execute(t.Context(), task, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, launchErr := os.Stat(filepath.Join(task.Workspace, "child.started"))
			if mode == "match" {
				if result.Status != domain.RunnerTaskSuccess || launchErr != nil || result.Outputs == nil ||
					!slices.Equal(result.Outputs.FreshOutputFiles, []string{"check.txt"}) || result.Outputs.Files[desktopGate] == "" {
					t.Fatalf("desktop result %#v, launch marker: %v", result, launchErr)
				}
				copy := filepath.Join(task.Workspace, "sample")
				if git(copy, "rev-parse", "HEAD") != base || git(copy, "remote") != "" ||
					git(copy, "config", "--local", "user.email") != inv.GitUserEmail {
					t.Fatal("independent checkout did not preserve baseline and local identity")
				}
			} else {
				want := "local Git baseline differs from the frozen commit"
				if mode == "unconfigured owner" {
					want = "local Git source is not configured for the repository owner"
				}
				if result.Status != domain.RunnerTaskFailed || !strings.Contains(result.Error, want) ||
					!os.IsNotExist(launchErr) || strings.Contains(result.Error, source) {
					t.Fatalf("invalid selection was not rejected before CLI start: %#v, %v", result, launchErr)
				}
			}
		})
	}
	if git(source, "rev-parse", "HEAD") != base || git(source, "status", "--porcelain") != "" {
		t.Fatal("desktop execution changed the source repository")
	}
}

func TestDesktopLocalGitReusesRunCheckout(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := gitwork.C(gitwork.WithLocalGitCheckoutCommands(t.Context()), dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(source, "init", "--initial-branch=main", "--template=")
	write(filepath.Join(source, "version.txt"), "base\n")
	git(source, "add", "version.txt")
	git(source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Baseline")
	base := git(source, "rev-parse", "HEAD")
	task := desktopLocalGitFixture(base)
	task.Workspace = filepath.Join(root, "runs", task.RunID, "workspace")
	task.Invocation.GitUserName = "Fixture"
	task.Invocation.GitUserEmail = "fixture@example.invalid"
	if err := os.MkdirAll(task.Workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	d := desktopExecutor{localGitSource: func(domain.RunnerLocalGitSnapshot) (string, error) { return source, nil }}
	checkout := func(task domain.RunnerTask) error {
		checked, err := ProjectDesktopCodexTask(task)
		if err != nil {
			return err
		}
		return d.checkoutLocalGit(t.Context(), checked.Workspace, checked.Invocation)
	}
	if err := checkout(task); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(task.Workspace, "sample")
	workBranch := task.Invocation.Repository.WorkBranch
	commit := func(value string) string {
		write(filepath.Join(target, "version.txt"), value+"\n")
		git(target, "add", "version.txt")
		git(target, "commit", "-m", value)
		return git(target, "rev-parse", "HEAD")
	}
	advance := func(next string) {
		task.NodeID, task.Invocation.NodeID = next, next
	}
	verifyHead := func(want string) {
		t.Helper()
		if got := git(target, "rev-parse", "HEAD"); got != want {
			t.Fatalf("HEAD moved from %s to %s", want, got)
		}
	}
	candidate := commit("candidate")
	advance("review")
	if err := checkout(task); err != nil {
		t.Fatalf("review could not reuse the candidate: %v", err)
	}
	verifyHead(candidate)
	repair := commit("repair")
	advance("verify")
	sentinel := filepath.Join(target, "untracked.txt")
	write(sentinel, "keep\n")
	if err := checkout(task); err != nil {
		t.Fatalf("verification could not reuse the repair: %v", err)
	}
	verifyHead(repair)
	if git(target, "rev-list", "--count", base+"..HEAD") != "2" {
		t.Fatal("candidate and repair history was not retained")
	}
	if content, err := os.ReadFile(sentinel); err != nil || string(content) != "keep\n" {
		t.Fatal("untracked work was changed during reuse", err)
	}
	assertRejected := func(t *testing.T, task domain.RunnerTask, message string) {
		t.Helper()
		if err := checkout(task); err == nil || !strings.Contains(err.Error(), message) {
			t.Fatalf("expected %q, got %v", message, err)
		}
		verifyHead(repair)
	}
	t.Run("different frozen owner", func(t *testing.T) {
		task.Invocation.Repository.LocalGit.OwnerUserID++
		defer func() { task.Invocation.Repository.LocalGit.OwnerUserID-- }()
		assertRejected(t, task, "does not match this Run")
	})
	t.Run("different registered source", func(t *testing.T) {
		resolve := d.localGitSource
		d.localGitSource = func(domain.RunnerLocalGitSnapshot) (string, error) {
			return filepath.Join(root, "other-source"), nil
		}
		defer func() { d.localGitSource = resolve }()
		assertRejected(t, task, "does not match this Run")
	})
	t.Run("different checked-out branch", func(t *testing.T) {
		git(target, "branch", "-m", "other-branch")
		defer git(target, "branch", "-m", workBranch)
		assertRejected(t, task, "not on the expected work branch")
	})
	t.Run("different run", func(t *testing.T) {
		other := task
		inv := *task.Invocation
		other.Invocation = &inv
		other.RunID, inv.RunID = "other-run", "other-run"
		other.Workspace = filepath.Join(root, "runs", other.RunID, "workspace")
		originalRun, otherRun := filepath.Dir(task.Workspace), filepath.Dir(other.Workspace)
		if err := os.Rename(originalRun, otherRun); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Rename(otherRun, originalRun); err != nil {
				t.Fatal(err)
			}
			verifyHead(repair)
		}()
		if err := checkout(other); err == nil || !strings.Contains(err.Error(), "does not match this Run") {
			t.Fatalf("replacement Run accepted an existing checkout and receipt: %v", err)
		}
	})
	t.Run("unrelated populated directory", func(t *testing.T) {
		other := task
		other.Workspace = filepath.Join(t.TempDir(), "runs", task.RunID, "workspace")
		dir := filepath.Join(other.Workspace, "sample")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unrelated := filepath.Join(dir, "unrelated.txt")
		write(unrelated, "unrelated\n")
		assertRejected(t, other, "checkout directory must be empty")
		if content, err := os.ReadFile(unrelated); err != nil || string(content) != "unrelated\n" {
			t.Fatal("unrelated directory contents were changed", err)
		}
	})
	if git(source, "rev-parse", "HEAD") != base || git(source, "status", "--porcelain") != "" {
		t.Fatal("desktop reuse changed the source repository")
	}
}
