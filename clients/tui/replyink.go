package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// WHAT MOCHIII SAYS ITSELF, WITH ITS PARTS TOLD APART (owner, 2026-12-19:
// "enhance the UI/UX of this terminal, a little more"). A command's reply, a
// note and the keys line were each one flat grey, so the command to type next
// looked like the words round it. The colours are the answer's two, blue and
// grey, and the two that already mean something under the prompt: green for
// works, amber for look here (styles.go).
//
// ONLY COLOUR IS ADDED. The text is the same to the character, so what is
// copied, searched and tested does not change. And only Mochiii's own words:
// /git and /search show other people's text, which is drawn as it came.

var (
	inkCommandStyle = lipgloss.NewStyle().Foreground(colorBlue)
	inkNoteStyle    = lipgloss.NewStyle().Foreground(colorAmber)
	inkGoodStyle    = lipgloss.NewStyle().Foreground(colorGreen)
	inkKeyStyle     = lipgloss.NewStyle().Foreground(colorSteel)
	slashNameStyle  = lipgloss.NewStyle().Foreground(colorBlue)

	// inkMarks is what is picked out of a line: a command, or a line's opening
	// mark. A command is a "/word" at the start or after a space or a bracket,
	// with nothing path-like after it.
	inkMarks = regexp.MustCompile(`(?:^|[ (])/[a-z][a-z-]*|^ *(?:NOTE:|Note:|⚠|✓)`)
)

// renderCommandReply is a command's own reply: the label, then the text.
func renderCommandReply(t turn) string {
	if t.verbatim {
		return renderPlainAnswer(t.text)
	}
	return mdStyles[penMarker].Render(assistantLabel) + inkReply(t.text, assistantStyle)
}

// inkReply draws text in body's style, with its commands, its headings and the
// marks that open a line picked out.
func inkReply(text string, body lipgloss.Style) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = inkLine(line, body)
	}
	return strings.Join(lines, "\n")
}

func inkLine(line string, body lipgloss.Style) string {
	if isReplyHeading(line) {
		return mdStyles[penHeading].Render(line)
	}
	var b strings.Builder
	put := func(text string, style lipgloss.Style) {
		if text != "" {
			b.WriteString(style.Render(text))
		}
	}
	at := 0
	for _, hit := range inkMarks.FindAllStringIndex(line, -1) {
		from, to := hit[0], hit[1]
		style := inkNoteStyle
		if slash := strings.IndexByte(line[from:to], '/'); slash >= 0 {
			from += slash
			if !isCommandAt(line, from, to) {
				continue
			}
			style = inkCommandStyle
		} else if strings.HasSuffix(line[from:to], "✓") {
			style = inkGoodStyle
		}
		put(line[at:from], body)
		put(line[from:to], style)
		at = to
	}
	put(line[at:], body)
	return b.String()
}

// isCommandAt reports whether line[from:to] is a command this client has, and
// not the start of a path or an address ("/mcp/servers.json").
func isCommandAt(line string, from, to int) bool {
	if to < len(line) {
		if c := line[to]; c == '/' || c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' ||
			c == '.' && to+1 < len(line) && line[to+1] != ' ' {
			return false
		}
	}
	return lookupSlash(line[from+1:to]) != nil
}

// isReplyHeading reports whether line is the title of the lines under it, as
// in /help: a few words from the first column, ending in a colon.
func isReplyHeading(line string) bool {
	return len(line) > 1 && len(line) <= 32 && line[0] != ' ' && line[0] != '/' && strings.HasSuffix(line, ":")
}

// renderKeys draws a keys line ("enter send · ctrl+n new"): each key in blue
// grey and what it does in grey, so a key is found without reading the line.
func renderKeys(text string) string {
	parts := strings.Split(text, " · ")
	for i, part := range parts {
		key, does, _ := strings.Cut(part, " ")
		parts[i] = inkKeyStyle.Render(key)
		if does != "" {
			parts[i] += statusLineStyle.Render(" " + does)
		}
	}
	return strings.Join(parts, statusLineStyle.Render(" · "))
}

// renderHint is the first screen's line of what can be typed (welcome.go).
func renderHint(text string) string { return renderKeys(text) }
