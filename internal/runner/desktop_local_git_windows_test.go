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
