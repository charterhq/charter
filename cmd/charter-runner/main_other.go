//go:build !linux

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "charter-runner runs on Linux only")
	os.Exit(1)
}
