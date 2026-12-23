//go:build windows

package main

import "golang.org/x/sys/windows"

// availableBytes is how many bytes of dir's volume this user may still fill
// (GetDiskFreeSpaceEx's figure for the caller, which honours quotas).
func availableBytes(dir string) (int64, bool) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var forCaller, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(path, &forCaller, &total, &free); err != nil {
		return 0, false
	}
	return int64(forCaller), true //nolint:gosec // a volume's size is far below 2^63 bytes
}
