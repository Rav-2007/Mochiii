package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// AN EDIT IS SHOWN AS CODE (owner, 2026-12-21, with an approval that read
// `Allow propose_edit: {"path": "trail/login.html", "search": "", "replace":
// "<!DOCTYPE html>\n<html lang=\"en\">…` as one paragraph: "it is completely
// unclear and fuzzy, make it look formal which is easy to understand ... when the
// new code is writing, then use green background, if removing code lines then
// red").
//
// The card asks the question in words -- "Create trail/login.html · 112 lines ?",
// "Edit app.go: replace 3 lines with 5 ?" -- and under it are the lines, as they
// will be in the file: what goes on green, what comes out on red, each with its
// number where it is known and a + or a - for a terminal without colour. Below the
// card, not in it: code is what people copy.
//
// STILL ALL OF IT. The approval binds to a digest of the arguments, so every
// character of them is shown (renderApprovalPanel): the path in the question, and
// the old and the new text line for line. Only a call that is exactly an edit --
// those fields and no others, every one a string -- is drawn this way; anything
// else is asked as before, with its arguments written out.

var (
	diffAddBg = lipgloss.CompleteAdaptiveColor{
		Light: lipgloss.CompleteColor{TrueColor: "#dafbe1", ANSI256: "194", ANSI: "2"},
		Dark:  lipgloss.CompleteColor{TrueColor: "#173d26", ANSI256: "22", ANSI: "2"},
	}
	diffCutBg = lipgloss.CompleteAdaptiveColor{
		Light: lipgloss.CompleteColor{TrueColor: "#ffebe9", ANSI256: "224", ANSI: "1"},
		Dark:  lipgloss.CompleteColor{TrueColor: "#4a1d23", ANSI256: "52", ANSI: "1"},
	}
	diffCodeInk = lipgloss.CompleteAdaptiveColor{
		Light: lipgloss.CompleteColor{TrueColor: "#1f2328", ANSI256: "235", ANSI: "0"},
		Dark:  lipgloss.CompleteColor{TrueColor: "#e6edf3", ANSI256: "255", ANSI: "7"},
	}
	diffAddSignInk = lipgloss.CompleteAdaptiveColor{
		Light: lipgloss.CompleteColor{TrueColor: "#1a7f37", ANSI256: "28", ANSI: "2"},
		Dark:  lipgloss.CompleteColor{TrueColor: "#7ee2a8", ANSI256: "114", ANSI: "10"},
	}
	diffCutSignInk = lipgloss.CompleteAdaptiveColor{
		Light: lipgloss.CompleteColor{TrueColor: "#cf222e", ANSI256: "160", ANSI: "1"},
		Dark:  lipgloss.CompleteColor{TrueColor: "#ffa198", ANSI256: "217", ANSI: "9"},
	}

	diffAddCodeStyle   = lipgloss.NewStyle().Background(diffAddBg).Foreground(diffCodeInk)
	diffAddGutterStyle = lipgloss.NewStyle().Background(diffAddBg).Foreground(diffAddSignInk)
	diffCutCodeStyle   = lipgloss.NewStyle().Background(diffCutBg).Foreground(diffCodeInk)
	diffCutGutterStyle = lipgloss.NewStyle().Background(diffCutBg).Foreground(diffCutSignInk)
)

