package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Tests for resize.go: the printed chat laid out again for a new window size.

// resizeTo sends one size and does not wait for it to settle.
func resizeTo(t *testing.T, m chatModel, w, h int) chatModel {
	t.Helper()
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return next.(chatModel)
}

// sizeSettled is the size having held still.
func sizeSettled(t *testing.T, m chatModel) (chatModel, string) {
	t.Helper()
	return step(t, m, resizeSettledMsg{gen: m.inline.resizeGen})
}

// failedTurn is the chat in the owner's screenshots: a question and its red card.
func failedTurn(t *testing.T) (chatModel, string) {
	t.Helper()
	m := resizeTo(t, inlineModel(t), 180, 40)
	m, _ = sizeSettled(t, m)
	m, _ = settlePrints(t, m)
	m.appendTurn(turn{role: roleUser, text: "hi"})
	m.appendTurn(turn{role: roleUnanswered, text: "the provider rejected the API key — connect a working one with /connect, or check the key this daemon was started with"})
	return step(t, m, nil)
}

func TestResizePrintsTheChatAgainAtTheNewWidth(t *testing.T) {
	m, wide := failedTurn(t)
	if !strings.Contains(plain(wide), "rejected the API key") {
		t.Fatalf("the card was not printed:\n%s", plain(wide))
	}
	m, _ = settlePrints(t, m)
	m = resizeTo(t, m, 80, 22)
	m, out := sizeSettled(t, m)
	if !strings.HasPrefix(out, clearTerminal) {
		t.Fatalf("the terminal was not cleared first: %q", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(line); w > 80 {
			t.Errorf("a row is %d columns wide in a window of 80: %q", w, plain(line))
		}
	}
	if n := strings.Count(plain(out), "rejected the API key"); n != 1 {
		t.Errorf("the card is printed %d times", n)
	}
	if want := rowsTaken(out, 80); m.inline.rows != want {
		t.Errorf("rows = %d, want %d", m.inline.rows, want)
	}
	// And wide again, it is what it was.
	m, _ = settlePrints(t, m)
	m = resizeTo(t, m, 180, 40)
	_, back := sizeSettled(t, m)
	if got := strings.TrimPrefix(back, clearTerminal); got != wide {
		t.Errorf("back at the first width the chat differs:\n%s\nwant:\n%s", plain(got), plain(wide))
	}
}

func TestResizeWaitsForTheLastSizeAndTheLastPrint(t *testing.T) {
	m, _ := failedTurn(t) // its print is still on its way
	m = resizeTo(t, m, 100, 30)
	stale := resizeSettledMsg{gen: m.inline.resizeGen}
	m = resizeTo(t, m, 80, 22)
	if m, _ = step(t, m, stale); m.inline.redraw {
		t.Fatal("a size passed on the way to another was drawn")
	}
	m, out := sizeSettled(t, m)
	if out != "" {
		t.Fatalf("printed over a print on its way: %q", out)
	}
	_, out = ack(t, m)
	if !strings.HasPrefix(out, clearTerminal) || strings.Count(plain(out), "rejected the API key") != 1 {
		t.Errorf("not printed again once the print arrived: %q", out)
	}
}

// What is in the scrollback and no longer in the chat survives a resize.
func TestResizeKeepsAReplacedChatAndCopy(t *testing.T) {
	m, _ := failedTurn(t)
	m, _ = settlePrints(t, m)
	next, _ := m.openCopyView()
	m, _ = step(t, next.(chatModel), nil)
	m, _ = settlePrints(t, m)
	m.turns = nil
	m.appendTurn(turn{role: roleUser, text: "a new chat"})
	m, _ = step(t, m, nil)
	m, _ = settlePrints(t, m)
	m = resizeTo(t, m, 80, 22)
	_, out := sizeSettled(t, m)
	out = plain(out)
	for _, want := range []string{"this chat, to select and copy", "a new chat", strings.Repeat("─", 80)} {
		if !strings.Contains(out, want) {
			t.Errorf("lost %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "rejected the API key"); n != 2 { // the card, and /copy's
		t.Errorf("the replaced chat's card is there %d times, want 2:\n%s", n, out)
	}
}

func TestResizeWhileAnAnswerIsWritten(t *testing.T) {
	m := inlineModel(t)
	m.state, m.streamCh, m.streamAssistant = stateStreaming, make(chan tea.Msg), -1
	m.appendTurn(turn{role: roleUser, text: "explain"})
	m, _ = step(t, m, tokenMsg("first part\n\nsecond "))
	m, _ = settlePrints(t, m)
	m = resizeTo(t, m, 50, 20)
	m, out := sizeSettled(t, m)
	if n := strings.Count(plain(out), "first part"); n != 1 {
		t.Errorf("the printed paragraph is there %d times:\n%s", n, plain(out))
	}
	if strings.Contains(plain(out), "second") {
		t.Errorf("the paragraph being written was printed:\n%s", plain(out))
	}
	m, _ = settlePrints(t, m)
	_, out = step(t, m, tokenMsg("part\n\nthird"))
	if p := plain(out); !strings.Contains(p, "second part") || strings.Contains(p, "first part") {
		t.Errorf("the answer did not carry on where it was:\n%s", p)
	}
}

func TestResizeLeavesFullscreenAndTheFirstSizeAlone(t *testing.T) {
	m := newTestModel()
	if m = resizeTo(t, m, 77, 20); m.inline.resizeGen != 0 {
		t.Error("fullscreen mode waits to print again")
	}
	m = newChatModelForResize()
	if m = resizeTo(t, m, 77, 20); m.inline.resizeGen != 0 {
		t.Error("the window opening counts as a change of size")
	}
	if m = resizeTo(t, m, 77, 20); m.inline.resizeGen != 0 {
		t.Error("the same size again counts as a change")
	}
}

func newChatModelForResize() chatModel {
	m := newTestModel()
	m.inline.on, m.ready, m.width, m.height = true, false, 0, 0
	return m
}

func TestForgetKeepsToTheByteCeiling(t *testing.T) {
	s := inlineState{}
	for i := 0; i < 10; i++ {
		s.items = append(s.items, inlineItem{bytes: 10})
		s.itemBytes += 10
	}
	s.forget(35)
	if len(s.items) != 3 || s.itemBytes != 30 {
		t.Errorf("%d items of %d bytes, want 3 of 30", len(s.items), s.itemBytes)
	}
}
