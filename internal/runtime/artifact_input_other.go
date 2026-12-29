//go:build !windows

package runtime

import "os"

func mutateArtifactInput(_ *os.Root, _ string, _ os.FileInfo, mutate func() error) error {
	return mutate()
}