// renderDiff draws the lines taken out (cut) and the lines put in (add), in that
// order, each row the width of the window. from is the number of the first line in
// the file, 0 when it is not known; at width 0 nothing is wrapped or filled.
func renderDiff(cut, add string, from, width int) string {
	cutLines, addLines := diffLines(cut), diffLines(add)
	digits := 0
	if from > 0 {
		digits = len(strconv.Itoa(from + max(len(cutLines), len(addLines)) - 1))
	}
	var rows []string
	side := func(lines []string, sign string, gutterStyle, codeStyle lipgloss.Style) {
		for i, line := range lines {
			gutter := " " + sign + " "
			if digits > 0 {
				gutter = fmt.Sprintf(" %*d %s ", digits, from+i, sign)
			}
			room := width - ansi.StringWidth(gutter)
			parts := []string{line}
			if width > 0 && room > 0 {
				parts = strings.Split(ansi.Hardwrap(line, room, true), "\n")
			}
			for j, part := range parts {
				if j > 0 {
					gutter = strings.Repeat(" ", ansi.StringWidth(gutter)) // a long line goes on under itself
				}
				fill := ""
				if width > 0 {
					fill = strings.Repeat(" ", max(room-ansi.StringWidth(part), 0))
				}
				rows = append(rows, gutterStyle.Render(gutter)+codeStyle.Render(part+fill))
			}
		}
	}
	side(cutLines, "-", diffCutGutterStyle, diffCutCodeStyle)
	side(addLines, "+", diffAddGutterStyle, diffAddCodeStyle)
	return strings.Join(rows, "\n")
}

// diffLines is text as the lines of a file: none for no text, and no empty line
// after a closing newline. A tab is drawn as four spaces; it has no width to wrap by.
func diffLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\t", "    "), "\n"), "\n")
	return lines
}

// editCall is an edit the model asks to make: propose_edit's path, search and
// replace, or propose_ast_edit's path, symbol and replace.
type editCall struct {
	path, search, symbol, replace string
	ast                           bool
}

// asEditCall reads req as an edit. ok is false for anything that is not exactly
// one: another tool, another server, or a field more or less than the tool's own.
func asEditCall(req protocol.ToolApprovalRequest) (e editCall, ok bool) {
	if req.Server != "builtin" || req.Tool != "propose_edit" && req.Tool != "propose_ast_edit" {
		return e, false
	}
	var args map[string]any
	if json.Unmarshal([]byte(req.Arguments), &args) != nil || len(args) != 3 {
		return e, false
	}
	str := func(k string) (string, bool) {
		v, is := args[k].(string)
		return sanitizeText(v), is
	}
	e.ast = req.Tool == "propose_ast_edit"
	var okPath, okOld, okNew bool
	e.path, okPath = str("path")
	if e.ast {
		e.symbol, okOld = str("symbol")
	} else {
		e.search, okOld = str("search")
	}
	e.replace, okNew = str("replace")
	return e, okPath && okOld && okNew && e.path != ""
}

// question is what the card asks about the edit.
func (e editCall) question() string {
	n := len(diffLines(e.replace))
	switch {
	case e.ast:
		return fmt.Sprintf("Replace %s in %s with %d line%s ?", oneLine(e.symbol), oneLine(e.path), n, plural(n))
	case e.search == "":
		return fmt.Sprintf("Create %s · %d line%s ?", oneLine(e.path), n, plural(n))
	}
	cut := len(diffLines(e.search))
	return fmt.Sprintf("Edit %s: replace %d line%s with %d ?", oneLine(e.path), cut, plural(cut), n)
}

// subject is the edit as the step that records the answer names it.
func (e editCall) subject() string {
	if !e.ast && e.search == "" {
		return "new file " + oneLine(e.path)
	}
	return "edit to " + oneLine(e.path)
}

// editApproval is the question the approval card asks, and the code under it: an
// edit's lines, or "" for any other call.
func editApproval(req protocol.ToolApprovalRequest, width int) (question, code string) {
	e, ok := asEditCall(req)
	if !ok {
		return approvalQuestion(req), ""
	}
	from := 0
	if !e.ast && e.search == "" {
		from = 1 // a new file: these are its lines from the first
	}
	return e.question(), "\n\n" + renderDiff(e.search, e.replace, from, width)
}

// approvalName is what an answer to req is said to be about (approvalOutcomeLine).
func approvalName(req protocol.ToolApprovalRequest) string {
	if e, ok := asEditCall(req); ok {
		return e.subject()
	}
	return strings.TrimPrefix(req.Server+"__"+req.Tool, "builtin__")
}
