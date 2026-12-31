package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mochiii/editapply"
	"mochiii/protocol"
)

const (
	cutWindow  = "00ff00ff00ff00ff"
	thisWindow = "1234567812345678"
)

func TestOnlyTheLaunchConnectionAsksForASessionOffer(t *testing.T) {
	onlyTheLaunchDeclares(t, "protocol.CapSessionOffer")
}

// THE LINE: when, how much, the last question kept to one line and stripped of
// anything a terminal would obey.
func TestTheSessionOfferLine(t *testing.T) {
	now := time.Now()
	got := sessionOfferNote(&protocol.SessionOffer{Window: cutWindow, Updated: now.Add(-5 * time.Minute), Questions: 12,
		Last: "fix the\n\x1b[31mlogin\x07 test"}, now)
	want := "↻ Your last session here was cut off 5m ago · 12 questions · last: \"fix the login test\"\n  /resume last brings it back"
	if got != want {
		t.Errorf("the line is\n%q\nwant\n%q", got, want)
	}
	if sessionOfferNote(nil, now) != "" {
		t.Error("no offer gave a line")
	}
	m := newTestModel()
	before := len(m.turns)
	m.noteAtLaunch(protocol.HandshakeExtras{SessionOffer: &protocol.SessionOffer{Window: cutWindow, Updated: now, Questions: 1}}, now)
	if len(m.turns) != before+1 || !strings.Contains(m.turns[before].text, "1 question ") && !strings.Contains(m.turns[before].text, "1 question\n") {
		t.Errorf("the launch said %+v", m.turns[before:])
	}
}

// cutOffHere sets the scene: this window open, and a session cut off in the same
// project with one exchange in it, over a daemon that answers for both. Each of
// more may change an answer.
func cutOffHere(t *testing.T, unsaved bool, more ...func(protocol.HistoryRequest, *protocol.HistoryResponse)) (chatModel, string, *fakeHistoryDaemon) {
	t.Helper()
	jobsTestHome(t)
	root := realTempDir(t)
	old, oldHeld := daemonWindowID(), windowHeld
	t.Cleanup(func() { closeWindow(); setDaemonWindowID(old); windowHeld = oldHeld; pinnedRoot = "" })
	dir, err := windowsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	cut, err := protocol.OpenWindow(dir, cutWindow)
	if err != nil {
		t.Fatal(err)
	}
	cut.Release()
	setDaemonWindowID(thisWindow)
	if windowHeld, err = protocol.OpenWindow(dir, thisWindow); err != nil {
		t.Fatal(err)
	}
	answer := func(req protocol.HistoryRequest) protocol.HistoryResponse {
		switch req.Action {
		case protocol.HistoryCutOff:
			return protocol.HistoryResponse{HistoryExtras: protocol.HistoryExtras{Session: &protocol.SessionOffer{
				Window: cutWindow, Updated: time.Now().Add(-time.Minute), Questions: 1, Last: "fix the login test"}}}
		case protocol.HistoryList:
			if unsaved {
				return protocol.HistoryResponse{Entries: []protocol.HistoryEntry{{Current: true, Unsaved: true, Turns: 2}}}
			}
		case protocol.HistoryCurrent:
			return protocol.HistoryResponse{ChatRevision: "rev-9", Turns: []protocol.Turn{
				{Role: "user", Content: "fix the login test"}, {Role: "assistant", Content: "Done."}}}
		case protocol.HistoryRewind:
			return protocol.HistoryResponse{ChatRevision: "rev-9", HistoryExtras: protocol.HistoryExtras{Rewind: &protocol.RewindResult{
				Questions: []protocol.RewindQuestion{{Text: "fix the login test", At: time.Now().Add(-time.Hour).Format(time.RFC3339Nano)}}}}}
		}
		return protocol.HistoryResponse{}
	}
	f := serveHistory(t, func(req protocol.HistoryRequest) protocol.HistoryResponse {
		resp := answer(req)
		for _, change := range more {
			change(req, &resp)
		}
		return resp
	})
	return newTestModelWithRoot(root), dir, f
}

func noteSaid(m chatModel) string { return m.turns[len(m.turns)-1].text }

