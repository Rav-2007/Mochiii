package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// WHAT YOU SAID IS SHADED (owner, 2026-11-21, showing Cline's chat: "it should
// highlight something like this when an input from the user which is given to
// the agent ... instead of using the '>', we can use '➤', and the user's input
// should be differentiated using a shade ... the output of the agent is normal
// and the input is shaded").
//
// A question in the chat is a bar the width of the terminal, on a shade of its
// own, starting with the ➤ the prompt starts with; the answers under it are on
// the terminal's own background. It replaces the pink "You:" line: the bar says
// whose words these are without the label.
//
// THE BAR IS FILLED WITH SPACES IN THE SHADE, not with "erase to the end of the
// line": the full-screen chat's viewport pads every row with plain spaces after
// what it is given, which would paint over an erase's shade. The spaces end in
// a colour reset, so trimLineEnds, which takes plain spaces off a printed row,
// leaves them alone. At width 0 -- /copy, where nothing is cut at the window's
// edge -- there is no edge to fill to, and the bar is only as long as the words.

// QUIETER SINCE 2026-12-20 (owner: the session "must be formal and minimalist same
// as the opening"): the shade is the navy ground's own, a step lighter, and the
// words are in the text's grey. It was grey on navy with the words in pink.
//
// AND IT HAS A HEADER, like the answer under it (agentpanel.go): "➤ You" on the bar's
// first row and the words below, so the two sides of the chat are set out alike.

// userLabel is who asked, after the prompt's own mark.
const userLabel = "You"

var (
	// userBarShade is the bar: a step lighter than a dark terminal, a step
	// darker than a light one.
	userBarShade = lipgloss.CompleteAdaptiveColor{
		Light: lipgloss.CompleteColor{TrueColor: "#e4e4e4", ANSI256: "254", ANSI: "7"},
		Dark:  lipgloss.CompleteColor{TrueColor: "#1c2035", ANSI256: "235", ANSI: "0"},
	}
	userBarStyle     = lipgloss.NewStyle().Background(userBarShade)
	userBarMarkStyle = lipgloss.NewStyle().Background(userBarShade).Foreground(colorBlue).Bold(true)
	userBarTextStyle = lipgloss.NewStyle().Background(userBarShade).Foreground(colorGray)
)

// renderUserBlock draws a question as its bar: "➤ You", then its rows two columns
// in, under the name, each row the width of the terminal.
func renderUserBlock(text string, width int) string {
	body := 0 // no limit
	if width > 2 {
		body = width - 2
	}
	head := promptMark + " " + userLabel
	rows := []string{userBarMarkStyle.Render(head) + userBarStyle.Render(strings.Repeat(" ", max(width-lipgloss.Width(head), 0)))}
	if width <= 0 {
		rows[0] = userBarMarkStyle.Render(head)
	}
	for _, line := range strings.Split(text, "\n") {
		for _, r := range strings.Split(wrapToWidth(line, body), "\n") {
			// One run of colour a row, its indent and its fill in it: the rows of
			// every question are drawn again when the window is resized.
			rows = append(rows, userBarTextStyle.Render("  "+r+strings.Repeat(" ", max(width-2-lipgloss.Width(r), 0))))
		}
	}
	return strings.Join(rows, "\n")
}
