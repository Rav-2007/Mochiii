package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/erikgeiser/coninput"
)

func keyPress(m chatModel, k tea.KeyMsg) chatModel {
	next, _ := m.Update(k)
	return next.(chatModel)
}

// THE OWNER'S ASK: shift+enter goes to the next line, and Enter sends it all.
// Each key a terminal can send for it starts a line: shift+enter as the
// Windows console sends it, ctrl+j, alt+enter.
//
// Neuter check: drop the lineBreakKey hook in keyOrCopyView and shift+enter
// sends "first line" alone (or ctrl+j does nothing).
func TestShiftEnterStartsANewLine(t *testing.T) {
	for name, k := range map[string]tea.KeyMsg{
		"shift+enter (Windows)": consoleKey(keyRecord(coninput.VK_RETURN, '\r', coninput.SHIFT_PRESSED)),
		"ctrl+j":                {Type: tea.KeyCtrlJ},
		"alt+enter":             {Type: tea.KeyEnter, Alt: true},
	} {
		m := typeText(newTestModel(), "first line")
		m = keyPress(m, k)
		m = typeText(m, "second line")
		if got := userTurns(m); len(got) != 0 {
			t.Fatalf("%s sent %q", name, got)
		}
		if rows := m.inputRows(); rows != 2 {
			t.Errorf("%s: the prompt takes %d rows, want 2", name, rows)
		}
		view := ansi.Strip(m.inputView())
		if strings.ContainsRune(view, promptBreak) || !strings.Contains(view, "first line\n") {
			t.Errorf("%s: the prompt is drawn as %q", name, view)
		}
		m, _ = pressEnter(m)
		if got := userTurns(m); len(got) != 1 || got[0] != "first line\nsecond line" {
			t.Errorf("%s then enter sent %q, want one question on two lines", name, got)
		}
	}
}

// A break at the end puts the cursor on an empty row of its own; a break in a
// line that also wraps ends its row where it is.
func TestALineBreakInTheLayout(t *testing.T) {
	m := typeText(newTestModel(), "ab")
	m = keyPress(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	rows, cur := m.inputLayout()
	if len(rows) != 2 || cur != 1 || rows[1] != [2]int{3, 3} {
		t.Errorf("after a break at the end: rows %v, cursor row %d", rows, cur)
	}
	rs := []rune("aaaa bbbb" + string(promptBreak) + "cc")
	rows, _ = wrapRunes(rs, 6)
	want := [][2]int{{0, 5}, {5, 10}, {10, 12}}
	if len(rows) != len(want) {
		t.Fatalf("wrapped %v, want %v", rows, want)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("wrapped %v, want %v", rows, want)
			break
		}
	}
}

// A question with new lines comes back into the prompt with them: from the
// history's ↑, as it was sent.
func TestARecalledQuestionKeepsItsLines(t *testing.T) {
	m := typeText(newTestModel(), "one")
	m = keyPress(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	m = typeText(m, "two")
	m, _ = pressEnter(m)
	m.showPrompt("one\ntwo")
	if got := promptText(m.input.Value()); got != "one\ntwo" {
		t.Errorf("recalled as %q", got)
	}
}

// Nothing but a question being written takes a break: a key being pasted
// after /connect is one hidden line.
func TestNoLineBreakInAHiddenEntry(t *testing.T) {
	m := newTestModel()
	m.input.EchoMode = 2 // textinput.EchoNone
	m = typeText(m, "abc")
	before := m.input.Value()
	m = keyPress(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	if strings.ContainsRune(m.input.Value(), promptBreak) {
		t.Errorf("a hidden entry took a line break: %q -> %q", before, m.input.Value())
	}
}
