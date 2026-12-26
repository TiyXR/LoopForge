package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/filelock"
	"agentflow/internal/gitwork"
)

var (
	errWindowsCheckout       = errors.New("Windows 机主绑定、任务分支、基线或工作区状态不一致")
	errWindowsCheckoutChange = errors.New("Windows 工作区修改或提交核对失败，请在原分支核查本次尝试")
)

const windowsCheckoutFile = "windows-checkout.json"

// The owner file and all absolute paths stay on the machine. The existing
// checkout never becomes a runner workspace or a target for run cleanup.
type windowsCheckoutBinding struct {
	ProjectID     string   `json:"projectId"`
	Repository    string   `json:"repository"`
	Root          string   `json:"root"`
	TaskBranch    string   `json:"taskBranch"`
	BaselineSHA   string   `json:"baselineSha"`
	Service       string   `json:"service"`
	AllowedFiles  []string `json:"allowedFiles"`
	PythonBinary  string   `json:"pythonBinary"`
	TestEntry     string   `json:"testEntry"`
	Configuration string   `json:"configuration"`
}

type windowsCheckout struct {
	ServicePath, PythonBinary, TestEntry string
	HeadSHA, Configuration, Diff         string
	WritablePaths                        []string

	owner                           windowsCheckoutBinding
	base, ownerHash, taskID, design string
	role                            domain.WindowsCodexRole
	allowed                         []string
	lock                            *os.File
	rootInfo                        os.FileInfo
	runGit                          func(context.Context, string, ...string) ([]byte, error)
}

func openWindowsCheckout(ctx context.Context, base string, task domain.RunnerTask) (*windowsCheckout, error) {
	c := &windowsCheckout{runGit: gitwork.RunOfflineWorkspaceGit}
	if err := c.open(ctx, base, task); err != nil {
		return nil, err
	}
	return c, nil
}

