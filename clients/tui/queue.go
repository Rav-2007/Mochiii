package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// QUESTIONS QUEUED WHILE AN ANSWER RUNS (owner, 2026-12-18: "I can't make a
// queue of questions").
//
// Until this, enter during a turn did nothing: startTurn returned at once for
// a turn in flight, and the question typed stayed in the prompt, or was lost
// when it was cleared. Now:
//
//   - enter while a turn runs puts the prompt -- and its picture chips, which
//     can be added while a turn runs too -- in a queue drawn above the prompt;
//   - when the turn ends with its answer (and any review of its edits is done),
//     the first queued question is sent as if typed then, and so on, one turn
//     at a time;
//   - a stop (esc, ctrl+c, or "stop" on an approval) or a failed turn sends
//     nothing more: the queue PAUSES. The first question comes back into an
//     empty prompt and the rest wait, drawn as paused, until the person sends
//     something themselves; after that answer they go on in order. Nothing
//     runs after a stop or a failure that the person did not send. (They are
//     not joined into the prompt: it is one line, so two questions would
//     become one.)
//   - backspace on an empty prompt takes the last queued question back into it.
//
// The state is a field of chatExtras and the keys come through copyview.go's
// keyOrCopyView, the send through inline.go's Update: chat.go must not grow
// (statusline.go says why).

// maxQueued is the most questions waiting at once.
const maxQueued = 8

// queuedQuestion is one question waiting for the turn in flight to end.
type queuedQuestion struct {
	text  string      // as typed, with its pictures' labels in front
	chips []imageChip // the pictures it carries
}

// questionQueue is the questions waiting, oldest first.
type questionQueue struct {
	items []queuedQuestion
	// paused is set by a stop or a failure: nothing is sent until the person
	// sends a question themselves.
	paused bool
}

// queueOpen reports whether the prompt is taking a question to queue: a turn
// is in flight and nothing else is asking.
func (m chatModel) queueOpen() bool {
	return m.turnInFlight() && !m.compacting && !m.quitChatArmed && !m.newChatArmed &&
		m.mcpPanel == nil && !m.instr.open() && m.pendingMCPAdd == nil
}

// composeOpen reports whether the prompt is being written: idle and free
// (mentionOpen), or queueing. Pictures may be added in both.
func (m chatModel) composeOpen() bool { return m.mentionOpen() || m.queueOpen() }

// queueKey takes the keys that are about the queue. done is false for every
// other key, which then goes on as it always did.
func (m chatModel) queueKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	// A STOP SENDS NOTHING MORE. Handed back before the key stops the turn:
	// the stop ends in the idle state, where the queue would otherwise send.
	stop := msg.Type == tea.KeyCtrlC || (msg.Type == tea.KeyEsc && !msg.Alt)
	if stop && len(m.queue.items) > 0 && (m.turnInFlight() || m.state == stateToolApproval) {
		m.queue.paused = true // before the key: its stop ends in the idle state, where the queue sends
		next, cmd := m.handleKey(msg)
		if nm, ok := next.(chatModel); ok {
			nm.pauseQueue("you stopped the turn") // said under the turn's own "stopped" line
			return nm, cmd, true
		}
		return next, cmd, true
	}
	switch {
	case msg.Type == tea.KeyEnter && !msg.Alt && m.queueOpen():
		if m.keyIsTypedPaste() {
			return m, nil, false // a pasted newline (typedpaste.go)
		}
		return m.queueThePrompt()
	case msg.Type == tea.KeyBackspace && m.composeOpen() && m.input.Value() == "" && len(m.images.chips) == 0 && len(m.queue.items) > 0:
		last := m.queue.items[len(m.queue.items)-1]
		m.queue.items = m.queue.items[:len(m.queue.items)-1]
		m.input.SetValue(last.text)
		m.input.CursorEnd()
		m.images.chips = last.chips
		m.resizeViewport()
		return m, nil, true
	}
	return m, nil, false
}

// queueThePrompt puts the prompt and its chips in the queue.
func (m chatModel) queueThePrompt() (tea.Model, tea.Cmd, bool) {
	// A partial command takes the highlighted match, as enter does when idle
	// (handleKey); one that needs arguments is filled in and waits for them.
	if matches := m.slashMatches(); len(matches) > 0 {
		idx := min(max(m.autocompleteIdx, 0), len(matches)-1)
		exact := lookupSlash(strings.ToLower(strings.TrimPrefix(m.input.Value(), "/"))) != nil
		if m.autocompletePicked || !exact {
			chosen := matches[idx]
			m.autocompleteIdx, m.autocompletePicked = 0, false
			if chosen.NeedsArgs {
				m.input.SetValue("/" + chosen.Name + " ")
				m.input.CursorEnd()
				m.resizeViewport()
				return m, nil, true
			}
			m.input.SetValue("/" + chosen.Name)
		}
	}
	m = m.labelImages(tea.KeyMsg{Type: tea.KeyEnter}) // the chips' labels in front (images.go)
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return m, nil, true
	}
	if verb, rest, ok := steerCommand(text); ok { // swarmsteer.go: it acts on the running swarm now, not after it
		m.input.SetValue("")
		m.resizeViewport()
		next, cmd := m.swarmSteer(verb, rest)
		return next, cmd, true
	}
	if len(m.queue.items) == maxQueued {
		m.appendTurn(turn{role: roleSystem, text: fmt.Sprintf("↳ not queued: at most %d questions wait at once", maxQueued)})
		m.refreshViewport()
		return m, nil, true
	}
	m.queue.items = append(m.queue.items, queuedQuestion{text: text, chips: m.images.chips})
	m.images.chips = nil
	m.input.SetValue("")
	m.resizeViewport()
	return m, nil, true
}

