package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// WHAT IS ASKED ABOUT IS WHAT WAS SHOWN.
//
// THE DEFECT (FOUND 2026-10-12, reproduced by approvalview_test.go before any
// of this existed). The approval panel is the last thing in the transcript, and
// the view followed the transcript to its bottom. A call whose arguments wrapped
// to more lines than the terminal has was therefore asked about with its tool
// name and its first arguments above the top of the screen: 24 rows of the tail
// of some `content`, then "y yes". The panel's own promise -- "nothing is
// truncated: the approval binds to a digest of all of it, so all of it is
// shown" -- was true of the string and false of the screen, and no key scrolled.
//
// Two more ways to the same place. A question that arrived while the user was
// scrolled back was not on screen at all, because the view follows only for
// someone at the bottom. And who decides how long the arguments are is the
// model, which is the party the question exists to check.
//
// THE RULE NOW. A question is shown from its BEGINNING. If it does not fit, the
// arrow and page keys scroll it, and the key line says how many lines have not
// been on screen. Every answer works from the first screen. (A letter is held
// to promptguard.go's rule that typed text answers nothing; esc is not text and
// answers from the first frame.)
//
// UNTIL 2026-12-30 THE KEYS THAT AGREE DID NOTHING while any line was unread.
// The owner took that out: y on a 282-line new file read as a broken key. What
// it cost is that a yes can now be given to lines nobody scrolled to, which is
// why the count of them stays beside the y. The one question still held to it
// is a swarm's plan card (swarmplanedit.go): its enter starts every unit.
//
// THE EDIT REVIEW IS THE SAME QUESTION AND GETS THE SAME RULE (2026-10-13). Its
// diff was also the last thing in the transcript, so a long edit was put to
// the user as its last screenful and "y apply": which file, which lines and
// what was being removed had scrolled away. An edit is backed up and can be
// undone, which makes agreeing to one unread cheaper than agreeing to a
// command -- not different in kind. So everything below serves both: "the
// question" is the pending tool call, or the edit under review.

// approvalReading is how much of the pending question has been shown.
type approvalReading struct {
	// of is the question being read -- the pending approval request, or the
	// prepared edit under review -- and nil when there is none. Compared by
	// identity: each call, and each edit of a review, is a new pointer.
	of any
	// width and height are the viewport it was laid out for. A resize rewraps
	// the question, so the reading starts again.
	width, height int
	// top is the question's first line in the viewport's content, and lines how
	// many it takes there.
	top, lines int
	// shownTo is the last content line shown WITHOUT A GAP since top; top-1
	// when nothing has been. A jump to the end leaves a gap and moves nothing:
	// the lines skipped were never on screen.
	shownTo int
}

// trackApprovalReading is called whenever the viewport's content was set. A new
// question, or one rewrapped by a resize, is put at the top of the screen (or
// the view at the bottom, when the whole question fits above it); after that
// the view is left where the user put it and only what it shows is recorded.
func (m *chatModel) trackApprovalReading() {
	// Not before the terminal's size is known: there is no screen yet for
	// anything to be off, and a viewport of height zero would call every
	// question unread. The first WindowSizeMsg arrives before any turn can.
	of, panel := m.pendingQuestion()
	if of == nil || !m.ready {
		// A question that has just been answered leaves the view wherever it
		// was being read. What comes next -- the stream resuming, the review's
		// summary -- is at the bottom, so that is where the view goes back to.
		if m.approvalRead.of != nil {
			m.viewport.GotoBottom()
		}
		m.approvalRead = approvalReading{}
		return
	}
	lines := strings.Count(wrapToWidth(panel, m.viewport.Width), "\n") + 1

	r := &m.approvalRead
	if r.of != of || r.width != m.viewport.Width || r.height != m.viewport.Height || r.lines != lines {
		top := m.viewport.TotalLineCount() - lines
		*r = approvalReading{
			of: of, width: m.viewport.Width, height: m.viewport.Height,
			top: top, lines: lines, shownTo: top - 1,
		}
		if lines > m.viewport.Height {
			m.viewport.SetYOffset(top)
		} else {
			m.viewport.GotoBottom()
		}
	}
	m.noteApprovalShown()
}

// pendingQuestion is the question in front of the user, and the panel that asks
// it -- exactly as refreshViewport draws it, so the lines counted here are the
// lines on screen. Nil when nothing is being asked.
func (m chatModel) pendingQuestion() (of any, panel string) {
	switch {
	case m.state == stateToolApproval && m.pendingApproval != nil:
		return m.pendingApproval, renderApprovalPanel(*m.pendingApproval, m.viewport.Width)
	case m.state == stateEditReview && m.reviewPrepared != nil:
		return m.reviewPrepared, renderReviewPanel(m.workspaceRoot, m.reviewIndex, len(m.reviewBlocks), m.reviewPrepared, m.viewport.Width)
	}
	return nil, ""
}

// noteApprovalShown records what the viewport is showing now. Called after
// anything that can move it: a key, the mouse wheel, a repaint.
func (m *chatModel) noteApprovalShown() {
	r := &m.approvalRead
	if r.of == nil {
		return
	}
	first := m.viewport.YOffset
	last := first + m.viewport.Height - 1
	if first <= r.shownTo+1 && last > r.shownTo {
		r.shownTo = last
	}
}

// approvalUnread is how many lines of the pending question have not been on
// screen yet. Zero when there is no question, or all of it has been shown.
func (m chatModel) approvalUnread() int {
	r := m.approvalRead
	if r.of == nil {
		return 0
	}
	if unread := r.top + r.lines - 1 - r.shownTo; unread > 0 {
		return unread
	}
	return 0
}

// approvalScrollKey scrolls the question for the four keys that move through
// text and reports whether it took the key. Only named keys: the viewport's own
// bindings include j, k, f, b, u, d and space, and a letter typed at a security
// question must never turn out to have been a command.
func (m *chatModel) approvalScrollKey(msg tea.KeyMsg) bool {
	switch msg.Type {
	case tea.KeyUp:
		m.viewport.ScrollUp(1)
	case tea.KeyDown:
		m.viewport.ScrollDown(1)
	case tea.KeyPgUp:
		m.viewport.PageUp()
	case tea.KeyPgDown:
		m.viewport.PageDown()
	default:
		return false
	}
	m.noteApprovalShown()
	return true
}

// approvalTitle heads the card a tool call is asked about in.
const approvalTitle = "Approval needed"

// approvalKeysLine is the key line under a pending question: the keys that
// answer it and, while part of it is below the screen, how many lines are.
//
// THE COUNT COMES LAST, because a line wider than the prompt box is cut at the
// edge and the answers must survive that. The spec grant's words are shortened
// beside it, so that all of it fits 80 columns.
func (m chatModel) approvalKeysLine(keys string) string {
	unread := m.approvalUnread()
	if unread == 0 {
		return keys
	}
	keys = strings.Replace(keys, "while this spec is active", "for this spec", 1)
	return fmt.Sprintf("%s · ↓ %d more line%s", keys, unread, plural(unread))
}

// planKeysLine is the key line under a swarm's plan card, whose enter does
// nothing until the whole plan has been on screen: until then it says how to
// read on, and the keys that do not start the swarm.
func (m chatModel) planKeysLine() string {
	unread := m.approvalUnread()
	if unread == 0 {
		return swarmPlanKeys
	}
	return fmt.Sprintf("↓ PgDn to read on · %d more line(s) before enter · e change · esc drop", unread)
}
