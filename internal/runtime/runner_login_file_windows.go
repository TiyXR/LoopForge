package runtime

import "golang.org/x/sys/windows"

// The file was flushed before close. Publish the same-volume replacement with
// write-through since Windows cannot fsync its parent directory via os.File.
func publishRunnerLoginFile(source, path string) error {
	oldName, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	newName, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(oldName, newName, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
