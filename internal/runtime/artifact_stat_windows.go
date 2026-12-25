package runtime

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func artifactChangeTime(info os.FileInfo, workspace, rel string) (int64, error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	file, err := root.Open(rel)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !os.SameFile(actual, info) {
		return 0, fmt.Errorf("artifact changed while reading its timestamp: %s", rel)
	}
	// FILE_BASIC_INFO contains four 64-bit timestamps followed by the attributes.
	var basic struct {
		Creation, Access, Write, Change int64
		Attributes                      uint32
		_                               uint32
	}
	err = windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	return basic.Change, err
}
