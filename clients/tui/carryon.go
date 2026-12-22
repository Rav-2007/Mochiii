package tui

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
)

// A TASK BIGGER THAN ONE TURN IS CARRIED ON (owner, 2026-12-22, a Windows
// screenshot: eight files written, "this task ran out of time before
// finishing", and the prompt back with the task a third done -- "the agent
// must do its task").
//
// A turn has limits on its size -- its time, its steps, its tokens, how much it
// reads -- so that one question cannot run away. The daemon now says when a
// turn stopped at one of those while working in an ordinary turn
// (protocol.IncompleteInfo.Continuable; never for a model going in circles, a
// spending limit, a stop, or a plan, spec or long-task turn). While
// auto-approve is on -- the owner's "pure automation without human
// intervention" (autoapprove.go) -- the terminal then does what a patient
// person would: once the turn's edits are applied, it sends "continue", up to
// maxCarryOn times for one question. That arm measured best in Round 4 (a
// single agent and a person typing continue, 4/6, against long tasks' 3/6).
//
// Each carry-on is an ordinary new turn: it is drawn as one, with a line
// above it that says it was not typed, it starts from the files as they now
// are, and esc stops it as it stops any turn -- a stopped turn is never
// carried on. A question the person queued goes first, and ends the carrying
// on. With auto-approve off nothing is sent; a line says how to go on.
//
// Kept out of chat.go for the reason queue.go gives (the retrieval eval's
// windows); Update (inline.go) calls it after every message it cares about.

// maxCarryOn is the most turns one question is carried on by itself: with the
// default turn limits, about an hour and fifty model calls in all. The
// session's and the day's spending limits still stop it sooner.
const maxCarryOn = 5

// carryOnPrompt is what is sent, as a person would type it.
const carryOnPrompt = "continue — carry the task on from where you stopped"

// carryOnState is where carrying on stands.
type carryOnState struct {
	// due: the turn in flight said it stopped at a limit a new turn carries on
	// from. Taken when its Done arrives; an interrupt sends no Done.
	due bool
	// ready: that turn has ended, and the next one is sent once its edits are
	// applied and the prompt is free.
	ready bool
	// ours: the turn in flight was sent by carrying on, not by the person.
	ours bool
	// runs is how many times the person's last question has been carried on.
	runs int
}

// carryHasWork reports whether carryAfterUpdate could change anything: false
// for every streamed token, which must not pay for it.
func (m chatModel) carryHasWork(msg tea.Msg) bool {
	if m.carry.ready {
		return true
	}
	switch msg.(type) {
	case incompleteMsg, streamDoneMsg, streamErrMsg:
		return true
	}
	return false
}

// carryAfterUpdate runs after Update has handled msg (inline.go). live is
// whether a stream was being read before msg, so a message from an abandoned
// stream changes nothing. It reports whether m changed.
func (m *chatModel) carryAfterUpdate(msg tea.Msg, live bool, cmd *tea.Cmd) bool {
	changed := false
	switch msg := msg.(type) {
	case incompleteMsg:
		if live {
			m.carry.due = msg.info != nil && msg.info.Continuable
			changed = true
		}
	case streamErrMsg:
		m.carry = carryOnState{runs: m.carry.runs}
		changed = true
	case streamDoneMsg:
		if live {
			if !m.carry.ours {
				m.carry.runs = 0 // the person's own question: it starts its count afresh
			}
			m.carry.ready, m.carry.due, m.carry.ours = m.carry.due, false, false
			changed = true
			if m.carry.ready && !m.autoApprove {
				m.carry.ready = false
				m.appendTurn(turn{role: roleSystem, text: "↳ type continue to carry it on — with auto-approve on " +
					"(ctrl+space), Mochiii carries on by itself"})
				m.refreshViewport()
			}
		}
	}
	if !m.carry.ready {
		return changed
	}
	if m.turnInFlight() {
		// Carrying on sends only from an idle prompt, so a turn in flight now
		// is one the person sent, or their queue did: theirs goes instead.
		m.carry.ready = false
		return true
	}
	return m.sendCarryOn(cmd) || changed
}

// sendCarryOn sends "continue" once the prompt is free, and reports whether it
// changed m.
func (m *chatModel) sendCarryOn(cmd *tea.Cmd) bool {
	switch {
	case m.state == stateError || !m.autoApprove:
		m.carry.ready = false
		return true
	case len(m.queue.items) > 0 && !m.queue.paused:
		m.carry.ready = false // a question the person queued goes first (queue.go)
		return true
	case m.state != stateIdle || !m.mentionOpen() || m.compacting:
		return false // a review or a question is open: sent once it is answered
	}
	m.carry.ready = false
	if m.carry.runs >= maxCarryOn {
		m.appendTurn(turn{role: roleSystem, text: fmt.Sprintf("↳ not carried on: Mochiii has carried this task on "+
			"%d times by itself — type continue to go on", maxCarryOn)})
		m.refreshViewport()
		return true
	}
	m.carry.runs++
	m.appendTurn(turn{role: roleSystem, text: fmt.Sprintf("%s carrying on by itself (%d of %d): the last turn "+
		"stopped at a limit with the task unfinished · esc stops", autoMarkOn, m.carry.runs, maxCarryOn)})
	// What is being written stays where it is, as when a queued question goes.
	draft, draftChips := m.input.Value(), m.images.chips
	m.input.SetValue(carryOnPrompt)
	m.images.chips = nil
	next, sent := m.startTurn()
	if nm, ok := next.(chatModel); ok {
		*m = nm
	}
	m.carry.ours = m.turnInFlight()
	m.input.SetValue(draft)
	m.input.CursorEnd()
	m.images.chips = append(m.images.chips, draftChips...)
	m.resizeViewport()
	*cmd = tea.Batch(*cmd, sent)
	return true
}
