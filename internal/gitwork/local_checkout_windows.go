package gitwork

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"agentflow/internal/procwatch"
	"golang.org/x/sys/windows"
)

// CheckoutLocalGit prepares a fresh checkout from a source resolved by the
// caller's machine-local registration. Neither path comes from a task claim.
func CheckoutLocalGit(ctx context.Context, source, destination, baseRef, baseCommit, workBranch string, watch procwatch.Options) error {
	return procwatch.WithinTimeout(ctx, watch, func(ctx context.Context) error {
		return checkoutLocalGit(ctx, source, destination, baseRef, baseCommit, workBranch, watch)
	})
}

func checkoutLocalGit(ctx context.Context, source, destination, baseRef, baseCommit, workBranch string, watch procwatch.Options) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	baseBranch, isBranch := strings.CutPrefix(baseRef, "refs/heads/")
	if !isBranch || !isObjectID(baseCommit) || baseBranch == "" || workBranch == "" ||
		strings.HasPrefix(baseBranch, "-") || strings.HasPrefix(workBranch, "-") || baseBranch == workBranch {
		return errors.New("invalid local Git baseline or work branch")
	}
	source, err := inspectLocalGitSource(ctx, source)
	if err != nil {
		return err
	}
	destination, err = fixedGitDirectory(destination)
	if err != nil || localGitPathWithin(source, destination) || localGitPathWithin(destination, source) {
		return errors.New("invalid local Git checkout directory")
	}
	if err := requireEmptyCloneDirectory(destination); err != nil {
		return errors.New("local Git checkout directory must be empty")
	}

	remote := (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(source)}).String()
	watch.Stage = "clone"
	watch.Label = "clone registered local Git repository"
	watch.Redact = func(string) string { return "Git progress" }
	watch.OnLine = nil
	args := (CloneOptions{SingleBranch: true}).command(true, "--no-checkout", "--no-tags", "--reject-shallow",
		"--no-recurse-submodules", "--template=", "--branch", baseBranch, "--", remote, ".")
	_, err = procwatch.Run(ctx, func(ctx context.Context) *exec.Cmd {
		return localCheckoutGitCommand(ctx, destination, "file", args...)
	}, watch)
	if err != nil {
		return fmt.Errorf("clone registered local Git repository: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	actual, resolveErr := runLocalGit(ctx, destination, "rev-parse", "--verify", "--end-of-options", "refs/remotes/origin/"+baseBranch+"^{commit}")
	// Remove the source before writing the working tree or preparing the CLI.
	if _, err := runLocalGit(ctx, destination, "remote", "remove", "origin"); err != nil {
		return errors.New("remove local Git checkout source remote")
	}
	if resolveErr != nil || actual != baseCommit {
		return errors.New("local Git baseline differs from the frozen commit")
	}
	if _, err := runLocalGit(ctx, destination, "checkout", "--no-track", "-b", workBranch, baseCommit); err != nil {
		return errors.New("create independent local Git work branch")
	}
	if err := RecordBaselineContext(WithLocalGitCheckoutCommands(ctx), destination, baseBranch); err != nil {
		return errors.New("record local Git baseline")
	}
	return ctx.Err()
}

func inspectLocalGitSource(ctx context.Context, path string) (string, error) {
	source, err := fixedGitDirectory(path)
	if err != nil {
		return "", errors.New("registered local Git source is not a fixed-volume directory")
	}
	metadata := filepath.Join(source, ".git")
	if _, err := os.Lstat(metadata); errors.Is(err, os.ErrNotExist) {
		metadata = source
	} else if err != nil {
		return "", errors.New("registered local Git metadata is unavailable")
	}
	if err := checkLocalGitMetadata(metadata); err != nil {
		return "", err
	}
	result, err := runLocalGit(ctx, source, "rev-parse", "--absolute-git-dir")
	if err != nil || !strings.EqualFold(filepath.Clean(result), metadata) {
		return "", errors.New("registered source is not a self-contained local Git repository")
	}
	return source, nil
}

func checkLocalGitMetadata(metadata string) error {
	for _, name := range []string{"", "objects"} {
		if _, err := fixedGitDirectory(filepath.Join(metadata, name)); err != nil {
			return errors.New("local Git metadata must be in ordinary directories")
		}
	}
	for _, name := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates"} {
		if _, err := os.Lstat(filepath.Join(metadata, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("local Git metadata refers to an external or incomplete object store")
		}
	}
	return nil
}

// InspectLocalGitCheckout verifies that the existing independent checkout
// still carries the frozen baseline. HEAD may have advanced on the work branch.
func InspectLocalGitCheckout(ctx context.Context, destination, baseCommit, workBranch string) (string, error) {
	var worktreeID, metadataID windows.ByHandleFileInformation
	worktree, err := fixedGitDirectoryInfo(destination, &worktreeID)
	if err != nil {
		return "", errors.New("local Git worktree is unavailable")
	}
	metadata := filepath.Join(worktree, ".git")
	if err := checkLocalGitMetadata(metadata); err != nil {
		return "", err
	}
	if _, err := fixedGitDirectoryInfo(metadata, &metadataID); err != nil {
		return "", errors.New("local Git checkout metadata is unavailable")
	}
	layout, err := runLocalGit(ctx, worktree, "rev-parse", "--show-toplevel", "--absolute-git-dir")
	top, gitDir, found := strings.Cut(layout, "\n")
	if err != nil || !found || !strings.EqualFold(filepath.Clean(strings.TrimSuffix(top, "\r")), worktree) ||
		!strings.EqualFold(filepath.Clean(gitDir), metadata) {
		return "", errors.New("local Git checkout no longer owns its worktree and metadata")
	}
	baselinePath := BaselinePath(worktree)
	f, err := os.Lstat(baselinePath)
	if err != nil || !f.Mode().IsRegular() || f.Size() != int64(len(baseCommit)) {
		return "", errors.New("local Git checkout has no valid baseline record")
	}
	baseline, err := os.ReadFile(baselinePath)
	if err != nil || string(baseline) != baseCommit {
		return "", errors.New("local Git checkout baseline record differs from the frozen commit")
	}
	branch, err := runLocalGit(ctx, worktree, "symbolic-ref", "-q", "HEAD")
	if err != nil || branch != "refs/heads/"+workBranch {
		return "", errors.New("local Git checkout is not on the expected work branch")
	}
	if _, err := runLocalGit(ctx, worktree, "--no-replace-objects", "merge-base", "--is-ancestor", baseCommit, "HEAD"); err != nil {
		return "", errors.New("local Git checkout HEAD does not descend from the frozen commit")
	}
	return fmt.Sprintf("%x:%x:%x/%x:%x:%x", worktreeID.VolumeSerialNumber, worktreeID.FileIndexHigh, worktreeID.FileIndexLow,
		metadataID.VolumeSerialNumber, metadataID.FileIndexHigh, metadataID.FileIndexLow), nil
}

func fixedGitDirectory(path string) (string, error) {
	return fixedGitDirectoryInfo(path, nil)
}

func fixedGitDirectoryInfo(path string, info *windows.ByHandleFileInformation) (string, error) {
	volume := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || len(volume) != 2 || volume[1] != ':' || strings.ContainsAny(path[2:], ":\x00\r\n") {
		return "", errors.New("local Git requires an absolute drive path")
	}
	if windows.GetDriveType(windows.StringToUTF16Ptr(volume+`\`)) != windows.DRIVE_FIXED {
		return "", errors.New("local Git requires a fixed local drive")
	}
	clean := filepath.Clean(path)
	for dir := clean; ; dir = filepath.Dir(dir) {
		attrs, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(dir))
		if err != nil || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return "", errors.New("local Git requires ordinary directory ancestors")
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(clean), windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", errors.New("open local Git directory")
	}
	defer windows.CloseHandle(handle)
	name := make([]uint16, 32768)
	size, err := windows.GetFinalPathNameByHandle(handle, &name[0], uint32(len(name)), 0)
	if err != nil || size >= uint32(len(name)) {
		return "", errors.New("resolve local Git directory")
	}
	final := strings.TrimPrefix(windows.UTF16ToString(name[:size]), `\\?\`)
	if !strings.EqualFold(clean, final) {
		return "", errors.New("local Git directory does not resolve to its registered path")
	}
	if info != nil {
		if err := windows.GetFileInformationByHandle(handle, info); err != nil ||
			info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileIndexHigh|info.FileIndexLow == 0 {
			return "", errors.New("local Git directory identity unavailable")
		}
	}
	return final, nil
}

func localGitPathWithin(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(relative)
}

func runLocalGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := localCheckoutGitCommand(ctx, dir, "", args...).Output()
	return strings.TrimSpace(string(out)), err
}

// WithLocalGitCheckoutCommands keeps Git plumbing after a local checkout
// confined to its new repository and disables all transports.
func WithLocalGitCheckoutCommands(ctx context.Context) context.Context {
	return WithWorkspaceExecutor(ctx, func(ctx context.Context, directory string, spec WorkspaceCommand) (string, error) {
		cmd := localCheckoutGitCommand(ctx, directory, "", spec.Args...)
		cmd.Stdin = spec.Stdin
		output, err := cmd.Output()
		return string(output), err
	})
}

func localCheckoutGitCommand(ctx context.Context, dir, transport string, args ...string) *exec.Cmd {
	cmd := gitCommandContext(WithoutConsole(ctx), append([]string{"-c", "core.fsmonitor=", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if !strings.HasPrefix(key, "GIT_") && key != "SSH_ASKPASS" {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL="+transport, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	return cmd
}