// Runner accounts and path aliases can point at the same checkout. Anchor
// the lock in its Git metadata, outside the work tree and the disposable run.
func (c *windowsCheckout) acquire(ctx context.Context) error {
	info, err := os.Stat(c.owner.Root)
	if err != nil || !info.IsDir() {
		return errWindowsCheckout
	}
	dir, err := c.git(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil || !filepath.IsAbs(dir) {
		return errWindowsCheckout
	}
	if metadata, err := os.Stat(dir); err != nil || !metadata.IsDir() {
		return errWindowsCheckout
	}
	mode := filelock.TryShared
	if c.role.Key == "development" {
		mode = filelock.TryExclusive
	}
	c.rootInfo = info
	c.lock, err = (&Manager{root: filepath.Join(dir, "tiyloop")}).acquireWorkspaceLock(ctx, "checkout", mode)
	return err
}

func (c *windowsCheckout) close() error {
	if c == nil {
		return nil
	}
	lock := c.lock
	c.lock = nil
	return unlockFile(lock)
}

func (c *windowsCheckout) open(ctx context.Context, base string, task domain.RunnerTask) error {
	inv := task.Invocation
	if inv == nil || inv.WindowsCodex == nil || inv.WindowsRole == nil || inv.WindowsRole.Check(task) != nil ||
		!filepath.IsAbs(base) || task.Workspace != domain.WindowsRoleWorkspace(task.RunID, task.NodeID, inv.NodeAttempt) {
		return errWindowsCheckout
	}
	b, err := domain.ParseWindowsDesignBrief(task.Prompt)
	if err != nil {
		return errWindowsCheckout
	}
	cfg, s := &c.owner, inv.WindowsCodex
	raw, err := readWorkspaceFile(base, filepath.Join(base, windowsCheckoutFile))
	if err != nil || json.Unmarshal(raw, cfg) != nil || cfg.ProjectID != s.ProjectID ||
		cfg.Repository != b.Repository || s.RepositoryID != b.Repository ||
		cfg.TaskBranch != b.TaskBranch || s.TaskBranch != b.TaskBranch ||
		cfg.BaselineSHA != b.BaselineSHA || s.BaselineSHA != b.BaselineSHA ||
		cfg.Service != b.Service || s.Service != b.Service || cfg.Configuration != b.Configuration ||
		!filepath.IsAbs(cfg.Root) || !filepath.IsAbs(cfg.PythonBinary) || cfg.AllowedFiles == nil ||
		!domain.SafeWorkspaceRelPath(cfg.Service) || domain.ValidateRelativeFilePath(cfg.Service) != nil ||
		!filepath.IsLocal(filepath.FromSlash(cfg.Service)) {
		return errWindowsCheckout
	}
	if info, err := os.Stat(cfg.PythonBinary); err != nil || !info.Mode().IsRegular() {
		return errWindowsCheckout
	}
	c.base, c.ownerHash = base, WorkspaceContentSHA(string(raw))
	c.role, c.taskID, c.HeadSHA = *inv.WindowsRole, task.ID, inv.WindowsCandidateSHA
	c.ServicePath = filepath.Join(cfg.Root, filepath.FromSlash(cfg.Service))
	c.TestEntry = filepath.Join(cfg.Root, filepath.FromSlash(cfg.TestEntry))
	c.PythonBinary, c.Configuration = cfg.PythonBinary, cfg.Configuration

	for _, file := range b.AllowedFiles {
		if !slices.Contains(cfg.AllowedFiles, file) || strings.EqualFold(file, cfg.TestEntry) {
			return errWindowsCheckout
		}
	}
	c.allowed = b.AllowedFiles
	switch c.role.Key {
	case "requirements", "design":
		if c.HeadSHA != cfg.BaselineSHA {
			return errWindowsCheckout
		}
	case "development", "review", "test":
		if !c.designScope(task) {
			return errWindowsCheckout
		}
	default:
		return errWindowsCheckout
	}
	if err := c.acquire(ctx); err != nil {
		return errWindowsCheckout
	}
	if ctx.Err() != nil || !c.state(ctx, c.HeadSHA, "", nil) || !c.tracked(ctx) ||
		c.HeadSHA != cfg.BaselineSHA && !c.reviewDiff(ctx) {
		_ = c.close()
		return errWindowsCheckout
	}
	return nil
}

// The published brief bounds the design. Verify the actual downloaded
// artifact before exposing files to the model or computing the review diff.
func (c *windowsCheckout) designScope(task domain.RunnerTask) bool {
	var design struct {
		Decision     string
		AllowedFiles []string
	}
	for _, input := range task.Invocation.Inputs {
		if !strings.HasSuffix(input.Path, "/design.json") {
			continue
		}
		if c.design != "" || input.ArtifactID == "" || !domain.SafeWorkspaceRelPath(input.Path) || !strings.HasPrefix(input.Path, ".agentflow/inputs/") {
			return false
		}
		raw, err := readWorkspaceFile(c.base, filepath.Join(c.base, filepath.FromSlash(task.Workspace), filepath.FromSlash(input.Path)))
		if err != nil || WorkspaceContentSHA(string(raw)) != input.SHA256 || json.Unmarshal(raw, &design) != nil {
			return false
		}
		c.design = string(raw)
	}
	if design.Decision != "implement" {
		return c.role.Key != "development" && c.HeadSHA == c.owner.BaselineSHA &&
			(design.Decision == "reuse" || design.Decision == "configure") && len(design.AllowedFiles) == 0 &&
			(design.Decision == "configure") == (c.Configuration != "")
	}
	if len(design.AllowedFiles) == 0 || c.role.Key != "development" && c.HeadSHA == c.owner.BaselineSHA {
		return false
	}
	for _, f := range design.AllowedFiles {
		if !slices.Contains(c.allowed, f) {
			return false
		}
		if c.role.Key == "development" {
			c.WritablePaths = append(c.WritablePaths, filepath.Join(c.owner.Root, filepath.FromSlash(f)))
		}
	}
	c.allowed = design.AllowedFiles
	return true
}

// The caller has checked the Gate and completed process and login cleanup.
// Retire this attempt even if Git returns an error after moving the branch.
func (c *windowsCheckout) Finish(ctx context.Context, task domain.RunnerTask, out *domain.RunnerTaskOutputs) error {
	inv := task.Invocation
	if out == nil || out.WindowsCandidate != nil || c.taskID == "" || task.ID != c.taskID || inv == nil ||
		inv.WindowsRole == nil || *inv.WindowsRole != c.role || c.role.Check(task) != nil || inv.WindowsCandidateSHA != c.HeadSHA {
		return errWindowsCheckout
	}
	c.taskID = ""
	if c.role.Key != "development" {
		if !c.state(ctx, c.HeadSHA, "", nil) {
			return errWindowsCheckoutChange
		}
		return nil
	}
	raw := out.Files["change.json"]
	files, err := domain.CheckWindowsChange(task, raw, c.design)
	if err != nil || !c.tracked(ctx) {
		return errWindowsCheckoutChange
	}
	candidate, err := c.commit(ctx, files)
	if err != nil {
		return err
	}
	candidate.TaskID, candidate.ArtifactSHA256 = task.ID, WorkspaceContentSHA(raw)
	out.WindowsCandidate = candidate
	c.HeadSHA = candidate.SHA
	return nil
}
