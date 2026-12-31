package tui

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"

	"mochiii/protocol"
)

// EACH TERMINAL WINDOW HAS ITS OWN CHAT (docs/CHAT_STORAGE_SPLIT_DESIGN_2026-11-14.md).
//
// The daemon keeps one chat per client kind, and two terminals open on one folder
// used to share the terminal's: a question typed in one was in the other's
// history. The owner's decision, 2026-11-14: each window gets its own.
//
// A WINDOW IS A PROCESS. runChat makes one id when it starts and the handshake
// carries it on every connection this process makes (connectToDaemon), so the
// daemon can tell this window's connections from another's. It is random, 16 hex
// digits: a new launch is a new window with an empty chat, which is the fresh
// start the terminal already promises.
//
// AN OPEN WINDOW HOLDS A RECORD OF ITSELF (openWindow; protocol/windowrecord.go),
// let go of on purpose by quitNow and by nothing else, so a window that was cut
// off can be told from one its user left and brought back with /resume last
// (sessionresume.go). The daemon sweeps what nobody brings back.
//
// The one-shot path (`mochiii -prompt`) sets none, and so shares the terminal's
// default chat, which has no history to speak of.

// windowIDNow is this process's window, "" until runChat sets it.
var windowIDNow atomic.Value

// daemonWindowID is the window every connection of this process names.
func daemonWindowID() string {
	id, _ := windowIDNow.Load().(string)
	return id
}

// setDaemonWindowID records the id. runChat sets it once BEFORE the first
// connection; after that only /resume last changes it, which moves this window to
// another chat, and that is the point of it.
func setDaemonWindowID(id string) { windowIDNow.Store(id) }

// windowHeld is this window's record, held while the process runs; nil when it
// could not be made. Read and changed only on the UI goroutine and by runChat.
var windowHeld *protocol.WindowRecord

// windowsDir is where this project's window records are.
func windowsDir(workspaceRoot string) (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	return protocol.WindowsDir(dir, workspaceRoot), nil
}

// openWindow gives this process its window: a new id, and the record that says it
// is open. No record is no reason not to start: the session then just cannot be
// brought back.
func openWindow(workspaceRoot string) {
	id := newWindowID()
	setDaemonWindowID(id)
	if dir, err := windowsDir(workspaceRoot); err == nil {
		windowHeld, _ = protocol.OpenWindow(dir, id)
	}
}

// closeWindow ends this window on purpose: there is nothing to bring back.
func closeWindow() {
	windowHeld.Close()
	windowHeld = nil
}

// newWindowID is 8 random bytes as 16 lowercase hex digits, the form the daemon
// accepts (protocol.HandshakeRequest.WindowID). If the system's randomness fails
// -- which it does not -- the clock is unique enough for a label.
func newWindowID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
