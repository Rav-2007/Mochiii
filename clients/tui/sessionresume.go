package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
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
	if o.Unfinished {
		s += " (not finished)"
	}
	if o.Unreviewed > 0 {
		s += fmt.Sprintf(" · %d edit%s not reviewed", o.Unreviewed, plural(o.Unreviewed))
	}
	return s
}

// resumeCutOff is /resume last. ok is false when arg is not for it: another word,
// or "last" with nothing cut off and a saved chat of that name.
func (m chatModel) resumeCutOff(arg string) (next tea.Model, cmd tea.Cmd, ok bool) {
	if !strings.EqualFold(strings.TrimSpace(arg), lastSession) {
		return m, nil, false
	}
	say := func(text string) (tea.Model, tea.Cmd, bool) {
		m.appendTurn(turn{role: roleSystem, text: text})
		m.resizeViewport()
		m.refreshViewport()
		return m, nil, true
	}
	resp, err := sendHistory(m.clientName, protocol.HistoryRequest{Action: protocol.HistoryCutOff, Workspace: m.workspaceRoot})
	o := resp.Session
	if err != nil || o == nil {
		if id, _ := m.chatIDFor(arg, false); id != "" {
			return m, nil, false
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
	kept, err := m.takeOver(o.Window)
	switch {
	case errors.Is(err, protocol.ErrWindowTaken), errors.Is(err, os.ErrNotExist):
		return say("that session was just brought back in another window")
	case err != nil:
		return say("the last session could not be brought back, and is still kept: " + err.Error())
	}
	note := "↻ this is your last session again, cut off " + sessionSays(o, time.Now())
	if o.Unfinished {
		note += "\n  its last question was not finished, and is not asked again by itself -- type continue to go on with it"
	}
	next, cmd = m.reviewKept(note, kept)
	return next, cmd, true
}

// takeOver makes window's session this window's and shows its chat. When it
// fails, this window's own chat is as it was and the session can still be claimed.
// It returns what the daemon kept beside the chat: edits nobody has reviewed.
func (m *chatModel) takeOver(window string) (kept protocol.HistoryExtras, err error) {
	dir, err := windowsDir(m.workspaceRoot)
	if err != nil {
		return kept, err
	}
	claim, err := protocol.ClaimWindow(dir, window)
	if err != nil {
		return kept, err
	}
	mine := daemonWindowID()
	setDaemonWindowID(window)
	resp, err := sendHistory(m.clientName, protocol.HistoryRequest{Action: protocol.HistoryCurrent, Workspace: m.workspaceRoot,
		HistoryRequestExtras: protocol.HistoryRequestExtras{Unreviewed: true}})
	if err != nil {
		setDaemonWindowID(mine)
		claim.Release()
		return kept, err
	}

	// The chat that was on screen goes, as any chat /resume replaces does. Best
	// effort: what is left behind is no one's, and the daemon sweeps it.
	_, _ = withDeadline(freshChatTimeout, func() (string, error) { return requestWindowReset(mine, m.clientName) })
	editapply.UnpinBackupSessions(m.workspaceRoot, mine)
	closeWindow()
	windowHeld = claim

	m.showResumed(resp)
	m.remarkReviews(window)
	return resp.HistoryExtras, nil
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

// reviewKept says note and, when the daemon kept edits nobody has reviewed, puts
// them in the ordinary review: each is checked against the file as it is now, and
// nothing is written without a yes.
func (m chatModel) reviewKept(note string, kept protocol.HistoryExtras) (tea.Model, tea.Cmd) {
	if n := len(kept.Unreviewed); n > 0 {
		note += fmt.Sprintf("\n  %d edit%s it had made for you to review:", n, plural(n))
	}
	if kept.UnreviewedLost {
		note += "\n  some of its edits were too large to keep"
	}
	if note = strings.TrimSpace(note); note != "" {
		m.appendTurn(turn{role: roleSystem, text: note})
	}
	m.resizeViewport()
	m.refreshViewport()
	if len(kept.Unreviewed) == 0 {
		return m, nil
	}
	m.gotDaemonProposals = true // so the end of the review is reported
	return m.startReview(blocksFromWire(kept.Unreviewed))
}

// THE BACKGROUND SERVICE CAN CRASH WITH THE TERMINAL STILL OPEN. No Done comes then,
// which used to read as the end of the answer: half an answer stood as a whole one,
// and edits filed with a tool were lost without a word. The service is started again
// now, as the next question would have done, and asked what it had kept of the
// exchange. Nothing is asked of the model.

// errDaemonStopped is an answer that ended with no Done.
var errDaemonStopped = errors.New("Mochiii's background service stopped while it was answering")

// cutOffReason is why the answer that was streaming stops where it does.
func (e streamErrMsg) cutOffReason() string {
	if e.lost {
		return protocol.IncompleteInterrupted
	}
	return protocol.IncompleteProviderError
}

// recoverLostTurn gives the prompt back and, when an answer was lost, asks the
// service what it kept.
func (m chatModel) recoverLostTurn(lost bool) (tea.Model, tea.Cmd) {
	focus := m.input.Focus()
	if !lost || !m.chatSync {
		return m, focus
	}
	m.lostTurn, m.chatRev, m.chatQuiet = true, "", true
	return m, tea.Batch(focus, askWhatWasKept(m.clientName, m.workspaceRoot))
}

func askWhatWasKept(clientName, root string) tea.Cmd {
	return func() tea.Msg {
		req := protocol.HistoryRequest{Action: protocol.HistoryCurrent, Workspace: root,
			HistoryRequestExtras: protocol.HistoryRequestExtras{Unreviewed: true}}
		resp, err := sendHistory(clientName, req)
		if foundNoDaemon(err) && wakeDaemon(clientName) == nil {
			resp, err = sendHistory(clientName, req)
		}
		return chatCaughtUpMsg{resp: resp, err: err, lost: true, now: true}
	}
}

// showLostTurn shows what was kept of an exchange that lost its answer. Right after
// it, the transcript already shows the exchange, so only the chat's revision is
// taken; later, after another question, the chat is fetched as any other time.
func (m chatModel) showLostTurn(msg chatCaughtUpMsg) (tea.Model, tea.Cmd) {
	m.lostTurn = false
	note := ""
	if msg.now {
		m.chatRev, m.chatQuiet = msg.resp.ChatRevision, false
		m.state, m.statusErr = stateIdle, ""
		note = "↻ Mochiii's background service is running again. The question above is kept as not finished -- "
		if m.taskRunning() { // its ledger is the checkpoint (task.go)
			m.taskStatus.State = protocol.TaskStateStopped
			note += "the task is saved: /task resume carries on"
		} else {
			note += "type continue to go on with it"
		}
	} else {
		m.adoptChat(msg.resp)
		if len(msg.resp.Unreviewed) > 0 {
			note = "↻ from the question that was cut off"
		}
	}
	return m.reviewKept(note, msg.resp.HistoryExtras)
}

// reportReviewed tells the daemon that the review of a turn's edits ended, so it
// stops keeping them; nil for edits it never sent. Its answer is not shown: at
// worst a later /resume last offers one of them again.
func (m chatModel) reportReviewed() tea.Cmd {
	if !m.gotDaemonProposals {
		return nil
	}
	clientName, root, send := m.clientName, m.workspaceRoot, reviewedSender
	return func() tea.Msg {
		_, _ = send(clientName, protocol.HistoryRequest{Action: protocol.HistoryReviewed, Workspace: root})
		return nil
	}
}

// reviewedSender makes the round trip; a variable so a test can watch it.
var reviewedSender = sendHistory
