package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"mochiii/editapply"
	"mochiii/protocol"
)

// WHAT AUTO-APPROVE WROTE IS SHOWN (owner, 2026-12-22, with a screenshot of
// "edits: 8 applied" and eight "▸▸ auto-applied: path" lines: "It is not
// showing the code files modifications and what is it writing and removing").
//
// With auto-approve off, each edit is a card with its lines -- what comes out on
// red, what goes in on green -- and waits for y. With it on, the edit was
// applied without the card ever being drawn, so the chat named the files and
// nothing else. Now each one leaves its lines in the chat, drawn as the card
// draws them (renderDiff), just before it is applied: the summary that follows
// says whether it was.
//
// A LONG EDIT IS CUT at autoEditRows lines, with how many more there are: a new
// file of a thousand lines would push the whole conversation out of sight. The
// file has all of it, and `edits undo` takes all of it back.
//
// It is this client's own record, like the summary under it: never sent to the
// model, never saved (buildHistory keeps only questions and answers).

// roleAutoEdit is one edit auto-approve applied, drawn as its lines.
const roleAutoEdit turnRole = roleSteps + 1

// The colours of an auto-applied edit's word: made, changed, lines taken out.
var (
	autoEditCreateStyle = lipgloss.NewStyle().Foreground(colorGreen).Bold(true)
	autoEditUpdateStyle = lipgloss.NewStyle().Foreground(colorAmber).Bold(true)
	autoEditRemoveStyle = lipgloss.NewStyle().Foreground(colorRed).Bold(true)
)

// autoEditRows is the most lines of one edit drawn in the chat.
const autoEditRows = 60

// autoEdit is what drawing one needs, kept as the turn's text. An edit
// auto-approve applied has Search/Replace; a change a tool made outside review
// (fileChangeEdit) has Kind, and may have To, Lines, Note and Via.
type autoEdit struct {
	Path    string `json:"path"`
	Search  string `json:"search"`
	Replace string `json:"replace"`
	Start   int    `json:"start"`
	Creates bool   `json:"creates"`
	Kind    string `json:"kind,omitempty"`
	To      string `json:"to,omitempty"`
	Lines   int    `json:"lines,omitempty"`
	Note    string `json:"note,omitempty"`
	Via     string `json:"via,omitempty"`
}

// recordAutoEdit puts p's lines in the chat, before it is applied.
func (m *chatModel) recordAutoEdit(p *editapply.PreparedEdit) {
	start := p.StartLine
	if p.Creates {
		start = 1 // a new file: its lines from the first
	}
	m.appendAutoEdit(autoEdit{Path: p.Block.FilePath, Search: p.Block.Search, Replace: p.Block.Replace,
		Start: start, Creates: p.Creates, Via: "auto-approved"})
}

// FILES A TOOL CHANGED OUTSIDE REVIEW ARE SHOWN THE SAME WAY (owner,
// 2026-12-22: "it must show the content where the agent update, create,
// delete, alter"). A delete, a move, and what a shell command wrote come with
// the call's succeeded activity (protocol.ToolActivity.Changes, the daemon's
// filechanges.go), and each is drawn under the call's line as an edit is.

// recordFileChanges puts what a's call changed in the chat.
func (m *chatModel) recordFileChanges(a protocol.ToolActivity) {
	if a.Phase != protocol.ToolPhaseSucceeded {
		return
	}
	via := ""
	if a.Tool == "run_command" || a.Tool == "sandbox_exec" {
		via = "by a command"
	}
	for _, c := range a.Changes {
		m.appendAutoEdit(fileChangeEdit(c, via))
	}
}

// fileChangeEdit is c as an autoEdit.
func fileChangeEdit(c protocol.FileChange, via string) autoEdit {
	return autoEdit{Path: c.Path, Search: c.Before, Replace: c.After, Start: c.Start, Kind: c.Kind,
		To: c.To, Lines: c.Lines, Note: c.Note, Via: via}
}

