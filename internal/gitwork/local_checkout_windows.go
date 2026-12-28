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
	if !isBranch || !isObjectID(baseCommit) || baseBranch == workBranch {
		return errors.New("invalid local Git baseline or work branch")
	}
	for _, name := range []string{baseBranch, workBranch} {
		if name == "" || strings.HasPrefix(name, "-") {
			return errors.New("invalid local Git branch")
		}
		if _, err := runLocalGit(ctx, "", "check-ref-format", "refs/heads/"+name); err != nil {
			return errors.New("invalid local Git branch")
		}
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
	_, err = procwatch.Run(ctx, func(ctx context.Context) *exec.Cmd {
		return localCheckoutGitCommand(ctx, destination, "file", "clone", "--progress", "--no-local", "--no-checkout",
			"--single-branch", "--no-tags", "--reject-shallow", "--no-recurse-submodules", "--template=",
			"--branch", baseBranch, "--", remote, ".")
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
	baselineContext := WithWorkspaceExecutor(ctx, func(ctx context.Context, directory string, spec WorkspaceCommand) (string, error) {
		cmd := localCheckoutGitCommand(ctx, directory, "", spec.Args...)
		cmd.Stdin = spec.Stdin
		output, err := cmd.Output()
		return string(output), err
	})
	if err := RecordBaselineContext(baselineContext, destination, baseBranch); err != nil {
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
	_, err = runLocalGit(ctx, "", "config", "--file", filepath.Join(metadata, "config"), "--no-includes", "--name-only", "--get-regexp",
		`^(extensions\.partialclone|remote\..*\.promisor|include\.path|includeif\..*\.path)$`)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "", errors.New("registered local Git source has unsupported object sources or included configuration")
	}
	result, err := runLocalGit(ctx, source, "rev-parse", "--absolute-git-dir")
	if err != nil || !strings.EqualFold(filepath.Clean(result), metadata) {
		return "", errors.New("registered source is not a self-contained local Git repository")
	}
	return source, nil
}

func checkLocalGitMetadata(metadata string) error {
	for _, name := range []string{"", "objects", "refs"} {
		if _, err := fixedGitDirectory(filepath.Join(metadata, name)); err != nil {
			return errors.New("local Git metadata must be in ordinary directories")
		}
	}
	for _, name := range []string{"commondir", "shallow", "objects/info/alternates", "objects/info/http-alternates"} {
		if _, err := os.Lstat(filepath.Join(metadata, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("local Git metadata refers to an external or incomplete object store")
		}
	}
	return nil
}

func fixedGitDirectory(path string) (string, error) {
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
