package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"mochiii/protocol"
)

// sizeStop is the daemon saying a turn stopped at a limit a new turn carries on from.
func sizeStop(continuable bool) incompleteMsg {
	return incompleteMsg{info: &protocol.IncompleteInfo{Reason: protocol.IncompleteAgentBudget,
		Detail: "this task ran out of time before finishing", Continuable: continuable}}
}

// endStopped ends the turn in flight the way the daemon ends a stopped one.
func endStopped(t *testing.T, m chatModel, continuable bool) chatModel {
	t.Helper()
	m = queueSend(t, m, sizeStop(continuable))
	return queueSend(t, m, streamDoneMsg{})
}

func systemLinesWith(m chatModel, part string) int {
	n := 0
	for _, tn := range m.turns {
		if tn.role == roleSystem && strings.Contains(tn.text, part) {
			n++
		}
	}
	return n
}

// THE CASE (owner, 2026-12-22): with auto-approve on, a turn that stopped at
// a size limit is carried on by itself -- "continue" sent as a new turn, said
// so above it -- and what the person is writing stays in the prompt.
//
// Neuter checks: drop the carryAfterUpdate call in Update (nothing is sent);
// send without the autoApprove check (the next test fails).
func TestAStoppedTurnIsCarriedOnWhileAutoApproveIsOn(t *testing.T) {
	m := inFlight(t)
	m.autoApprove = true
	m = typeText(m, "a draft")
	m = endStopped(t, m, true)
	got := queuedSentTurns(m)
	if len(got) != 2 || got[1] != carryOnPrompt {
		t.Fatalf("sent %q, want the question then %q", got, carryOnPrompt)
	}
	if !m.turnInFlight() {
		t.Errorf("the carried-on turn is not in flight (state %v)", m.state)
	}
	if systemLinesWith(m, "carrying on by itself (1 of 5)") != 1 {
		t.Error("no line says the turn was carried on, and which time")
	}
	if m.input.Value() != "a draft" {
		t.Errorf("the draft became %q", m.input.Value())
	}
}

// Off, nothing is sent: a line says how to go on.
func TestNothingIsCarriedOnWithAutoApproveOff(t *testing.T) {
	m := endStopped(t, inFlight(t), true)
	if got := queuedSentTurns(m); len(got) != 1 {
		t.Fatalf("sent %q with auto-approve off", got)
	}
	if systemLinesWith(m, "type continue to carry it on") != 1 {
		t.Error("no line says how to carry the task on")
	}
}

// A stop the daemon did not mark -- a model going in circles, a spending
// limit -- is not carried on.
func TestAStopThatIsNotContinuableIsNotCarriedOn(t *testing.T) {
	m := inFlight(t)
	m.autoApprove = true
	m = endStopped(t, m, false)
	if got := queuedSentTurns(m); len(got) != 1 {
		t.Fatalf("sent %q after a stop that cannot be carried on", got)
	}
	if systemLinesWith(m, "type continue") != 0 {
		t.Error("a stop that cannot be carried on was offered as one")
	}
}

// esc stops a turn, and a stopped turn is never carried on -- not even when
// the daemon had already said it could be.
func TestAnInterruptedTurnIsNotCarriedOn(t *testing.T) {
	m := inFlight(t)
	m.autoApprove = true
	m = queueSend(t, m, sizeStop(true))
	m = queueSend(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.turnInFlight() {
		t.Fatalf("esc did not stop the turn (state %v)", m.state)
	}
	m = queueSend(t, m, streamDoneMsg{}) // a late Done from the abandoned stream
	if got := queuedSentTurns(m); len(got) != 1 {
		t.Fatalf("sent %q after the person stopped the turn", got)
	}
}

// Carrying on is bounded: after maxCarryOn turns for one question it stops
// and says so. A question the person sends counts afresh.
func TestCarryingOnIsBounded(t *testing.T) {
	m := inFlight(t)
	m.autoApprove = true
	for range maxCarryOn {
		m = endStopped(t, m, true)
	}
	if got := len(queuedSentTurns(m)); got != 1+maxCarryOn {
		t.Fatalf("%d turns sent, want the question and %d carried on", got, maxCarryOn)
	}
	m = endStopped(t, m, true)
	if got := len(queuedSentTurns(m)); got != 1+maxCarryOn {
		t.Fatalf("carried on past the bound: %d turns sent", got)
	}
	if systemLinesWith(m, fmt.Sprintf("carried this task on %d times", maxCarryOn)) != 1 {
		t.Error("the bound was reached without a word")
	}
	if m.turnInFlight() {
		t.Error("a turn is in flight after the bound")
	}

	m = typeText(m, "next question")
	m, _ = pressEnter(m)
	m = endStopped(t, m, true)
	if systemLinesWith(m, fmt.Sprintf("carrying on by itself (1 of %d)", maxCarryOn)) != 2 {
		t.Error("the person's new question did not start its own count")
	}
}

// A question the person queued goes first, and ends the carrying on.
func TestAQueuedQuestionGoesBeforeCarryingOn(t *testing.T) {
	m := inFlight(t)
	m.autoApprove = true
	m = typeText(m, "second")
	m, _ = pressEnter(m)
	m = endStopped(t, m, true)
	got := queuedSentTurns(m)
	if len(got) != 2 || got[1] != "second" {
		t.Fatalf("sent %q, want the queued question next", got)
	}
	// Stopped, the queued question's turn is not followed by the carrying on
	// it went ahead of.
	m = queueSend(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m = queueSend(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	if got := queuedSentTurns(m); len(got) != 2 || m.turnInFlight() {
		t.Fatalf("carried on after the person stopped their queued question: %q", got)
	}
}

// Auto-approve turned off while the carrying on waits -- for a review of
// MOCHIII.md, say, which auto-approve leaves to the person -- sends nothing.
// The wait is held here by a compaction, which holds a send the same way.
func TestAutoApproveTurnedOffBeforeTheSendSendsNothing(t *testing.T) {
	m := inFlight(t)
	m.autoApprove = true
	m = queueSend(t, m, sizeStop(true))
	m.compacting = true // held, as an open review would hold it
	m = queueSend(t, m, streamDoneMsg{})
	if got := queuedSentTurns(m); len(got) != 1 || !m.carry.ready {
		t.Fatalf("precondition: the send is not held (sent %q, ready %v)", got, m.carry.ready)
	}
	m.compacting, m.autoApprove = false, false
	m = queueSend(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	if got := queuedSentTurns(m); len(got) != 1 {
		t.Fatalf("sent %q after auto-approve was turned off", got)
	}
}
