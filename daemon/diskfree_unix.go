//go:build linux || darwin || freebsd

package main

import "golang.org/x/sys/unix"

// availableBytes is how many bytes of dir's file system an ordinary user may
// still fill: the blocks statfs calls available, not merely free (the blocks
// kept for root are not this user's).
func availableBytes(dir string) (int64, bool) {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return 0, false
	}
	return int64(fs.Bavail) * int64(fs.Bsize), true //nolint:gosec // block counts are far below 2^63 bytes
}
