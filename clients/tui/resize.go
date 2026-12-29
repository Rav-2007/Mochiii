package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// THE CHAT IS PRINTED AGAIN WHEN THE WINDOW CHANGES SIZE (owner, 2026-12-29,
// two screenshots of one chat: whole in a maximized window; in the same window
// made small, every card in pieces and the shaded question torn into blocks:
// "it should be standard").
//
// In inline mode a finished turn is printed once, laid out for the window's
// width at that moment (inline.go), and after that the terminal owns the row.
// A terminal made narrower folds each of those rows in two or more, so a card's
// border ran on over the next line; and the program's own rows, folded the same
// way, took more of the screen than Bubble Tea believed, so it drew over the
// wrong ones.
//
// No program can lay out again what a terminal already holds. So what was
// printed is kept as what it was made FROM, one inlineItem per block, and once
// the size settles the terminal is cleared, as it is when the chat opens, and
// all of it is printed again at the new width. That is every block that was
// printed, not the turns as they are now: a chat replaced by /clear or
// /compact, and what /copy printed, are in the scrollback too, and changing the
// size of a window must not take them away.

// resizeSettle is how long the size must hold still before the chat is printed
// again. Dragging a window's edge sends a size for every column it passes.
const resizeSettle = 120 * time.Millisecond

// resizeSettledMsg says resizeSettle has passed since size change number gen.
type resizeSettledMsg struct{ gen int }

// inlineItem is one block handed to the terminal, kept so that it can be drawn
// again at another width.
type inlineItem struct {
	sep    string                 // what sets it off from the block above
	render func(width int) string // the block at a width
	asIs   bool                   // printed unwrapped: /copy's text
	bytes  int                    // the text it holds, for forget
}

// inlinePage puts blocks together into the text of one print.
type inlinePage struct {
	b     strings.Builder
	width int
}

func (p *inlinePage) add(it inlineItem) {
	block := it.render(p.width)
	if block == "" {
		return
	}
	if it.asIs {
		// Wrapping it would undo what it is for.
		block = trimLineEnds(block)
	} else {
		block = trimLineEnds(wrapToWidth(block, p.width))
	}
	switch {
	case p.b.Len() > 0 && it.sep == "":
		p.b.WriteByte('\n')
	case p.b.Len() > 0:
		p.b.WriteString(it.sep)
	case it.sep != "":
		// The terminal has already ended the line above: one newline fewer.
		p.b.WriteString(it.sep[1:])
	}
	p.b.WriteString(block)
}

// noteResize starts the wait for the size to settle. was is the model before
// this size: its first one is the window opening, with nothing to put right.
func (m *chatModel) noteResize(was *chatModel, cmd *tea.Cmd) bool {
	if !m.inline.on || !was.ready || (m.width == was.width && m.height == was.height) {
		return false
	}
	m.inline.resizeGen++
	gen := m.inline.resizeGen
	*cmd = tea.Batch(*cmd, tea.Tick(resizeSettle, func(time.Time) tea.Msg { return resizeSettledMsg{gen: gen} }))
	return true
}

// handleResizeSettled asks for the chat to be printed again, unless the size
// has changed since. printFinished does it, once no other print is on its way:
// one that arrived after the terminal was cleared would be there twice.
func (m *chatModel) handleResizeSettled(msg resizeSettledMsg, cmd *tea.Cmd) {
	if msg.gen == m.inline.resizeGen {
		m.inline.redraw = true
		m.printFinished(cmd)
	}
}

// reprint is the terminal cleared and everything printed so far, at the
// window's width now. The clearing is part of the printed text, so the renderer
// writes it, the chat and its own rows in one piece, and nothing can come
// between them.
func (m *chatModel) reprint() string {
	m.inline.redraw, m.inline.rows = false, 0
	p := inlinePage{width: m.viewport.Width}
	for _, it := range m.inline.items {
		p.add(it)
	}
	return clearTerminal + p.b.String()
}

// forget drops the oldest blocks past the transcript's byte ceiling, for a
// person who set one (MOCHIII_MAX_TRANSCRIPT_BYTES). There is none otherwise.
func (s *inlineState) forget(ceiling int) {
	if ceiling <= 0 {
		return // a model built without limits, as tests build
	}
	drop := 0
	for s.itemBytes > ceiling && drop < len(s.items)-1 {
		s.itemBytes -= s.items[drop].bytes
		drop++
	}
	if drop > 0 {
		s.items = append([]inlineItem(nil), s.items[drop:]...)
	}
}
