//go:build windows

package protocol

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// openWindowFile opens a window's record. The folder is the user's own state
// folder; a link in the record's place is refused.
func openWindowFile(path string, create bool) (*os.File, error) {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, errors.New("the window record is not a plain file")
	}
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	return os.OpenFile(path, flags, 0o600)
}

// tryLockFile takes the exclusive lock on f's first byte without waiting;
// errLockHeld when another handle has it. The lock ends with the handle, so
// with the process.
func tryLockFile(f *os.File) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return errLockHeld
	}
	return err
}
