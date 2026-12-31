package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mochiii/protocol"
)

// A SESSION THAT WAS CUT OFF IS OFFERED BACK (sessionoffer.go).

// openTestWindow opens window's record as its terminal does.
func openTestWindow(t *testing.T, srv *Server, window string) *protocol.WindowRecord {
	t.Helper()
	r, err := protocol.OpenWindow(srv.windowsDir(), window)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Release)
	return r
}

// say puts one exchange in window's chat.
func say(t *testing.T, srv *Server, window, question string) {
	t.Helper()
	sc := chatScope{Workspace: srv.workspace, Surface: SurfaceTerminal, Window: window}
	appendOrFail(t, srv.memory, sc, "user", question)
	appendOrFail(t, srv.memory, sc, "assistant", "answer")
}

func sessionServer(t *testing.T) (protocol.Address, *Server) {
	t.Helper()
	addr, srv, _ := offerServer(t)
	if srv.memory == nil {
		srv.memory, _ = openTestMemoryStore(t)
	}
	return addr, srv
}

// ONCE, AND ONLY WHEN CUT OFF: an open window is never offered, a window left on
// purpose is never offered, and a cut-off one is told about at one launch while
// /resume last goes on finding it.
//
// Neuter check: drop the WindowCutOff test from cutOffSession (the open window is
// offered), or MarkWindowOffered from sessionOffer (told twice).
func TestACutOffSessionIsOfferedOnce(t *testing.T) {
	addr, srv := sessionServer(t)
	open := openTestWindow(t, srv, winA)
	say(t, srv, winA, "first question")
	say(t, srv, winA, "fix\nthe login   test")
	left := openTestWindow(t, srv, winB)
	say(t, srv, winB, "left on purpose")
	left.Close()

	launch := func() *protocol.SessionOffer { return handshakeWith(t, addr, protocol.CapSessionOffer).SessionOffer }
	if o := launch(); o != nil {
		t.Fatalf("nothing was cut off, and %+v was offered", o)
	}
	open.Release() // cut off
	if o := handshakeWith(t, addr).SessionOffer; o != nil {
		t.Errorf("a client that did not ask was offered %+v", o)
	}
	o := launch()
	if o == nil || o.Window != winA || o.Questions != 2 || o.Last != "fix the login test" {
		t.Fatalf("the launch was offered %+v", o)
	}
	if o := launch(); o != nil {
		t.Errorf("a second launch was told again: %+v", o)
	}
	if o := srv.cutOffSession(context.Background(), time.Now()); o == nil || o.Window != winA {
		t.Errorf("/resume last no longer finds it: %+v", o)
	}
	if o := srv.cutOffSession(context.Background(), time.Now().Add(idleWindowTTL+time.Hour)); o != nil {
		t.Errorf("a session older than the limit was offered: %+v", o)
	}
}

// THE NEWEST OF SEVERAL, and one with nothing in it is not a session.
func TestTheNewestCutOffSessionIsTheOneOffered(t *testing.T) {
	_, srv := sessionServer(t)
	for _, w := range []string{winA, winB, winC} {
		openTestWindow(t, srv, w).Release()
	}
	old := time.Now().Add(-time.Hour)
	for _, w := range []string{winA, winB, winC} {
		if err := os.Chtimes(filepath.Join(srv.windowsDir(), w+".lock"), old, old); err != nil {
			t.Fatal(err)
		}
	}
	say(t, srv, winA, "older")
	time.Sleep(5 * time.Millisecond)
	say(t, srv, winB, "newer") // winC never asked anything
	if o := srv.cutOffSession(context.Background(), time.Now()); o == nil || o.Window != winB {
		t.Errorf("offered %+v, want the newest, %s", o, winB)
	}
}

// THE SWEEP keeps the chat of a window that is open, however old what was said in
// it is, and clears up after the ones that are not.
//
// Neuter check: drop windowRecent from sweepIdleWindows and the open window's chat goes.
func TestTheSweepKeepsAnOpenWindowsChat(t *testing.T) {
	_, srv := sessionServer(t)
	openTestWindow(t, srv, winA)
	openTestWindow(t, srv, winB).Release()
	say(t, srv, winA, "still open")
	say(t, srv, winB, "cut off long ago")
	old := time.Now().Add(-48 * time.Hour)
	for _, w := range []string{winA, winB} {
		if err := os.Chtimes(filepath.Join(srv.windowsDir(), w+".lock"), old, old); err != nil {
			t.Fatal(err)
		}
	}
	srv.sweepIdleWindows(time.Now().Add(time.Hour), time.Minute)
	live, err := srv.memory.liveWindows(context.Background(), srv.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if !live[winA] || live[winB] {
		t.Errorf("after the sweep the chats left are %v, want only the open window's", live)
	}
	if w := protocol.Windows(srv.windowsDir()); len(w) != 1 || w[winA].IsZero() {
		t.Errorf("after the sweep the records left are %v, want only the open window's", w)
	}
}
