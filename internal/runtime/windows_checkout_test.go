package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
)

const (
	checkoutBase   = "1111111111111111111111111111111111111111"
	checkoutTree   = "2222222222222222222222222222222222222222"
	checkoutNext   = "3333333333333333333333333333333333333333"
	checkoutFile   = "suite/service/[测] reader.py"
	checkoutGoal   = `"requirementId":"R","revision":1,"service":"suite/service","repository":"repo","baselineSha":"` + checkoutBase + `","ruleVersion":"` + roleRuleSource + `","acceptanceIds":["A"]`
	checkoutDesign = `{"decision":"implement","allowedFiles":["` + checkoutFile + `"],"dependencies":[],"removeDependencies":[]}`
	checkoutChange = `{` + checkoutGoal + `,"role":"development","roleVersion":7,"summary":"done","candidateSha":null,"files":["` + checkoutFile + `"],"dependencies":[],"removeDependencies":[],"removals":[],"localTests":["test, exit 0"],"risks":[],"openIssues":[]}`
)

// Supply Git wire formats without creating a repository or running a process.
// The brief, downloaded input, file checks and candidate are real.
type checkoutFixture struct {
	t     *testing.T
	owner windowsCheckoutBinding
	task  domain.RunnerTask
	c     windowsCheckout

	base, root, branch, head string
	status, modified, mode   string
	parent, tree, fail       string
	writes                   []string
}

func newCheckoutFixture(t *testing.T, role, artifact, head string) *checkoutFixture {
	t.Helper()
	base := t.TempDir()
	f := &checkoutFixture{t: t, base: base, root: filepath.Join(base, "files"), branch: "codex/test", head: head,
		modified: "M\x00" + checkoutFile + "\x00", mode: "H 100644", tree: checkoutTree, parent: checkoutBase}
	f.c.runGit = f.run
	f.owner = windowsCheckoutBinding{ProjectID: "project", Repository: "repo", Root: f.root, TaskBranch: f.branch,
		BaselineSHA: checkoutBase, Service: "suite/service", AllowedFiles: []string{checkoutFile, "suite/service/other.py"},
		TestEntry: "suite/service/test.py", PythonBinary: filepath.Join(base, "python.exe")}
	design := checkoutDesign
	if role == "review" && head == checkoutBase {
		f.owner.AllowedFiles = []string{}
		design = `{"decision":"reuse","allowedFiles":[]}`
	}
	if role == "test" && head == checkoutBase {
		f.owner.AllowedFiles = []string{}
		f.owner.Configuration = "format=x"
		design = `{"decision":"configure","allowedFiles":[]}`
	}
	allowed, err := json.Marshal(f.owner.AllowedFiles)
	if err != nil {
		t.Fatal(err)
	}
	brief := `{` + checkoutGoal + `,"ruleId":"rule-18","ruleSha256":"` + WorkspaceContentSHA("common") + `","taskBranch":"codex/test","configuration":"` + f.owner.Configuration + `","goal":"read","allowedFiles":` + string(allowed) + `,"dependencies":[],"removeDependencies":[]}`
	task, binding := windowsRoleFixture(t, role, artifact, brief)
	inv := task.Invocation
	inv.NodeAttempt, inv.WindowsCandidateSHA = 1, head
	task.Workspace = domain.WindowsRoleWorkspace(task.RunID, task.NodeID, 1)
	s := inv.WindowsCodex
	s.RepositoryID, s.TaskBranch, s.Service, s.BaselineSHA = "repo", f.branch, f.owner.Service, checkoutBase
	if role != "requirements" && role != "design" {
		in := domain.RunnerInputFile{Path: ".agentflow/inputs/a/design.json", ArtifactID: "design", SHA256: WorkspaceContentSHA(design)}
		inv.Inputs = []domain.RunnerInputFile{in}
		f.write(filepath.Join(base, task.Workspace, in.Path), design)
	}
	binding, err = domain.FreezeWindowsCodexRole(task, role, roleRuleSource, binding.Schema)
	if err != nil {
		t.Fatal(err)
	}
	inv.WindowsRole = &binding
	task.Result = "done"
	f.task = task
	f.write(f.owner.PythonBinary, "test file only")
	for _, file := range append(slices.Clone(f.owner.AllowedFiles), f.owner.TestEntry) {
		f.write(filepath.Join(f.root, file), "sample")
	}
	return f
}

