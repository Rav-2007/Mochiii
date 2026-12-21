package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// queueSend sends any message and returns the model.
func queueSend(t *testing.T, m chatModel, msg tea.Msg) chatModel {
	t.Helper()
	next, _ := m.Update(msg)
	return next.(chatModel)
}

// inFlight is a model with one question sent and its answer running.
func inFlight(t *testing.T) chatModel {
	t.Helper()
	m := newTestModel()
	m = typeText(m, "first question")
	m, _ = pressEnter(m)
	if !m.turnInFlight() {
		t.Fatalf("precondition: the first question is not in flight (state %v)", m.state)
	}
	return m
}

// queuedSentTurns are the questions the transcript shows as sent.
func queuedSentTurns(m chatModel) []string {
	var out []string
	for _, tn := range m.turns {
		if tn.role == roleUser {
			out = append(out, tn.text)
		}
	}
	return out
}

// THE CASE (owner, 2026-12-18): enter while an answer runs queues the
// question; each is sent in order as the answer before it ends, and what is
// being written meanwhile stays in the prompt.
//
// Neuter checks: drop the queueKey call in keyOrCopyView (enter is dropped
// again); drop the sendQueued call in Update (nothing is sent); take the
// last item instead of the first.
func TestQuestionsQueuedWhileAnAnswerRunsAreSentInOrder(t *testing.T) {
	m := inFlight(t)
	m = typeText(m, "second")
	m, _ = pressEnter(m)
	m = typeText(m, "third")
	m, _ = pressEnter(m)
	if got := len(m.queue.items); got != 2 {
		t.Fatalf("%d questions queued, want 2", got)
	}
	if m.input.Value() != "" {
		t.Errorf("the prompt kept %q after queueing", m.input.Value())
	}
	if len(queuedSentTurns(m)) != 1 {
		t.Fatalf("a queued question was sent while the answer ran: %q", queuedSentTurns(m))
	}
	if popup, _ := m.renderSlashPopup(); !strings.Contains(popup, "queued 1: second") || !strings.Contains(popup, "queued 2: third") {
		t.Errorf("the queue is not drawn above the prompt:\n%s", popup)
	}

	m = typeText(m, "a draft")
	m = queueSend(t, m, streamDoneMsg{})
	if got := queuedSentTurns(m); len(got) != 2 || got[1] != "second" {
		t.Fatalf("after the first answer the transcript sent %q, want \"second\" next", got)
	}
	if !m.turnInFlight() || len(m.queue.items) != 1 {
		t.Errorf("state %v with %d queued, want the second in flight and one waiting", m.state, len(m.queue.items))
	}
	if m.input.Value() != "a draft" {
		t.Errorf("the draft became %q", m.input.Value())
	}
	m = queueSend(t, m, streamDoneMsg{})
	if got := queuedSentTurns(m); len(got) != 3 || got[2] != "third" {
		t.Fatalf("sent %q, want \"third\" last", got)
	}
	m = queueSend(t, m, streamDoneMsg{})
	if len(queuedSentTurns(m)) != 3 || m.turnInFlight() {
		t.Errorf("something more was sent with the queue empty: %q", queuedSentTurns(m))
	}
}

// A STOP SENDS NOTHING MORE: esc or ctrl+c pauses the queue. The first
// question comes back into the prompt, the rest wait, and they go on only
// after the person sends something -- never merged into one line.
//
// Neuter checks: drop the stop branch in queueKey (the queue sends after the
// stop); drop the paused check in sendQueued; unpause on "in flight" alone.
func TestAStopPausesTheQueue(t *testing.T) {
	for _, key := range []tea.KeyType{tea.KeyEsc, tea.KeyCtrlC} {
		m := inFlight(t)
		m = typeText(m, "second")
		m, _ = pressEnter(m)
		m = typeText(m, "third")
		m, _ = pressEnter(m)
		m = queueSend(t, m, tea.KeyMsg{Type: key})
		if m.turnInFlight() || len(queuedSentTurns(m)) != 1 {
			t.Fatalf("%v: a queued question was sent after the stop: %q", key, queuedSentTurns(m))
		}
		if m.input.Value() != "second" || len(m.queue.items) != 1 || !m.queue.paused {
			t.Fatalf("%v: prompt %q, %d queued, paused %t; want \"second\" back and \"third\" paused", key, m.input.Value(), len(m.queue.items), m.queue.paused)
		}
		if last := m.turns[len(m.turns)-1].text; !strings.Contains(last, "back in the prompt") || !strings.Contains(last, "waits") {
			t.Errorf("%v: the chat does not say where they went: %q", key, last)
		}
		if popup, _ := m.renderSlashPopup(); !strings.Contains(popup, "paused 1: third") {
			t.Errorf("%v: the paused question is not drawn:\n%s", key, popup)
		}
		// Idle, paused: nothing goes by itself.
		m = queueSend(t, m, streamDoneMsg{})
		if m.turnInFlight() {
			t.Fatalf("%v: a paused queue sent on its own", key)
		}
		// The person sends "second"; after its answer, "third" goes.
		m, _ = pressEnter(m)
		if got := queuedSentTurns(m); len(got) != 2 || got[1] != "second" || m.queue.paused {
			t.Fatalf("%v: sent %q, paused %t", key, got, m.queue.paused)
		}
		m = queueSend(t, m, streamDoneMsg{})
		if got := queuedSentTurns(m); len(got) != 3 || got[2] != "third" {
			t.Fatalf("%v: after the answer, sent %q; want \"third\"", key, got)
		}
	}
}

