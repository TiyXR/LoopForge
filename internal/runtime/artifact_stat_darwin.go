package runtime

import (
	"os"
	"syscall"
)

func artifactChangeTime(info os.FileInfo, _, _ string) (int64, error) {
	return info.Sys().(*syscall.Stat_t).Ctimespec.Nano(), nil
}
