package tui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// A NEW LINE IN THE PROMPT (owner, 2026-12-22: "when the user clicks shift +
// enter, it has to move next line, but ... the agent consider the shift +
// enter as enter").
//
// Enter sends. shift+enter starts a new line in what is being written, and so
// do the two keys a terminal can send for it when it sends shift+enter as a
// plain Enter -- as most terminals on Linux and macOS do, and as VS Code's
// terminal does everywhere:
//
//   - ctrl+j, a line feed. On Windows shift+enter and ctrl+enter arrive as it
//     (winkeys.go); everywhere, ctrl+j typed is it.
//   - alt+enter (option+enter on a Mac set to send it as meta), which arrives
//     as escape then return. Windows Terminal keeps alt+enter for full screen.
//
// HOW THE PROMPT HOLDS IT. The prompt is a one-line text input that turns a
// "\n" into a space as it is put in. So a line break is kept in it as
// promptBreak, U+2028 LINE SEPARATOR, which it keeps; the prompt's drawing
// (promptinput.go) ends a row there and draws nothing for it; and the question
// is sent with a "\n" in its place (promptText, at startTurn). Questions put
// back into the prompt -- the history's ↑, /rewind -- have theirs put back as
// breaks (promptValue).
//
// A PASTE IS NOT CHANGED: its newlines still become spaces, as they have since
// 2026-12-10 (typedpaste.go).

// promptBreak is a line break inside the prompt's text.
const promptBreak = '\u2028'

// promptBreakShown is what a break is drawn as when the prompt has only one
// row to draw in (a very small terminal): something, so it is not lost.
const promptBreakShown = "↵"

// promptText is the prompt's text as it is sent: its breaks are new lines.
func promptText(v string) string {
	if !strings.ContainsRune(v, promptBreak) {
		return v
	}
	return strings.ReplaceAll(v, string(promptBreak), "\n")
}

// promptValue is text with new lines as the prompt holds it.
func promptValue(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return strings.NewReplacer("\r\n", string(promptBreak), "\n", string(promptBreak), "\r", string(promptBreak)).Replace(s)
}

// withoutBreaks is runes of the prompt as drawn on a row: its breaks are not.
func withoutBreaks(rs []rune) string {
	if !slices.Contains(rs, promptBreak) {
		return string(rs)
	}
	return strings.ReplaceAll(string(rs), string(promptBreak), "")
}

// oneRowInput is the input drawn by itself, its breaks shown as ↵.
func oneRowInput(in textinput.Model, rs []rune) string {
	if !slices.Contains(rs, promptBreak) {
		return in.View()
	}
	pos := in.Position()
	in.SetValue(strings.ReplaceAll(string(rs), string(promptBreak), promptBreakShown)) // one rune for one: the cursor stays
	in.SetCursor(pos)
	return in.View()
}

// isLineBreakKey reports a key that starts a new line in the prompt.
func isLineBreakKey(msg tea.KeyMsg) bool {
	return !msg.Paste && (msg.Type == tea.KeyCtrlJ || (msg.Type == tea.KeyEnter && msg.Alt))
}

// lineBreakKey puts a line break at the cursor while a question is being
// written, idle or queued during a turn. done is false for any other key, or
// when nothing is being written, and the key goes on as it always did.
func (m chatModel) lineBreakKey(msg tea.KeyMsg) (chatModel, bool) {
	if !isLineBreakKey(msg) || !m.composeOpen() || !m.inputShown() ||
		!m.input.Focused() || m.input.EchoMode != textinput.EchoNormal {
		return m, false
	}
	if start, end, ok := m.selRange(); ok {
		m.cutPrompt(start, end) // the break goes in the selection's place
	}
	m.promptSel.on = false
	rs := []rune(m.input.Value())
	if m.input.CharLimit > 0 && len(rs) >= m.input.CharLimit {
		return m, true
	}
	pos := min(max(m.input.Position(), 0), len(rs))
	m.input.SetValue(string(rs[:pos]) + string(promptBreak) + string(rs[pos:]))
	m.input.SetCursor(pos + 1)
	return m, true
}