func (m *chatModel) appendAutoEdit(e autoEdit) {
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	m.appendTurn(turn{role: roleAutoEdit, text: string(raw)})
}

// renderAutoEdit draws one: what it is, then its lines.
func renderAutoEdit(t turn, width int) string {
	var e autoEdit
	if json.Unmarshal([]byte(t.text), &e) != nil {
		return ""
	}
	path := oneLine(sanitizeText(e.Path))
	cut, add := diffLines(sanitizeText(e.Search)), diffLines(sanitizeText(e.Replace))
	// Each kind has its own colour (owner, 2026-12-22): a file made is green, a
	// file changed amber, lines or a file taken out red -- the word, then the path.
	kind := e.Kind
	if kind == "" { // an edit: made when it has nothing to find
		kind = protocol.FileChanged
		if e.Creates || e.Search == "" {
			kind = protocol.FileCreated
		}
	}
	var verb, what string
	var ink lipgloss.Style
	switch {
	case kind == protocol.FileMoved:
		verb, ink = "Moved", autoEditUpdateStyle
		path += statusLineStyle.Render(" → ") + mdStyles[penHeading].Render(oneLine(sanitizeText(e.To)))
	case kind == protocol.FileDeleted:
		verb, ink = "Deleted", autoEditRemoveStyle
		if len(cut) > 0 {
			what = fmt.Sprintf(" · %d line%s taken out", lineTotal(e, cut, add), plural(lineTotal(e, cut, add)))
		}
	case kind == protocol.FileCreated:
		verb, ink = "Created", autoEditCreateStyle
		if len(add) > 0 || e.Note == "" {
			what = fmt.Sprintf(" · %d line%s", lineTotal(e, cut, add), plural(lineTotal(e, cut, add)))
		}
	case len(cut) > 0 && len(add) == 0:
		verb, ink, what = "Removed", autoEditRemoveStyle, fmt.Sprintf(" · %d line%s taken out", len(cut), plural(len(cut)))
	case len(cut) == 0 && len(add) > 0:
		verb, ink, what = "Added", autoEditCreateStyle, fmt.Sprintf(" · %d line%s put in", len(add), plural(len(add)))
	default:
		verb, ink = "Updated", autoEditUpdateStyle
		if len(cut)+len(add) > 0 {
			what = fmt.Sprintf(" · %d line%s replaced with %d", len(cut), plural(len(cut)), len(add))
		}
	}
	if e.Via != "" {
		what += " · " + oneLine(sanitizeText(e.Via))
	}
	head := ink.Render(autoMarkOn+" "+verb) + " " + mdStyles[penHeading].Render(path)
	if kind == protocol.FileMoved {
		head = ink.Render(autoMarkOn+" "+verb) + " " + path
	}
	head += statusLineStyle.Render(what)
	if e.Note != "" {
		head += "\n" + helpStyle.Render("  ("+oneLine(sanitizeText(e.Note))+")")
	}
	// The lines taken out first, then those put in, autoEditRows of them in all.
	more := max(lineTotal(e, cut, add)-autoEditRows, 0)
	shownCut := cut[:min(len(cut), autoEditRows)]
	shownAdd := add[:min(len(add), autoEditRows-len(shownCut))]
	body := renderDiff(strings.Join(shownCut, "\n"), strings.Join(shownAdd, "\n"), e.Start, width)
	if more > 0 {
		where := "in the file"
		if kind == protocol.FileDeleted {
			where = "in Mochiii's trash" // delete_path keeps it there; a command's delete does not
			if e.Via != "" {
				where = "not shown"
			}
		}
		body += "\n" + helpStyle.Render(fmt.Sprintf("  … %d more line%s, %s", more, plural(more), where))
	}
	if body == "" {
		return head
	}
	return head + "\n" + body
}

// lineTotal is how many lines e has in all: the daemon's count when it cut
// them short (protocol.FileChange.Lines), else those it sent.
func lineTotal(e autoEdit, cut, add []string) int {
	return max(e.Lines, len(cut)+len(add))
}
