//go:build windows

package main

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// replaceFileTries and replaceFileStep bound how long a save waits for a
// reader: about half a second in all.
const (
	replaceFileTries = 10
	replaceFileStep  = 10 * time.Millisecond
)

// replaceFile puts src in dst's place. On Windows the rename fails while
// anything has dst open for reading (Go opens files without
// FILE_SHARE_DELETE), so a save that races a read of the same record (a
// status, a resume, a test polling it) would be lost. Those reads are short:
// wait them out instead of dropping the save.
func replaceFile(src, dst string) error {
	var err error
	for i := range replaceFileTries {
		if err = os.Rename(src, dst); err == nil || !heldOpen(err) {
			return err
		}
		time.Sleep(time.Duration(i+1) * replaceFileStep)
	}
	return err
}

// heldOpen reports whether a rename failed because the file is open elsewhere.
func heldOpen(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
