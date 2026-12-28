//go:build !windows

package main

import (
	"fmt"
	"os"
)

func desktopCLI([]string) int {
	fmt.Fprintln(os.Stderr, "desktop requires Windows")
	return 2
}
