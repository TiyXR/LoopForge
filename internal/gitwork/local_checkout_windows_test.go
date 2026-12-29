package gitwork

import (
	"context"
	"crypto/sha256"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/procwatch"
)

func TestCheckoutLocalGitIndependent(t *testing.T) {
	for _, bare := range []bool{false, true} {
		name := "ordinary"
		if bare {
			name = "bare"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			source, base := localGitTestSource(t, root)
			if bare {
				bareSource := filepath.Join(root, "bare # 示例.git")
				localGitTestRun(t, root, "clone", "--no-local", "--bare", "--", source, bareSource)
				source = bareSource
			} else {
				localGitTestWrite(t, filepath.Join(source, ".git", "developer.inc"), "[user]\n\tname = Local Maintainer\n")
				localGitTestRun(t, source, "config", "--local", "include.path", "developer.inc")
				if name := localGitTestRun(t, source, "config", "user.name"); name != "Local Maintainer" {
					t.Fatalf("ordinary fixture did not read the configured include: %q", name)
				}
				localGitTestWrite(t, filepath.Join(source, "version.txt"), "uncommitted\n")
				localGitTestRun(t, source, "add", "version.txt")
				localGitTestWrite(t, filepath.Join(source, "untracked.txt"), "never fetch\n")
			}
			before := localGitTestFileDigests(t, source)
			target := localGitTestDir(t, root, "run workspace")
			// Host Git variables must not redirect source selection or checkout.
			t.Setenv("GIT_DIR", filepath.Join(root, "not-a-repository"))
			t.Setenv("GIT_ALLOW_PROTOCOL", "https")
			err := CheckoutLocalGit(t.Context(), source, target, "refs/heads/main", base, "work/version", procwatch.Options{Timeout: 30 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if remote := localGitTestRun(t, target, "remote"); remote != "" {
				t.Fatalf("source remote remaining in checkout: %q", remote)
			}
			if actual, err := os.ReadFile(BaselinePath(target)); err != nil || string(actual) != base {
				t.Fatalf("incorrect workspace baseline: %q, %v", actual, err)
			}
			if data, err := os.ReadFile(filepath.Join(target, "version.txt")); err != nil || string(data) != "1.8.2.0\n" {
				t.Fatalf("checkout did not use the frozen committed contents: %q, %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(target, "untracked.txt")); !os.IsNotExist(err) {
				t.Fatalf("untracked source content reached target: %v", err)
			}
			if !maps.Equal(before, localGitTestFileDigests(t, source)) {
				t.Fatal("Git changed the original repository during checkout")
			}
			offline := filepath.Join(root, "source unavailable")
			if err := os.Rename(source, offline); err != nil {
				t.Fatal(err)
			}
			localGitTestWrite(t, filepath.Join(target, "version.txt"), "1.8.2.1\n")
			localGitTestRun(t, target, "add", "version.txt")
			localGitTestRun(t, target, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Change only the checkout")
			if parent := localGitTestRun(t, target, "rev-parse", "HEAD^"); parent != base {
				t.Fatalf("result parent = %s, want %s", parent, base)
			}
			if got := localGitTestRun(t, target, "diff", "--name-only", base, "HEAD"); got != "version.txt" {
				t.Fatalf("unexpected changes: %q", got)
			}
			if !maps.Equal(before, localGitTestFileDigests(t, offline)) {
				t.Fatal("committing in the independent checkout changed the original repository")
			}
		})
	}
}

func TestCheckoutLocalGitFailsBeforeWorkingTree(t *testing.T) {
	root := t.TempDir()
	source, base := localGitTestSource(t, root)
	t.Run("moved branch", func(t *testing.T) {
		localGitTestWrite(t, filepath.Join(source, "version.txt"), "moved\n")
		localGitTestRun(t, source, "add", "version.txt")
		localGitTestRun(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Advance the source ref")
		target := localGitTestDir(t, root, "mismatch")
		err := CheckoutLocalGit(t.Context(), source, target, "refs/heads/main", base, "work/version", procwatch.Options{Timeout: 30 * time.Second})
		if err == nil || !strings.Contains(err.Error(), "differs from the frozen commit") {
			t.Fatalf("got %v for source drift", err)
		}
		if _, err := os.Stat(filepath.Join(target, "version.txt")); !os.IsNotExist(err) {
			t.Fatalf("worktree populated before baseline check: %v", err)
		}
		if remote := localGitTestRun(t, target, "remote"); remote != "" {
			t.Fatalf("source remote remaining after mismatch: %q", remote)
		}
	})

	for _, name := range []string{"remote path", "overlap", "non-empty destination", "external object store", "canceled"} {
		t.Run(name, func(t *testing.T) {
			origin := source
			target := localGitTestDir(t, t.TempDir(), "run")
			ctx := t.Context()
			switch name {
			case "remote path":
				origin = "https://example.invalid/unregistered.git"
			case "overlap":
				target = localGitTestDir(t, source, "run")
			case "non-empty destination":
				localGitTestWrite(t, filepath.Join(target, "retain.txt"), "retain\n")
			case "external object store":
				origin, _ = localGitTestSource(t, t.TempDir())
				localGitTestWrite(t, filepath.Join(origin, ".git", "objects", "info", "alternates"), "../elsewhere\n")
			case "canceled":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			err := CheckoutLocalGit(ctx, origin, target, "refs/heads/main", base, "work/version", procwatch.Options{Timeout: 30 * time.Second})
			if err == nil {
				t.Fatal("checkout succeeded with disallowed inputs")
			}
			if _, err := os.Stat(filepath.Join(target, ".git")); !os.IsNotExist(err) {
				t.Fatalf("destination mutated on preflight rejection: %v", err)
			}
		})
	}
}

func localGitTestSource(t *testing.T, root string) (string, string) {
	t.Helper()
	source := localGitTestDir(t, root, "source # 示例")
	localGitTestRun(t, source, "init", "--initial-branch=main", "--template=")
	localGitTestWrite(t, filepath.Join(source, "version.txt"), "1.8.2.0\n")
	localGitTestRun(t, source, "add", "version.txt")
	localGitTestRun(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Fixture baseline")
	return source, localGitTestRun(t, source, "rev-parse", "HEAD")
}

func localGitTestRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := localCheckoutGitCommand(t.Context(), dir, "file", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func localGitTestDir(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func localGitTestWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func localGitTestFileDigests(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	result := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		result[relative] = sha256.Sum256(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