func (f *checkoutFixture) write(name, raw string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(raw), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *checkoutFixture) open() error {
	raw, err := json.Marshal(f.owner)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(filepath.Join(f.base, windowsCheckoutFile), string(raw))
	f.t.Cleanup(func() { _ = f.c.close() })
	return f.c.open(f.t.Context(), f.base, f.task)
}

func TestWindowsCheckoutParallelReadersAndExclusiveDevelopment(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	acquire := func(path, role string, blocked bool) *windowsCheckout {
		t.Helper()
		c := &windowsCheckout{owner: windowsCheckoutBinding{Root: path}, role: domain.WindowsCodexRole{Key: role},
			runGit: func(_ context.Context, root string, args ...string) ([]byte, error) {
				if !slices.Equal(args, []string{"rev-parse", "--absolute-git-dir"}) {
					t.Fatalf("unexpected Git operation %v", args)
				}
				return []byte(root), nil
			}}
		t.Cleanup(func() { _ = c.close() })
		timeout := 3 * time.Second
		if blocked {
			timeout = 100 * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		err := c.acquire(ctx)
		if blocked && !errors.Is(err, context.DeadlineExceeded) || !blocked && err != nil {
			t.Fatalf("%s blocked=%t: %v", role, blocked, err)
		}
		return c
	}
	first := acquire(root, "requirements", false)
	second := acquire(root, "test", false)
	acquire(root, "development", true)
	acquire(other, "development", false)
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	acquire(root, "development", true)
	if err := second.close(); err != nil {
		t.Fatal(err)
	}
	writer := acquire(root, "development", false)
	acquire(root, "review", true)
	acquire(root, "development", true)
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}
	acquire(root, "design", false)
}

func (f *checkoutFixture) run(ctx context.Context, root string, args ...string) ([]byte, error) {
	f.t.Helper()
	if root != f.owner.Root || ctx.Err() != nil {
		f.t.Fatal("wrong checkout or canceled task")
	}
	if f.fail == args[0] {
		return nil, errors.New("private Git diagnostic")
	}
	var raw string
	switch args[0] {
	case "rev-parse":
		if args[1] == "--absolute-git-dir" {
			raw = f.base
		} else if args[1] == "--show-toplevel" {
			raw = filepath.ToSlash(f.root)
		} else {
			raw = f.head
		}
	case "branch":
		raw = f.branch
	case "status":
		if !slices.Contains(args, "--ignore-submodules=none") || !slices.Contains(args, "-z") {
			f.t.Fatal(args)
		}
		raw = f.status
	case "config":
		if args[1] != "--local" || args[2] != "--get" {
			f.t.Fatal(args)
		}
		raw = "configured"
	case "--literal-pathspecs":
		switch args[1] {
		case "ls-files":
			for _, file := range args[slices.Index(args, "--")+1:] {
				raw += f.mode + " " + checkoutBase + " 0\t" + file + "\x00"
			}
		case "add":
			if !slices.Equal(args[2:], []string{"--", checkoutFile}) {
				f.t.Fatal(args)
			}
			f.status = "M  " + checkoutFile + "\x00"
			f.writes = append(f.writes, "add")
		default:
			f.t.Fatal(args)
		}
	case "diff":
		switch args[1] {
		case "--cached":
			if args[2] != "--check" {
				f.t.Fatal(args)
			}
			f.writes = append(f.writes, "check")
		case "--no-renames":
			raw = f.modified
		case "--no-color":
			raw = "verified patch\n"
		default:
			f.t.Fatal(args)
		}
	case "merge-base":
		if !slices.Equal(args[1:], []string{"--is-ancestor", checkoutBase, f.head}) {
			f.t.Fatal(args)
		}
	case "write-tree":
		f.writes = append(f.writes, "tree")
		raw = checkoutTree
	case "commit":
		if len(args) != 4 || args[1] != "--quiet" || args[2] != "-m" {
			f.t.Fatal(args)
		}
		f.writes = append(f.writes, "commit")
		f.head, f.status = checkoutNext, ""
	case "show":
		raw = f.head + "\x00" + f.tree + "\x00" + f.parent
	default:
		f.t.Fatal("unexpected Git action", args)
	}
	return []byte(raw), nil
}

