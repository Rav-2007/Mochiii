package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"mochiii/editapply"
	"mochiii/protocol"
)

// A SESSION THAT WAS CUT OFF COMES BACK WITH /resume last (docs/SESSION_RESUME.md;
// owner, 2026-12-30).
//
// Cut off is any ending the user did not choose: a crash, kill -9, a reboot, a
// closed window, a dropped connection. The launch is still a fresh chat, with one
// line on top; the daemon says what there is (daemon/sessionoffer.go).
//
// THE SAME SESSION, NOT A COPY OF IT. This window lets its own id go and takes the
// other's over, with the lock that says who has it (protocol/windowrecord.go). The
// chat, the saved copy /save updates and the backups /rewind undoes are all kept
// under that id, so all of them are simply this window's again. Two windows asking
// at once cannot both have it.
//
// Nothing is sent to the model by coming back: a question that was cut off is not
// asked again.

// lastSession is what /resume takes for the session that was cut off.
const lastSession = "last"

// noteSessionOffer adds the launch line for a session that was cut off, if any.
func (m *chatModel) noteSessionOffer(o *protocol.SessionOffer, now time.Time) {
	if note := sessionOfferNote(o, now); note != "" {
		m.appendTurn(turn{role: roleSystem, text: note})
	}
}

// sessionOfferNote is the line for a session that was cut off; "" for none.
func sessionOfferNote(o *protocol.SessionOffer, now time.Time) string {
	if o == nil || o.Window == "" {
		return ""
	}
	return "↻ Your last session here was cut off " + sessionSays(o, now) + "\n  /resume last brings it back"
}

// sessionSays is when a session was cut off and what it holds, on one line. The
// question is the user's own text read back from disk, so it is sanitised.
func sessionSays(o *protocol.SessionOffer, now time.Time) string {
	s := chatWhen(protocol.HistoryEntry{Ended: o.Updated.Format(time.RFC3339)}, now)
	if o.Questions > 0 {
		s += fmt.Sprintf(" · %d question%s", o.Questions, plural(o.Questions))
	}
	if last := oneLineGoal(ansi.Strip(o.Last)); last != "" {
		s += " · last: \"" + last + "\""
	}
	return s
}

// resumeCutOff is /resume last. ok is false when arg is not for it: another word,
// or "last" with nothing cut off and a saved chat of that name.
func (m chatModel) resumeCutOff(arg string) (next chatModel, ok bool) {
	if !strings.EqualFold(strings.TrimSpace(arg), lastSession) {
		return m, false
	}
	say := func(text string) (chatModel, bool) {
		m.appendTurn(turn{role: roleSystem, text: text})
		m.resizeViewport()
		m.refreshViewport()
		return m, true
	}
	resp, err := sendHistory(m.clientName, protocol.HistoryRequest{Action: protocol.HistoryCutOff, Workspace: m.workspaceRoot})
	o := resp.Session
	if err != nil || o == nil {
		if id, _ := m.chatIDFor(arg, false); id != "" {
			return m, false
		}
		if err != nil {
			return say("the last session could not be looked up: " + err.Error())
		}
		return say("no session in this project was cut off in the last 7 days -- /history lists the saved chats")
	}
	if key := "window " + o.Window; m.resumeArmed != key && m.currentChatUnsaved() {
		m.resumeArmed = key
		return say("the chat on screen is not saved -- /save keeps it; /resume last again replaces it")
	}
	m.resumeArmed = ""
	switch err := m.takeOver(o.Window); {
	case errors.Is(err, protocol.ErrWindowTaken), errors.Is(err, os.ErrNotExist):
		return say("that session was just brought back in another window")
	case err != nil:
		return say("the last session could not be brought back, and is still kept: " + err.Error())
	}
	return say("↻ this is your last session again, cut off " + sessionSays(o, time.Now()))
}

// takeOver makes window's session this window's and shows its chat. When it
// fails, this window's own chat is as it was and the session can still be claimed.
func (m *chatModel) takeOver(window string) error {
	dir, err := windowsDir(m.workspaceRoot)
	if err != nil {
		return err
	}
	claim, err := protocol.ClaimWindow(dir, window)
	if err != nil {
		return err
	}
	mine := daemonWindowID()
	setDaemonWindowID(window)
	resp, err := sendHistory(m.clientName, protocol.HistoryRequest{Action: protocol.HistoryCurrent, Workspace: m.workspaceRoot})
	if err != nil {
		setDaemonWindowID(mine)
		claim.Release()
		return err
	}

	// The chat that was on screen goes, as any chat /resume replaces does. Best
	// effort: what is left behind is no one's, and the daemon sweeps it.
	_, _ = withDeadline(freshChatTimeout, func() (string, error) { return requestWindowReset(mine, m.clientName) })
	editapply.UnpinBackupSessions(m.workspaceRoot, mine)
	closeWindow()
	windowHeld = claim

	m.showResumed(resp)
	m.remarkReviews(window)
	return nil
}

// remarkReviews gives each question its reviews' backup sessions again
// (rewind.go), which only the window that was cut off knew. The pins on disk say
// which sessions were its own; a review follows the exchange it reviews and comes
// before the next, so its time says which question. What a command or auto-approve
// changed is left out: the daemon finds those itself. Without an answer the chat
// is back all the same, and its reviewed edits stay as they are.
func (m *chatModel) remarkReviews(window string) {
	pinned := editapply.PinnedSessions(m.workspaceRoot, window)
	if len(pinned) == 0 {
		return
	}
	pinnedRoot = m.workspaceRoot // so leaving on purpose lets them go
	resp, err := sendHistory(m.clientName, protocol.HistoryRequest{Action: protocol.HistoryRewind, Workspace: m.workspaceRoot,
		HistoryRequestExtras: protocol.HistoryRequestExtras{Rewind: &protocol.RewindRequest{List: true}}})
	if err != nil || resp.Rewind == nil {
		return
	}
	questions := resp.Rewind.Questions // newest first
	for _, p := range pinned {
		if p.Command {
			continue
		}
		for i, q := range questions {
			at, err := time.Parse(time.RFC3339Nano, q.At)
			if err != nil || at.After(p.At) {
				continue
			}
			if a := rewindAnchor(m.turns, questions, i+1); a >= 0 {
				if m.turns[a].mark == nil {
					m.turns[a].mark = &rewindMark{}
				}
				m.turns[a].mark.sessions = append(m.turns[a].mark.sessions, p.Dir)
			}
			break
		}
	}
}
