//go:build !linux

// Package uploadparser is the sandboxed upload parser; it needs Linux.
package uploadparser

import (
	"fmt"
	"os"
)

// Main refuses to run: the sandbox relies on Linux-only primitives.
func Main([]string) int {
	fmt.Fprintln(os.Stderr, "upload-parser runs only on linux")
	return 2
}