func TestWindowsCodexCheckoutScopesAndSubmission(t *testing.T) {
	f := newCheckoutFixture(t, "development", "change", checkoutBase)
	if err := f.open(); err != nil {
		t.Fatal(err)
	}
	if f.c.ServicePath != filepath.Join(f.root, f.owner.Service) || !slices.Equal(f.c.WritablePaths, []string{filepath.Join(f.root, checkoutFile)}) ||
		f.c.TestEntry != filepath.Join(f.root, f.owner.TestEntry) || f.c.PythonBinary != f.owner.PythonBinary {
		t.Fatal("scope changed")
	}
	f.status = " M " + checkoutFile + "\x00"
	out := &domain.RunnerTaskOutputs{Files: map[string]string{"change.json": checkoutChange}}
	if err := f.c.Finish(t.Context(), f.task, out); err != nil {
		t.Fatal(err)
	}
	got := out.WindowsCandidate
	if got == nil || got.SHA != checkoutNext || got.ParentSHA != checkoutBase || got.BaselineSHA != checkoutBase || got.Branch != f.branch ||
		got.TreeSHA != checkoutTree || got.TaskID != f.task.ID || !slices.Equal(got.Files, []string{checkoutFile}) ||
		got.ArtifactSHA256 != WorkspaceContentSHA(checkoutChange) || out.Files["change.json"] != checkoutChange ||
		!slices.Equal(f.writes, []string{"add", "check", "tree", "commit"}) {
		t.Fatal("candidate did not match checked index and immutable artifact")
	}
}

func TestWindowsCodexCheckoutReadOnly(t *testing.T) {
	for _, tc := range []struct{ role, name, head, diff string }{
		{"requirements", "requirement", checkoutBase, ""}, {"design", "design", checkoutBase, ""},
		{"review", "review", checkoutNext, "verified patch\n"}, {"test", "test-report", checkoutNext, "verified patch\n"},
		{"review", "review", checkoutBase, ""}, {"test", "test-report", checkoutBase, ""},
	} {
		t.Run(tc.role, func(t *testing.T) {
			f := newCheckoutFixture(t, tc.role, tc.name, tc.head)
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			out := new(domain.RunnerTaskOutputs)
			if len(f.c.WritablePaths) != 0 || f.c.Diff != tc.diff || f.c.HeadSHA != tc.head || f.c.Finish(t.Context(), f.task, out) != nil ||
				out.WindowsCandidate != nil || len(f.writes) != 0 {
				t.Fatal("read-only checkout changed")
			}
		})
	}
}

func TestWindowsCodexCheckoutReviewAndTestDrift(t *testing.T) {
	for _, diff := range []string{"M\x00suite/service/other.py\x00", "A\x00" + checkoutFile + "\x00", "M\x00unterminated"} {
		f := newCheckoutFixture(t, "review", "review", checkoutNext)
		f.modified = diff
		if f.open() == nil || f.c.Diff != "" || len(f.writes) > 0 {
			t.Fatal("unapproved diff reached review")
		}
	}
	f := newCheckoutFixture(t, "test", "test-report", checkoutNext)
	if err := f.open(); err != nil {
		t.Fatal(err)
	}
	f.head = checkoutBase
	if f.c.Finish(t.Context(), f.task, new(domain.RunnerTaskOutputs)) == nil || len(f.writes) > 0 {
		t.Fatal("accepted a changed checkout after testing")
	}
}

