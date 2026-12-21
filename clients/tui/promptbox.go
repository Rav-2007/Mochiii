package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// THE PROMPT IS MARKED OFF FROM THE CHAT.
//
// WHY (OWNER, 2026-10-12): "can you highlight the prompt like the images I
// added". The prompt was one line of text directly under the transcript, in the
// same grey as an answer's last line, and on a full screen nothing said where
// the conversation ended and the place to type began. The owner was shown two
// ways to mark it -- a rule above and below, or a box round it -- and chose the
// box.
//
// A RULE ABOVE AND BELOW, SINCE 2026-11-21. The owner, showing Cline's screen:
// "i attached a photo which looks good, so do the ui like that ... the prompt
// section should change like that". So the prompt is the line between two
// rules the width of the terminal, after a mark, as there; the rows are the
// same three the box had, so nothing that counts them changed. The mark is ➤
// (owner, same day: "instead of using the '>', we can use '➤'"), the one each
// question carries in the chat (userbar.go).
//
// IT IS THE WHOLE BOTTOM LINE THAT IS MARKED, whatever is on it: the prompt,
// and also the keys of a tool approval or an edit review, which take the
// prompt's place while they are waited for. Marking only the prompt would make
// the frame two rows shorter the moment a question replaced it, and the
// transcript would jump down and back with every approval.
//
// A BOX AGAIN, SINCE 2026-12-20. The owner, with a picture of the screen they
// want: "change the terminal interface into something like this". The prompt in it
// is a rounded box. The rows are the same three the rules had, so nothing that
// counts them changed. Its edge runs from pink to blue, as in the picture: the one
// bright thing on the screen (gradient.go).
//
// A PROMPT OF SEVERAL ROWS HAS NO SIDES. What is in the prompt must copy clean
// with a plain drag (owner, 2026-12-14: "all prompt and anything inside must be
// copiable"), and a drag over several rows takes whatever is drawn at both ends
// of each. So the │ are drawn while the prompt is one row, where a drag over the
// words never touches them, and left out -- the text in the same columns -- once
// it is more. The corners stay, so it is still a box.
//
// THE EDGE AND THE ➤ SAY WHOSE TURN IT IS. In colour while the client is waiting
// for the user -- a prompt to type, a key to press -- and grey while a turn is
// running.

const (
	// promptBoxMinHeight and promptBoxMinWidth are the smallest terminal the
	// box is drawn in. Under them the prompt is the one bare line it always
	// was: two rows of edge are two rows of the answer being read, and in a
	// terminal this small they are worth more as answer.
	promptBoxMinHeight = 12
	promptBoxMinWidth  = 24
	// promptRule is what the top and bottom edges are drawn with, promptSide the
	// sides, and promptBoxSides the columns the sides and the space inside
	// them take.
	promptRule     = "─"
	promptSide     = "│"
	promptBoxSides = 4
	// promptMark is in front of what is typed, and of each question in the chat.
	promptMark = "➤"
)

// promptChevronStyle is the ➤ in front of what is typed.
var promptChevronStyle = lipgloss.NewStyle().Foreground(colorPink).Bold(true)

// promptQuietStyle is the ➤ while a turn runs, and promptEdgeStyle the box then
// and the cards of the chat (renderCard) always.
var (
	promptQuietStyle = lipgloss.NewStyle().Foreground(colorDim)
	promptEdgeStyle  = lipgloss.NewStyle().Foreground(colorDim)
)

// promptBoxed reports whether the prompt is drawn in its box. It depends
// on the terminal's size ALONE, so the viewport -- sized when the terminal is --
// and the frame drawn afterwards always agree about how many rows the prompt
// takes.
func (m chatModel) promptBoxed() bool {
	return m.height >= promptBoxMinHeight && m.width >= promptBoxMinWidth
}

// promptRows is how many rows the bottom line takes: the box's edges and the input's
// rows between them (one, or more for a long prompt: promptinput.go), or one
// bare. It changes as a long prompt is typed, and the frame is re-measured when
// it does (Update, inline.go), so the viewport and the frame still agree.
func (m chatModel) promptRows() int {
	if m.promptBoxed() {
		return 2 + m.inputRows()
	}
	return 1
}

// promptCols is the width the prompt's text has to fit in: the inside of its box, or
// the terminal's width without one. On the first screen of an inline chat the box
// is narrower than the window (welcome.go).
func (m chatModel) promptCols() int {
	if m.promptBoxed() {
		return m.promptWidth() - promptBoxSides
	}
	return m.width
}

// promptWidth is how wide the box is drawn.
func (m chatModel) promptWidth() int {
	if m.welcoming() {
		return m.welcomeWidth()
	}
	return m.width
}

// promptQuiet reports whether the box and the ➤ are drawn grey: a turn is running, and
// nobody is waited for.
func (m chatModel) promptQuiet() bool { return m.turnInFlight() }

// promptBox draws content -- the prompt, or what has taken its place -- in the
// box.
//
// THE EDGES AND ONE ROW PER LINE OF CONTENT -- one, or a long prompt's rows
// (promptinput.go) -- EACH EXACTLY THE BOX'S WIDTH. Each line is cut to the
// inside before it is drawn: a line that wrapped would make the frame a row
// taller than counted, and its top row would scroll away.
func (m chatModel) promptBox(content string) string {
	if !m.promptBoxed() {
		return content
	}
	w, quiet := m.promptWidth(), m.promptQuiet()
	left, right := boxSides(quiet)
	rows := strings.Split(content, "\n")
	if open := len(rows) > 1; open {
		left, right = " ", " "
	}
	for i, r := range rows {
		rows[i] = left + " " + padToWidth(r, w-promptBoxSides) + " " + right
	}
	return boxEdge(w, true, quiet, "") + "\n" + strings.Join(rows, "\n") + "\n" + boxEdge(w, false, quiet, "")
}