// A FAILED TURN PAUSES THE QUEUE too.
//
// Neuter check: drop the stateError case in sendQueued.
func TestAFailedTurnPausesTheQueue(t *testing.T) {
	m := inFlight(t)
	m = typeText(m, "second")
	m, _ = pressEnter(m)
	m = queueSend(t, m, streamErrMsg{err: errors.New("the model provider is unreachable")})
	if len(queuedSentTurns(m)) != 1 || m.input.Value() != "second" || len(m.queue.items) != 0 {
		t.Fatalf("after a failure: sent %q, prompt %q, %d queued", queuedSentTurns(m), m.input.Value(), len(m.queue.items))
	}
}

// An approval's stop leaves its turn in flight until the daemon ends it: that
// is not the person sending, and the queue stays paused.
func TestAnApprovalStopKeepsTheQueuePaused(t *testing.T) {
	m := inFlight(t)
	m = typeText(m, "second")
	m, _ = pressEnter(m)
	m.queue.paused = true
	cmd := tea.Cmd(nil)
	if m.queueAfterUpdate(false, &cmd); m.queue.paused != true {
		t.Fatal("a turn still in flight after a stop unpaused the queue")
	}
	if m.queueAfterUpdate(true, &cmd); m.queue.paused {
		t.Fatal("a turn started from the idle prompt left the queue paused")
	}
}

// Backspace on an empty prompt takes the last queued question back to edit.
func TestBackspaceTakesTheLastQueuedBack(t *testing.T) {
	m := inFlight(t)
	m = typeText(m, "second")
	m, _ = pressEnter(m)
	m = queueSend(t, m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.input.Value() != "second" || len(m.queue.items) != 0 {
		t.Fatalf("prompt %q with %d queued, want \"second\" back", m.input.Value(), len(m.queue.items))
	}
}

// A picture added while an answer runs goes with the question it was queued
// with, labelled, and is taken when that question is sent.
//
// Neuter checks: keep mentionOpen as the chips' gate (no chip while a turn
// runs); queue the text without its chips.
func TestAQueuedQuestionCarriesItsPicture(t *testing.T) {
	m := inFlight(t)
	m = queueSend(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(picture(t, t.TempDir(), "shot.png")), Paste: true})
	if len(m.images.chips) != 1 {
		t.Fatalf("a picture pasted while an answer runs made %d chips, want 1", len(m.images.chips))
	}
	m = typeText(m, "and this?")
	m, _ = pressEnter(m)
	if len(m.queue.items) != 1 || len(m.queue.items[0].chips) != 1 || len(m.images.chips) != 0 {
		t.Fatalf("queued %+v with %d chips left, want the picture with the question", m.queue.items, len(m.images.chips))
	}
	m = queueSend(t, m, streamDoneMsg{})
	got := queuedSentTurns(m)
	if len(got) != 2 || !strings.HasPrefix(got[1], "[image 1: ") || !strings.HasSuffix(got[1], "and this?") {
		t.Fatalf("sent %q, want the labelled question", got)
	}
	if len(m.images.chips) != 0 {
		t.Error("the picture stayed as a chip after its question went")
	}
}

// The queue is bounded, and says so.
func TestTheQueueIsBounded(t *testing.T) {
	m := inFlight(t)
	for i := 0; i <= maxQueued; i++ {
		m = typeText(m, "q")
		m, _ = pressEnter(m)
	}
	if len(m.queue.items) != maxQueued || !strings.Contains(m.turns[len(m.turns)-1].text, "not queued") {
		t.Fatalf("%d queued, last line %q", len(m.queue.items), m.turns[len(m.turns)-1].text)
	}
}

// overPathLength never rejects what pastedImagePath would take: the spaces it
// trims do not count.
func TestOverPathLengthMatchesThePathBound(t *testing.T) {
	path := "/tmp/shot.png"
	padded := strings.Repeat(" ", 5000) + path + strings.Repeat("\n", 5000)
	if overPathLength([]rune(padded)) {
		t.Error("a path padded with spaces was taken as too long")
	}
	if !overPathLength([]rune(strings.Repeat("a", 4097))) || overPathLength([]rune(strings.Repeat("a", 4096))) {
		t.Error("the bound is not pastedImagePath's 4096")
	}
}

// WHILE A TURN RUNS THE LAST ROW SAYS WHAT ENTER DOES: it queues the next question
// (queueHints). The hint comes after the stop key and auto-approve, and it is the
// part a narrower window gives up: the long form, then the short one, then none.
//
// Neuter checks: drop the queueHints loop from actionRow -- 140 columns have no
// hint; put the hint before auto-approve -- 60 columns lose auto-approve.
func TestTheRunningRowSaysEnterQueuesWhenThereIsRoom(t *testing.T) {
	sawLong, sawShort, sawNone := false, false, false
	for w := 24; w <= 140; w += 4 {
		m := inlineSession(t, w, 30)
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlAt})
		m = next.(chatModel)
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		last := lines[len(lines)-1]
		long, short := strings.Contains(last, queueHints[0]), strings.Contains(last, queueHints[1])
		switch {
		case long:
			sawLong = true
		case short:
			sawShort = true
		default:
			sawNone = true
		}
		if (long || short) && !strings.Contains(last, autoMarkOn+" auto") {
			t.Errorf("at %d columns the queue hint took auto-approve's place: %q", w, last)
		}
		if (long || short) && strings.Index(last, "enter") < strings.Index(last, autoMarkOn) {
			t.Errorf("at %d columns the queue hint comes before auto-approve: %q", w, last)
		}
	}
	if !sawLong || !sawShort || !sawNone {
		t.Errorf("long %v, short %v, none %v: every form should appear at some width from 24 to 140", sawLong, sawShort, sawNone)
	}
}
