package runtime

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

func (c *windowsCheckout) git(ctx context.Context, args ...string) (string, error) {
	raw, err := c.runGit(ctx, c.owner.Root, args...)
	if err != nil || ctx.Err() != nil {
		return "", errWindowsCheckoutChange
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}

// Recheck the owner selection and the entire checkout at each transition.
// Route RequireOnWorkBranch's operation checks through the same offline Git.
func (c *windowsCheckout) state(ctx context.Context, head, xy string, files []string) bool {
	cfg := c.owner
	if info, err := os.Stat(cfg.Root); err != nil || c.lock == nil || !os.SameFile(c.rootInfo, info) {
		return false
	}
	raw, err := readWorkspaceFile(c.base, filepath.Join(c.base, windowsCheckoutFile))
	if err != nil || WorkspaceContentSHA(string(raw)) != c.ownerHash {
		return false
	}
	root, err := c.git(ctx, "rev-parse", "--show-toplevel")
	if err != nil || !strings.EqualFold(filepath.Clean(root), filepath.Clean(cfg.Root)) {
		return false
	}
	local := gitwork.WithWorkspaceExecutor(ctx, func(ctx context.Context, _ string, cmd gitwork.WorkspaceCommand) (string, error) {
		return c.git(ctx, cmd.Args...)
	})
	if gitwork.RequireOnWorkBranch(local, cfg.Root, cfg.TaskBranch) != nil {
		return false
	}
	actual, err := c.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || len(head) != 40 || actual != head {
		return false
	}
	// Override the offline helper's default of ignoring dirty submodules.
	status, err := c.git(ctx, "status", "--porcelain=v1", "--ignore-submodules=none", "--untracked-files=all", "--no-renames", "-z")
	paths, ok := windowsGitPaths(status, xy)
	return err == nil && ok && slices.Equal(paths, files)
}

// Both porcelain v1 and --name-status -z preserve filenames byte-for-byte.
// Reject the entire result on any unexpected index or worktree status.
func windowsGitPaths(raw, prefix string) ([]string, bool) {
	var files []string
	for raw != "" {
		rest, match := strings.CutPrefix(raw, prefix)
		file, tail, terminated := strings.Cut(rest, "\x00")
		if prefix == "" || !match || !terminated || file == "" {
			return nil, false
		}
		files, raw = append(files, file), tail
	}
	slices.Sort(files)
	return files, true
}

// MXC receives existing regular files. Match exact index names, stage zero
// and the normal H tag, excluding skip-worktree and assume-unchanged entries.
func (c *windowsCheckout) tracked(ctx context.Context) bool {
	files := append(slices.Clone(c.allowed), c.owner.TestEntry)
	root, err := os.OpenRoot(c.owner.Root)
	if err != nil {
		return false
	}
	defer root.Close()
	for _, f := range files {
		rel := filepath.FromSlash(f)
		if !strings.HasPrefix(f, c.owner.Service+"/") || !domain.SafeWorkspaceRelPath(f) ||
			domain.ValidateRelativeFilePath(f) != nil || !filepath.IsLocal(rel) ||
			gitwork.Excluded(f) || rejectWorkspaceSymlinks(root, rel) != nil {
			return false
		}
		if info, err := root.Lstat(rel); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	args := []string{"--literal-pathspecs", "ls-files", "--error-unmatch", "--stage", "-v", "-z", "--"}
	raw, err := c.git(ctx, append(args, files...)...)
	if err != nil {
		return false
	}
	var found []string
	for raw != "" {
		entry, rest, ok := strings.Cut(raw, "\x00")
		meta, file, split := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || !split || len(fields) != 4 || fields[0] != "H" || fields[1] != "100644" && fields[1] != "100755" || fields[3] != "0" {
			return false
		}
		found, raw = append(found, file), rest
	}
	slices.Sort(found)
	slices.Sort(files)
	return slices.Equal(found, files)
}

func (c *windowsCheckout) modified(ctx context.Context, from, to string) ([]string, bool) {
	raw, err := c.git(ctx, "diff", "--no-renames", "--ignore-submodules=none", "--name-status", "-z", from, to, "--")
	if err != nil {
		return nil, false
	}
	return windowsGitPaths(raw, "M\x00")
}

func (c *windowsCheckout) reviewDiff(ctx context.Context) bool {
	base := c.owner.BaselineSHA
	if _, err := c.git(ctx, "merge-base", "--is-ancestor", base, c.HeadSHA); err != nil {
		return false
	}
	files, ok := c.modified(ctx, base, c.HeadSHA)
	if !ok || len(files) == 0 {
		return false
	}
	for _, f := range files {
		if !slices.Contains(c.allowed, f) {
			return false
		}
	}
	raw, err := c.runGit(ctx, c.owner.Root, "diff", "--no-color", "--no-renames", "--ignore-submodules=none", base, c.HeadSHA, "--")
	if err != nil || len(raw) == 0 || len(raw) > domain.MaxInlineRunnerArtifactBytes || !utf8.Valid(raw) {
		return false
	}
	c.Diff = string(raw)
	return true
}

// The runner holds the sole writer lease through this operation. Never
// retry, unstage or reset on error, even if commit already succeeded.
func (c *windowsCheckout) commit(ctx context.Context, files []string) (*domain.WindowsCandidate, error) {
	for _, key := range []string{"user.name", "user.email"} {
		if value, err := c.git(ctx, "config", "--local", "--get", key); err != nil || strings.TrimSpace(value) == "" {
			return nil, errWindowsCheckoutChange
		}
	}
	files = slices.Sorted(slices.Values(files))
	if len(files) == 0 || !c.state(ctx, c.HeadSHA, " M ", files) {
		return nil, errWindowsCheckoutChange
	}
	args := []string{"--literal-pathspecs", "add", "--"}
	if _, err := c.git(ctx, append(args, files...)...); err != nil {
		return nil, err
	}
	if _, err := c.git(ctx, "diff", "--cached", "--check", "--ignore-submodules=none"); err != nil {
		return nil, err
	}
	tree, err := c.git(ctx, "write-tree")
	if _, decodeErr := hex.DecodeString(tree); err != nil || len(tree) != 40 || decodeErr != nil {
		return nil, errWindowsCheckoutChange
	}
	actual, ok := c.modified(ctx, c.HeadSHA, tree)
	if !ok || !slices.Equal(files, actual) || !c.state(ctx, c.HeadSHA, "M  ", files) {
		return nil, errWindowsCheckoutChange
	}
	// Supplying paths to commit would re-read the worktree. Commit exactly
	// the checked index with the repository's own configured identity.
	if _, err := c.git(ctx, "commit", "--quiet", "-m", "feat: update "+c.owner.Service); err != nil {
		return nil, err
	}
	raw, err := c.git(ctx, "show", "-s", "--no-show-signature", "--no-notes", "--format=%H%x00%T%x00%P", "HEAD", "--")
	parts := strings.Split(raw, "\x00")
	if err != nil || len(parts) != 3 || parts[0] == c.HeadSHA || parts[1] != tree || parts[2] != c.HeadSHA || !c.state(ctx, parts[0], "", nil) {
		return nil, errWindowsCheckoutChange
	}
	return &domain.WindowsCandidate{Branch: c.owner.TaskBranch, BaselineSHA: c.owner.BaselineSHA,
		ParentSHA: c.HeadSHA, SHA: parts[0], TreeSHA: tree, Files: actual}, nil
}
