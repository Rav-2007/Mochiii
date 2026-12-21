package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// THE FIRST SCREEN OF AN INLINE CHAT IS THE LOTUS AND THE PROMPT (owner,
// 2026-11-21: "add the lotus in the first then the prompt section should
// change like that"), in place of the splash, which asked for a key press before
// the prompt was there at all. Typing goes into the prompt from the start. The
// first thing said (a question, a command's answer) ends it for good: from then
// on the chat is printed into the terminal.
//
// LAID OUT LIKE A WINDOW SINCE 2026-12-20 (owner, with a picture): a bar along
// the top, the prompt and the row under it along the bottom, where it stays
// once the chat starts, and between them the lotus, the greeting and the recent
// chats (home.go), in one column as wide as the prompt. It was all in the middle
// until then.
//
// The notes the chat opened with -- another install answering, the folder not
// being a project -- are shown here, under the words, and printed as the
// chat's first lines when it ends: nothing is printed above this screen.
//
// Only in inline mode. The full-screen chat (--fullscreen) keeps its splash.

const (
	// welcomeMinWidth is what the column on this screen is at least, window
	// allowing: enough for the row under it (actionRow) and the command
	// list above the prompt to fit without being cut. In a wider window it takes
	// four fifths, up to welcomeMaxWidth.
	welcomeMinWidth = 76
	welcomeMaxWidth = 88
	// lotusAir is the rows left empty round the middle for the lotus to be drawn.
	lotusAir = 2
)

var welcomeTitleStyle = lipgloss.NewStyle().Bold(true)

// welcoming reports whether the first screen is up: an inline chat in which
// nothing has been said since it opened, waiting at the prompt.
func (m chatModel) welcoming() bool {
	return m.inline.on && m.inline.welcome && len(m.turns) == m.inline.welcomeTurns &&
		m.ready && m.state == stateIdle && !m.setupActive() && m.mcpPanel == nil && !m.instr.open()
}

// welcomeWidth is how wide the first screen's column is: four fifths of the
// window, between welcomeMinWidth and welcomeMaxWidth, and never wider than the
// window.
func (m chatModel) welcomeWidth() int {
	return min(m.width, max(welcomeMinWidth, m.width*4/5), welcomeMaxWidth)
}

// welcomeScreen draws the first screen, exactly as many rows as the window has.
func (m chatModel) welcomeScreen(bottomLine, status string) string {
	// The rows under the prompt come drawn the prompt's width (withStatusLine),
	// so the bottom right corner is the column's.
	var bar []string
	bottom := centreRows(append(strings.Split(bottomLine, "\n"), strings.Split(status, "\n")...), m.welcomeWidth(), m.width)
	if m.homeBarShown() && homeBarRows+len(bottom) < m.height {
		bar = []string{m.homeBar()}
	}
	if over := len(bottom) - m.height; over > 0 {
		bottom = bottom[over:]
	}
	room := m.height - len(bar) - len(bottom)
	w := m.welcomeWidth()
	middle := centreRows(m.welcomeMiddle(w, room), w, m.width)

	rows := append(make([]string, 0, m.height), bar...)
	above := (room - len(middle)) / 2
	rows = append(rows, make([]string, above)...)
	rows = append(rows, middle...)
	rows = append(rows, make([]string, room-above-len(middle))...)
	return strings.Join(append(rows, bottom...), "\n")
}

// welcomeMiddle is what goes between the bar and the prompt, in at most room
// rows w columns wide: the most of it that fits. What always stays is the
// greeting and the notes -- news, which a small window must not lose -- and of
// those the last rows, if even they are too many.
func (m chatModel) welcomeMiddle(w, room int) []string {
	greeting := m.homeGreeting(w)
	var notes []string
	for _, t := range m.turns {
		if block := renderShownBlock(t, w); block != "" {
			notes = append(notes, strings.Split(trimLineEnds(wrapToWidth(block, w)), "\n")...)
		}
	}
	// The first screen has no header, and a paste cut to the box's size is
	// said in the header (stateLabel). Without this line a 50 KB paste into a
	// fresh chat was cut to 4,000 characters with nothing on screen to say so
	// (FOUND 2026-11-24, in a pty).
	var label []string
	if l := m.stateLabel(); l != "" {
		label = []string{centred(ansi.Truncate(l, w, "…"), w)}
	}
	var lotus, recent []string
	if w >= setupLogoMinWidth {
		lotus, recent = homeLotus(w), m.homeRecent(w)
	}
	var rows []string
	for i, parts := range [][][]string{
		{lotus, greeting, notes, recent, label},
		{lotus, greeting, notes, label},
		{greeting, notes, label},
	} {
		rows = rows[:0]
		for _, part := range parts {
			if len(part) > 0 && len(rows) > 0 {
				rows = append(rows, "")
			}
			rows = append(rows, part...)
		}
		spare := room - len(rows)
		if i < 2 {
			spare -= lotusAir
		}
		if spare >= 0 {
			return rows
		}
	}
	return rows[len(rows)-max(room, 0):]
}

// centreRows puts rows, each made w columns wide, in the middle of a window
// width columns wide, as one piece.
func centreRows(rows []string, w, width int) []string {
	margin := strings.Repeat(" ", max((width-w)/2, 0))
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = margin + padToWidth(r, w)
	}
	return out
}

// padToWidth cuts s to w columns, or fills it out to w with spaces, so that
// every row of a column is the same width and lipgloss.Place moves the column
// as one piece instead of centring each row on its own.
func padToWidth(s string, w int) string {
	s = ansi.Truncate(s, w, "…")
	if short := w - lipgloss.Width(s); short > 0 {
		s += strings.Repeat(" ", short)
	}
	return s
}
