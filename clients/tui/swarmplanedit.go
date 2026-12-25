package tui

import (
	"fmt"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// THE PLAN CARD'S KEYS (S6). A swarm's plan is asked as an approval question
// (ApprovalExtras.SwarmPlan), but it is not a tool call: enter starts the
// swarm and is its grant, e writes what should change, esc drops the plan.
//
//   - enter is held to the same care as a / s (promptguard.go): the whole plan
//     read, the card on screen long enough, nothing typed just before. It
//     starts every unit at once, so it must never be the end of a sentence
//     typed into what the person took for the prompt.
//   - e opens a one-line editor where the prompt was. Its enter sends a no
//     carrying the change (protocol.SwarmPlanAnswer): the master plans again
//     with it. That is the safe direction -- nothing starts -- so it needs no
//     guard beyond the deliberate e that opened it. esc goes back to the card,
//     keeping what was written.
//   - esc and n drop the plan: a plain no, and the swarm ends with nothing
//     started. q still stops the whole turn, as at every question.
//   - y, a and s do nothing here: a, "yes for the turn", and s, "yes while the
//     spec is active", mean nothing for a plan, and a stray y should not be the
//     one key that starts four agents.
//
// The hooks in chat.go and stream.go replace lines in place (the retrieval
// eval reads both).

const (
	swarmPlanKeys     = "enter start · e change the plan · esc drop it"
	swarmPlanEditKeys = "enter send the change · esc back to the plan"
	swarmPlanEditHint = "what should change? "

	// reviseDecisionPrefix marks a plan card's no that carries a change, on
	// its way to the stream goroutine (askForApprovalTraced), the way
	// autoDecisionPrefix marks auto-approve's yes.
	reviseDecisionPrefix = "revise:"
)

// swarmPlanEdit is the change being written to one plan card.
type swarmPlanEdit struct {
	callID string // the card it is for: a new card starts empty
	open   bool   // the editor is showing
	note   []rune
}

// onPlanCard reports whether the question waiting is a swarm's plan.
func (m chatModel) onPlanCard() bool {
	return m.state == stateToolApproval && m.pendingApproval != nil && m.pendingApproval.SwarmPlan != nil
}

// editingPlan reports whether the plan card's editor is open.
func (m chatModel) editingPlan() bool {
	return m.onPlanCard() && m.swarm.edit.open && m.swarm.edit.callID == m.pendingApproval.CallID
}

// swarmPlanKey takes a key meant for the plan card, and reports whether it
// did. Every other question's keys, and the scroll keys, are left to
// handleApprovalKey.
func (m *chatModel) swarmPlanKey(msg tea.KeyMsg) bool {
	if !m.onPlanCard() {
		return false
	}
	if m.editingPlan() {
		return m.swarmPlanEditKey(msg)
	}
	switch msg.String() {
	case "enter":
		if m.settled(true) && m.approvalUnread() == 0 {
			m.answerPlan(protocol.ApprovalApprove, "")
		}
		return true
	case "e":
		if m.mayAnswer(msg, false) {
			if m.swarm.edit.callID != m.pendingApproval.CallID {
				m.swarm.edit = swarmPlanEdit{callID: m.pendingApproval.CallID}
			}
			m.swarm.edit.open = true
		}
		return true
	case "n":
		if m.mayAnswer(msg, false) {
			m.answerPlan(protocol.ApprovalDeny, "")
		}
		return true
	case "esc":
		m.answerPlan(protocol.ApprovalDeny, "")
		return true
	case "y", "a", "s":
		return true
	}
	return false
}

// swarmPlanEditKey is a key typed into the plan card's editor. The scroll
// keys still move through the plan, which stays on screen above it.
func (m *chatModel) swarmPlanEditKey(msg tea.KeyMsg) bool {
	e := &m.swarm.edit
	switch msg.Type {
	case tea.KeyUp, tea.KeyDown, tea.KeyPgUp, tea.KeyPgDown:
		return false
	case tea.KeyEsc:
		e.open = false
	case tea.KeyEnter:
		if note := cleanPlanChange(string(e.note)); note != "" {
			m.answerPlan(protocol.ApprovalDeny, note)
		}
	case tea.KeyBackspace:
		if len(e.note) > 0 {
			e.note = e.note[:len(e.note)-1]
		}
	case tea.KeyCtrlU:
		e.note = nil
	case tea.KeyCtrlW:
		e.note = []rune(strings.TrimRightFunc(strings.TrimRightFunc(string(e.note), unicode.IsSpace),
			func(r rune) bool { return !unicode.IsSpace(r) }))
	case tea.KeySpace:
		e.note = appendPlanChange(e.note, []rune{' '})
	case tea.KeyRunes:
		e.note = appendPlanChange(e.note, msg.Runes)
	}
	return true
}

// appendPlanChange adds typed or pasted runes to a change, as one line and no
// longer than the daemon keeps.
func appendPlanChange(note, add []rune) []rune {
	for _, r := range add {
		if len(note) >= protocol.SwarmReviseMax {
			break
		}
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		if unicode.IsControl(r) || sanBidiControl(r) {
			continue
		}
		note = append(note, r)
	}
	return note
}

// cleanPlanChange is a change as it is sent: one line, its spaces collapsed.
func cleanPlanChange(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// answerPlan answers the plan card, writes what was decided into the chat,
// and goes back to the stream. A note makes the no a request to plan again.
func (m *chatModel) answerPlan(decision, note string) {
	if m.approvalReply == nil {
		return
	}
	reply := decision
	if note != "" {
		reply = reviseDecisionPrefix + note
	}
	m.approvalReply <- reply // buffered, one send: cannot block (answerApproval)
	m.appendTurn(approvalTurn(swarmPlanOutcome(*m.pendingApproval.SwarmPlan, decision, note)))
	m.pendingApproval, m.approvalReply = nil, nil
	m.swarm.edit = swarmPlanEdit{}
	m.state = stateStreaming
	m.refreshViewport()
}

// swarmPlanOutcome is the chat's record of what was decided about a plan.
func swarmPlanOutcome(p protocol.SwarmPlan, decision, note string) string {
	switch {
	case decision == protocol.ApprovalApprove:
		return fmt.Sprintf("✓ started the swarm: %d unit%s", len(p.Units), plural(len(p.Units)))
	case note != "":
		return "✎ asked for a new plan: " + sanitizeText(note)
	default:
		return "✗ dropped the swarm's plan; nothing was started"
	}
}

// approvalBottom is the prompt box under a question, and its key line: the
// plan card's own keys, or its editor, or any other question's keys as
// before.
func (m chatModel) approvalBottom(keys string) (bottom, help string) {
	if !m.onPlanCard() {
		return m.promptBox(renderKeys(m.approvalKeysLine(keys, "n no · esc stop"))), ""
	}
	if !m.editingPlan() {
		return m.promptBox(renderKeys(m.approvalKeysLine(swarmPlanKeys, "e change · esc drop"))), ""
	}
	return m.promptBox(m.planEditorLine()), renderKeys(swarmPlanEditKeys)
}

// planEditorLine is the editor's one row: the hint, then the end of what was
// written when it is wider than the box, then the cursor.
func (m chatModel) planEditorLine() string {
	note := sanitizeText(string(m.swarm.edit.note))
	room := m.promptWidth() - promptBoxSides - ansi.StringWidth(swarmPlanEditHint) - 1
	if room < 1 {
		room = 1
	}
	if w := ansi.StringWidth(note); w > room {
		note = "…" + ansi.TruncateLeft(note, w-room+1, "")
	}
	return inkNoteStyle.Render(swarmPlanEditHint) + note + "▏"
}

// splitRevision takes a plan change off a decision on its way to the wire: a
// no, and what it asks to change; any other decision as it came.
func splitRevision(decision string) (string, string) {
	if note, ok := strings.CutPrefix(decision, reviseDecisionPrefix); ok {
		return protocol.ApprovalDeny, note
	}
	return decision, ""
}

// withRevision is the answer to write: a plan change rides on the no as
// protocol.SwarmPlanAnswer, and every other answer is written as it was.
func withRevision(revise string, resp protocol.ToolApprovalResponse) any {
	if revise == "" {
		return resp
	}
	return protocol.SwarmPlanAnswer{ToolApprovalResponse: resp, Revise: revise}
}
