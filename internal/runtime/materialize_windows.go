package runtime

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Keep native links where available. Standard Windows accounts can instead
// expose the same files at both paths using hard links on this volume.
func linkAgentView(target, path string) error {
	err := os.Symlink(target, path)
	if !errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		return err
	}
	base := filepath.Dir(path)
	for filepath.Base(base) != ".agentflow" {
		parent := filepath.Dir(base)
		if parent == base {
			return err
		}
		base = parent
	}
	root, src, err := openWorkspacePath(base, filepath.Join(filepath.Dir(path), target))
	if err != nil {
		return err
	}
	defer root.Close()
	dst, err := filepath.Rel(base, path)
	if err != nil {
		return err
	}
	if err := rejectWorkspaceSymlinks(root, dst); err != nil {
		return err
	}
	return fs.WalkDir(root.FS(), filepath.ToSlash(src), func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		from := filepath.FromSlash(name)
		rel, err := filepath.Rel(src, from)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return root.Mkdir(to, 0700)
		case d.Type().IsRegular():
			return root.Link(from, to)
		default:
			return fmt.Errorf("unsupported Agent binding entry: %s", name)
		}
	})
}
