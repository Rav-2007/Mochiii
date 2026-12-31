//go:build unix

package protocol

import (
	"errors"
	"os"
	"syscall"
)

// openWindowFile opens a window's record, refusing a link in its place.
func openWindowFile(path string, create bool) (*os.File, error) {
	flags := os.O_RDWR | syscall.O_NOFOLLOW
	if create {
		flags |= os.O_CREATE
	}
	return os.OpenFile(path, flags, 0o600)
}

// tryLockFile takes the exclusive lock on f without waiting; errLockHeld when
// another handle has it. The lock ends with the handle, so with the process.
func tryLockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errLockHeld
	}
	return err
}
