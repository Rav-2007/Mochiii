package protocol

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// A TERMINAL WINDOW LEAVES A RECORD WHILE IT IS OPEN (docs/SESSION_RESUME.md).
//
// Each terminal window has a chat of its own, named by an id it makes at launch.
// A window that ended without its user ending it -- a crash, kill -9, a reboot,
// a closed terminal, a dropped connection -- leaves that chat in the daemon's
// store under an id nobody knows. The record is how the next launch finds it:
//
//	<state>/windows/<workspace tag>/<window>.lock
//
// The window holds an OS lock on the file for as long as it runs, and removes
// the file when its user leaves on purpose. So:
//
//	no record              the window was left on purpose, or never was
//	a record, locked       the window is open
//	a record, not locked   the window was CUT OFF
//
// THE LOCK, NOT A PROCESS ID. The system drops a lock with the process that held
// it, however that ended, and across a reboot; a process id is reused, and after
// a reboot soon, which would read as a window still open. The file is empty: a
// Windows lock also keeps others from reading what it covers.
//
// Here because both halves need it: the terminal holds the lock and the daemon
// asks who is cut off.

// windowNamePattern is a window id: what HandshakeRequest.WindowID may be. It is
// checked before an id becomes part of a path.
var windowNamePattern = regexp.MustCompile(`^[0-9a-f]{8,32}$`)

const (
	windowLockSuffix    = ".lock"
	windowOfferedSuffix = ".offered"
	// windowLockWait is how long OpenWindow and ClaimWindow keep trying for a
	// lock: a daemon looking at the record holds it for an instant (WindowCutOff).
	windowLockWait = 300 * time.Millisecond
)

// ErrWindowTaken is ClaimWindow's answer when the window is open: it never
// closed, or another window claimed it first.
var ErrWindowTaken = errors.New("that session is open in another window")

// errLockHeld is tryLockFile's answer when another handle holds the lock.
var errLockHeld = errors.New("the lock is held")

// WindowRecord is an open window's hold on its record.
type WindowRecord struct {
	f    *os.File
	path string
}

// WindowsDir is where the records of realRoot's windows live under stateDir.
func WindowsDir(stateDir, realRoot string) string {
	return filepath.Join(stateDir, "windows", WorkspaceTag(realRoot))
}

func windowFile(dir, window, suffix string) (string, error) {
	if !windowNamePattern.MatchString(window) {
		return "", errors.New("not a window id")
	}
	return filepath.Join(dir, window+suffix), nil
}

// OpenWindow makes window's record and holds it until Close or the process ends.
func OpenWindow(dir, window string) (*WindowRecord, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return holdWindow(dir, window, true)
}

// ClaimWindow takes over the record of a window that was cut off. Only one
// claimer can win; the others get ErrWindowTaken. A window that is offered to
// nobody any more (its record is gone) is an os.ErrNotExist.
func ClaimWindow(dir, window string) (*WindowRecord, error) {
	r, err := holdWindow(dir, window, false)
	if err != nil {
		return nil, err
	}
	// Cut off again, it is told about again.
	if p, err := windowFile(dir, window, windowOfferedSuffix); err == nil {
		_ = os.Remove(p)
	}
	return r, nil
}

func holdWindow(dir, window string, create bool) (*WindowRecord, error) {
	path, err := windowFile(dir, window, windowLockSuffix)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(windowLockWait); ; time.Sleep(10 * time.Millisecond) {
		f, err := openWindowFile(path, create)
		if err != nil {
			return nil, err
		}
		if err = tryLockFile(f); err == nil {
			// A file removed between the open and the lock is locked by us and
			// seen by nobody.
			if sameFileAt(f, path) {
				return &WindowRecord{f: f, path: path}, nil
			}
			err = errLockHeld
		}
		_ = f.Close()
		if !errors.Is(err, errLockHeld) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, ErrWindowTaken
		}
	}
}

func sameFileAt(f *os.File, path string) bool {
	mine, err := f.Stat()
	if err != nil {
		return false
	}
	there, err := os.Lstat(path)
	return err == nil && os.SameFile(mine, there)
}

// Close ends the window on purpose: its record goes, so nothing is offered.
func (r *WindowRecord) Close() {
	if r == nil || r.f == nil {
		return
	}
	// The name first where the system allows it, so no one can claim the record
	// between the lock's end and its removal; Windows removes only a closed file.
	removed := os.Remove(r.path) == nil
	_ = r.f.Close()
	if !removed {
		_ = os.Remove(r.path)
	}
	r.f = nil
}

// Release lets go of the record and leaves it, as a crash would: a claim that
// came to nothing gives the session back.
func (r *WindowRecord) Release() {
	if r == nil || r.f == nil {
		return
	}
	_ = r.f.Close()
	r.f = nil
}

// WindowCutOff reports whether window has a record that nobody holds.
func WindowCutOff(dir, window string) bool {
	path, err := windowFile(dir, window, windowLockSuffix)
	if err != nil {
		return false
	}
	f, err := openWindowFile(path, false)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }() // which lets go of the lock
	return tryLockFile(f) == nil
}

// WindowHeld reports whether window is open now: it has a record, and it is held.
func WindowHeld(dir, window string) bool {
	path, err := windowFile(dir, window, windowLockSuffix)
	if err != nil {
		return false
	}
	f, err := openWindowFile(path, false)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	return errors.Is(tryLockFile(f), errLockHeld)
}

// Windows lists the windows with a record in dir, and when each was opened.
func Windows(dir string) map[string]time.Time {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), windowLockSuffix)
		if !ok || !windowNamePattern.MatchString(name) || !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil {
			out[name] = info.ModTime()
		}
	}
	return out
}

// WindowOffered reports whether window's being cut off was already told;
// MarkWindowOffered records that it was.
func WindowOffered(dir, window string) bool {
	path, err := windowFile(dir, window, windowOfferedSuffix)
	if err != nil {
		return false
	}
	_, err = os.Lstat(path)
	return err == nil
}

func MarkWindowOffered(dir, window string) error {
	path, err := windowFile(dir, window, windowOfferedSuffix)
	if err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

// ForgetWindow removes the record of a window that was cut off, unless it has
// been claimed since.
func ForgetWindow(dir, window string) {
	r, err := ClaimWindow(dir, window)
	if err != nil {
		return
	}
	r.Close()
}
