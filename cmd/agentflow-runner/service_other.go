//go:build !windows

package main

import "fmt"

func serviceCLI([]string) int {
	fmt.Println("service requires Windows")
	return 2
}