// pauseQueue stops the queue from sending and says why. The first question
// comes back into the prompt when nothing is being written there; the rest
// wait for the person's next question.
func (m *chatModel) pauseQueue(why string) {
	if len(m.queue.items) == 0 {
		return
	}
	m.queue.paused = true
	back := ""
	if strings.TrimSpace(m.input.Value()) == "" && len(m.images.chips) == 0 {
		first := m.queue.items[0]
		m.queue.items = m.queue.items[1:]
		m.input.SetValue(first.text)
		m.input.CursorEnd()
		m.images.chips = first.chips
		back = "the first queued question is back in the prompt"
	}
	var waits string
	switch n := len(m.queue.items); {
	case n == 1:
		waits = "the other waits until you send a question"
	case n > 1:
		waits = fmt.Sprintf("the other %d wait until you send a question", n)
	}
	switch {
	case back != "" && waits != "":
		back += "; " + waits
	case back == "":
		back = strings.Replace(waits, "the other", "the queued", 1)
		if len(m.queue.items) == 1 {
			back = "the queued question waits until you send a question"
		}
	}
	m.appendTurn(turn{role: roleSystem, text: "↳ " + why + ", so nothing more was sent: " + back})
	m.resizeViewport()
	m.refreshViewport()
}

// queueAfterUpdate runs after every update (inline.go). The prompt stays
// open while a turn runs -- the turn's start blurs it (chat.go), and until
// 2026-12-18 nothing typed during an answer reached it -- and a queued question
// is sent when its turn comes. changed reports whether m changed.
//
// wasIdle is whether the prompt was idle before this update: a turn in flight
// after it is one the person sent, which ends a pause. (A stop answered on an
// approval leaves its turn in flight until the daemon ends it, so "in flight"
// alone is not a send.)
//
// Update calls it only when queueHasWork says so: it takes m's address and
// focuses the input, so the compiler moves the model to the heap wherever it
// is called, and a streamed token must not pay for that.
func (m *chatModel) queueAfterUpdate(wasIdle bool, cmd *tea.Cmd) bool {
	changed := false
	if m.queue.paused && wasIdle && m.turnInFlight() {
		m.queue.paused = false // the person sent a question: the queue goes on after it
		changed = true
	}
	if m.queueOpen() && !m.input.Focused() {
		*cmd = tea.Batch(*cmd, m.input.Focus())
		changed = true
	}
	return m.sendQueued(cmd) || changed
}

// queueHasWork reports whether queueAfterUpdate could change anything: false
// for nearly every update, a streamed token included.
func (m chatModel) queueHasWork(wasIdle bool) bool {
	return (m.queue.paused && wasIdle) || (len(m.queue.items) > 0 && !m.queue.paused) ||
		(m.queueOpen() && !m.input.Focused())
}

// sendQueued: when the turn has ended with
// its answer and the prompt is free, the first queued question is sent; when
// it ended any other way, the queue comes back into the prompt. changed
// reports whether m changed.
func (m *chatModel) sendQueued(cmd *tea.Cmd) (changed bool) {
	if len(m.queue.items) == 0 || m.queue.paused {
		return false
	}
	switch m.state {
	case stateError:
		m.pauseQueue("the last question failed")
		return true
	case stateConnect, stateSetup:
		m.pauseQueue("a key is being asked for")
		return true
	case stateIdle:
		if !m.mentionOpen() || m.compacting {
			return false // something is asking first; sent once it is answered
		}
	default:
		return false // in flight, or an approval or a review of edits is open
	}
	q := m.queue.items[0]
	m.queue.items = m.queue.items[1:]
	// What is being written stays where it is.
	draft, draftChips := m.input.Value(), m.images.chips
	m.input.SetValue(q.text)
	m.images.chips = q.chips
	next, sent := m.startTurn()
	if nm, ok := next.(chatModel); ok {
		*m = nm
	}
	// Chips a command did not take stay for the next question, as when idle.
	m.input.SetValue(draft)
	m.input.CursorEnd()
	m.images.chips = append(m.images.chips, draftChips...)
	m.resizeViewport()
	*cmd = tea.Batch(*cmd, sent)
	return true
}

// queueAndChips draws the queue, then the picture chips, above the prompt,
// through the popup's place (mention.go's mentionPopup).
func (m chatModel) queueAndChips() (string, int) {
	chips, chipRows := m.imageChips()
	if len(m.queue.items) == 0 || !m.composeOpen() {
		return chips, chipRows
	}
	width := max(m.width-4, 10)
	var rows []string
	state := "queued"
	help := "  sent in turn as each answer ends · esc stops and pauses them · backspace on an empty prompt edits the last"
	if m.queue.paused {
		state = "paused"
		help = "  paused: they go on after your next question · backspace on an empty prompt edits the last"
	}
	for i, q := range m.queue.items {
		label := fmt.Sprintf("%s %d: ", state, i+1)
		text := strings.Join(strings.Fields(sanitizeText(q.text)), " ")
		rows = append(rows, "  "+accentStyle.Render(truncateToWidth(label+text, width)))
	}
	rows = append(rows, helpStyle.Render(truncateToWidth(help, width+2)))
	out := strings.Join(rows, "\n")
	if chips != "" {
		out += "\n" + chips
	}
	return out, len(rows) + chipRows
}