// THE SAME SESSION: this window goes on under the other's id, with its chat, its
// place in it, and its reviews' backups; and holds its record, so nobody else can.
//
// Neuter check: drop setDaemonWindowID(window) from takeOver, or remarkReviews.
func TestResumeLastIsTheSameSession(t *testing.T) {
	m, dir, _ := cutOffHere(t, false)
	session, err := editapply.NewBackupSessionDir(m.workspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := editapply.PinBackupSession(session, cutWindow); err != nil {
		t.Fatal(err)
	}
	command, err := editapply.NewBackupSessionDir(m.workspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	_ = editapply.PinBackupSession(command, cutWindow)
	if err := os.WriteFile(filepath.Join(command, editapply.CommandRecordName), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	cm, _ := pressEnter(typeText(m, "/resume last"))
	if daemonWindowID() != cutWindow {
		t.Fatalf("this window is %s, want the session's %s; it said %q", daemonWindowID(), cutWindow, noteSaid(cm))
	}
	if cm.turns[0].text != "fix the login test" || cm.chatRev != "rev-9" || !strings.Contains(noteSaid(cm), "your last session again") {
		t.Errorf("rev %q, turns %+v", cm.chatRev, cm.turns)
	}
	if !protocol.WindowHeld(dir, cutWindow) {
		t.Error("the session is not held by the window that has it")
	}
	if _, left := protocol.Windows(dir)[thisWindow]; left {
		t.Error("the window this one was is still on record")
	}
	if cm.turns[0].mark == nil || len(cm.turns[0].mark.sessions) != 1 || cm.turns[0].mark.sessions[0] != session {
		t.Errorf("the question's reviews came back as %+v, want %s", cm.turns[0].mark, session)
	}

	// Left on purpose now, it is gone like any session.
	_, _ = cm.quitNow(false)
	if len(protocol.Windows(dir)) != 0 {
		t.Errorf("records left after quitting: %v", protocol.Windows(dir))
	}
}

// AN UNSAVED CHAT ON SCREEN IS ASKED ABOUT FIRST.
func TestResumeLastAsksBeforeReplacingAnUnsavedChat(t *testing.T) {
	m, _, _ := cutOffHere(t, true)
	cm, _ := pressEnter(typeText(m, "/resume last"))
	if daemonWindowID() != thisWindow || !strings.Contains(noteSaid(cm), "not saved") {
		t.Fatalf("an unsaved chat was replaced at once: %q", noteSaid(cm))
	}
	cm, _ = pressEnter(typeText(cm, "/resume last"))
	if daemonWindowID() != cutWindow {
		t.Errorf("asked again it did not go ahead: %q", noteSaid(cm))
	}
}

// TAKEN BY ANOTHER WINDOW FIRST, nothing here changes.
func TestResumeLastLosesToAnotherWindow(t *testing.T) {
	m, dir, _ := cutOffHere(t, false)
	other, err := protocol.ClaimWindow(dir, cutWindow)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	cm, _ := pressEnter(typeText(m, "/resume last"))
	if daemonWindowID() != thisWindow || !protocol.WindowHeld(dir, thisWindow) || !strings.Contains(noteSaid(cm), "another window") {
		t.Errorf("window %s, said %q", daemonWindowID(), noteSaid(cm))
	}
}

// WITH NOTHING CUT OFF, "last" is a saved chat's name like any other; and when no
// chat has it, the answer says what there was to say.
func TestResumeLastWithNothingCutOff(t *testing.T) {
	jobsTestHome(t)
	var entries []protocol.HistoryEntry
	resumed := ""
	serveHistory(t, func(req protocol.HistoryRequest) protocol.HistoryResponse {
		switch req.Action {
		case protocol.HistoryList:
			return protocol.HistoryResponse{Entries: entries}
		case protocol.HistoryResume:
			resumed = req.ID
			return protocol.HistoryResponse{Entry: &entries[0], Turns: heldChat}
		}
		return protocol.HistoryResponse{}
	})
	cm, _ := pressEnter(typeText(newTestModel(), "/resume last"))
	if !strings.Contains(noteSaid(cm), "no session in this project was cut off") {
		t.Errorf("said %q", noteSaid(cm))
	}
	entries = []protocol.HistoryEntry{{ID: "20260928T100000Z-0000aaaa", Title: "last", Turns: 2}}
	pressEnter(typeText(newTestModel(), "/resume last"))
	if resumed != entries[0].ID {
		t.Errorf("the saved chat called last was not resumed (%q)", resumed)
	}
}
