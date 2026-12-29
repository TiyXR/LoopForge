package runtime

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Windows rejects replacement or removal of a read-only file. Only clear the
// attribute on the existing input, after its replacement has been staged.
func mutateArtifactInput(root *os.Root, path string, info os.FileInfo, mutate func() error) error {
	if info == nil || info.Mode().Perm()&0200 != 0 {
		return mutate()
	}
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return err
	}
	var attrs windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &attrs); err != nil {
		return err
	}
	if !os.SameFile(info, current) || attrs.NumberOfLinks != 1 || attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("cannot change attributes of replaced or linked artifact input %s", path)
	}
	if err := root.Chmod(path, info.Mode().Perm()|0200); err != nil {
		return err
	}
	if err := mutate(); err != nil {
		if current, statErr := root.Lstat(path); statErr == nil && os.SameFile(info, current) {
			err = errors.Join(err, root.Chmod(path, info.Mode().Perm()))
		}
		return err
	}
	return nil
}
