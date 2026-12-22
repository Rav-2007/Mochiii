//go:build !(linux || darwin || freebsd || windows)

package main

// availableBytes cannot tell here, so a fork is not held back by it.
func availableBytes(string) (int64, bool) { return 0, false }