func TestWindowsCodexCheckoutRejectsBeforeExecution(t *testing.T) {
	for name, change := range map[string]func(*checkoutFixture){
		"branch":        func(f *checkoutFixture) { f.branch = "main" },
		"head":          func(f *checkoutFixture) { f.head = checkoutNext },
		"root":          func(f *checkoutFixture) { f.root = f.base },
		"staged":        func(f *checkoutFixture) { f.status = "M  " + checkoutFile + "\x00" },
		"dirty":         func(f *checkoutFixture) { f.status = " M unrelated\x00" },
		"untracked":     func(f *checkoutFixture) { f.status = "?? other.txt\x00" },
		"index-link":    func(f *checkoutFixture) { f.mode = "H 120000" },
		"skip-worktree": func(f *checkoutFixture) { f.mode = "S 100644" },
		"test-edit":     func(f *checkoutFixture) { f.owner.TestEntry = checkoutFile },
		"other-service": func(f *checkoutFixture) { f.owner.TestEntry = "suite/testing/test.py" },
		"revoked":       func(f *checkoutFixture) { f.owner.AllowedFiles = []string{} },
		"design": func(f *checkoutFixture) {
			f.write(filepath.Join(f.base, f.task.Workspace, f.task.Invocation.Inputs[0].Path), checkoutDesign+" ")
		},
		"configuration": func(f *checkoutFixture) { f.owner.Configuration = "different" },
		"git-error":     func(f *checkoutFixture) { f.fail = "status" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckoutFixture(t, "development", "change", checkoutBase)
			change(f)
			if err := f.open(); err != errWindowsCheckout || len(f.writes) != 0 {
				t.Fatal("unsafe checkout accepted or native error exposed", err)
			}
		})
	}
}

func TestWindowsCodexCheckoutStopsWithoutRecovery(t *testing.T) {
	for name, change := range map[string]func(*checkoutFixture){
		"no-change":       func(f *checkoutFixture) { f.status = "" },
		"other-change":    func(f *checkoutFixture) { f.status += " M suite/service/other.py\x00" },
		"already-staged":  func(f *checkoutFixture) { f.status = "M  " + checkoutFile + "\x00" },
		"owner-changed":   func(f *checkoutFixture) { f.write(filepath.Join(f.base, windowsCheckoutFile), "{}") },
		"check-failed":    func(f *checkoutFixture) { f.fail = "diff" },
		"tree-mismatch":   func(f *checkoutFixture) { f.tree = checkoutBase },
		"parent-mismatch": func(f *checkoutFixture) { f.parent = checkoutTree },
		"extra-file":      func(f *checkoutFixture) { f.modified += "M\x00other\x00" },
		"commit-failed":   func(f *checkoutFixture) { f.fail = "commit" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckoutFixture(t, "development", "change", checkoutBase)
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			f.status = " M " + checkoutFile + "\x00"
			change(f)
			out := &domain.RunnerTaskOutputs{Files: map[string]string{"change.json": checkoutChange}}
			if err := f.c.Finish(t.Context(), f.task, out); err != errWindowsCheckoutChange || out.WindowsCandidate != nil {
				t.Fatal("unchecked candidate reported", err)
			}
			writes := len(f.writes)
			switch name {
			case "no-change", "other-change", "already-staged", "owner-changed":
				if writes != 0 {
					t.Fatal("staged files before verifying the checkout")
				}
			case "check-failed", "extra-file", "commit-failed":
				if f.head != checkoutBase {
					t.Fatal("committed an unverified tree")
				}
			}
			if f.c.Finish(t.Context(), f.task, out) == nil || len(f.writes) != writes {
				t.Fatal("retried failed submission")
			}
		})
	}
}
