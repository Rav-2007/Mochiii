//go:build !windows

package main

import "os"

// replaceFile puts src in dst's place. A rename replaces a file another
// process has open, so there is nothing to wait for here.
func replaceFile(src, dst string) error { return os.Rename(src, dst) }
