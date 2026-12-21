package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"mochiii/editapply"
	"mochiii/protocol"
)

// AN EDIT IS SHOWN AS CODE (owner, 2026-12-21: "when the new code is writing, then
// use green background, if removing code lines then red"): diffview.go.

func editRequest(t *testing.T, tool string, args map[string]string) protocol.ToolApprovalRequest {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.ToolApprovalRequest{Server: "builtin", Tool: tool, Arguments: string(raw), Confined: true}
}

// codeOf is the code in drawn diff rows: each row less its gutter and its fill.
func codeOf(rows []string, gutter int) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(strings.TrimRight(r[gutter:], " ") + "\n")
	}
	return b.String()
}

// A NEW FILE is asked about in words, and its lines are under the card, numbered
// from 1, every one on green and the window's width, every character there.
//
// Neuter checks: draw the added lines on the red ground; leave the fill off.
func TestANewFileIsAskedAsItsLines(t *testing.T) {
	html := "<!DOCTYPE html>\n<html lang=\"en\">\n\t<title>Course Login</title>\n</html>\n"
	req := editRequest(t, "propose_edit", map[string]string{"path": "trail/login.html", "search": "", "replace": html})
	panel := plain(renderApprovalPanel(req, 60))
	card, code, ok := strings.Cut(panel, "╯\n\n")
	if !ok || !strings.Contains(card, "Create trail/login.html · 4 lines ?") || strings.Contains(card, "DOCTYPE") {
		t.Fatalf("the card is:\n%s", panel)
	}
	rows := strings.Split(code, "\n")
	if len(rows) != 4 || !strings.HasPrefix(rows[0], " 1 + <!DOCTYPE html>") || !strings.HasPrefix(rows[2], " 3 +     <title>") {
		t.Errorf("the lines are:\n%s", code)
	}
	for i, r := range rows {
		if w := lipgloss.Width(r); w != 60 {
			t.Errorf("row %d is %d wide: %q", i, w, r)
		}
	}
	if got := codeOf(rows, 5); got != strings.ReplaceAll(html, "\t", "    ") {
		t.Errorf("the code shown is not the code written:\n%q\nwant\n%q", got, html)
	}
	withColorProfile(t, termenv.ANSI256, func() {
		drawn := renderApprovalPanel(req, 60)
		if !strings.Contains(drawn, "48;5;22") || strings.Contains(drawn, "48;5;52") {
			t.Errorf("a new file's lines are not on green alone: %q", drawn)
		}
	})
}

// AN EDIT shows what comes out on red, then what goes in on green; a long line goes
// on under itself, and nothing of it is lost.
//
// Neuter check: draw the new lines before the old.
func TestAnEditShowsWhatGoesAndWhatComes(t *testing.T) {
	long := "return " + strings.Repeat("x + ", 30) + "END"
	req := editRequest(t, "propose_edit", map[string]string{"path": "app.go", "search": "a := 1\nb := 2", "replace": "a := 3\n" + long + "\nc := 4"})
	panel := plain(renderApprovalPanel(req, 50))
	card, code, _ := strings.Cut(panel, "╯\n\n")
	if !strings.Contains(card, "Edit app.go: replace 2 lines with 3 ?") {
		t.Errorf("the card is:\n%s", card)
	}
	rows := strings.Split(code, "\n")
	if !strings.HasPrefix(rows[0], " - a := 1") || !strings.HasPrefix(rows[1], " - b := 2") || !strings.HasPrefix(rows[2], " + a := 3") {
		t.Errorf("the lines are:\n%s", code)
	}
	// Compared without spaces: a row's fill cannot be told from the space it was cut at.
	if joined := strings.Join(strings.Fields(codeOf(rows[3:len(rows)-1], 3)), ""); joined != strings.ReplaceAll(long, " ", "") {
		t.Errorf("the long line is drawn as %q", joined)
	}
	withColorProfile(t, termenv.ANSI256, func() {
		drawn := renderApprovalPanel(req, 50)
		if cut, add := strings.Index(drawn, "48;5;52"), strings.Index(drawn, "48;5;22"); cut < 0 || add < cut {
			t.Errorf("red then green, want both: %d %d", cut, add)
		}
	})
}

// ONLY AN EDIT, AND ALL OF IT. A call with a field beyond an edit's own is asked
// about with its arguments written out, as any other call is; the answer to an
// edit is recorded by its file.
//
// Neuter check: drop the count of fields in asEditCall.
func TestOnlyAnEditIsDrawnAsOne(t *testing.T) {
	extra := editRequest(t, "propose_edit", map[string]string{"path": "a.go", "search": "", "replace": "x", "mode": "force"})
	if got := plain(renderApprovalPanel(extra, 100)); !strings.Contains(got, `"mode": "force"`) && !strings.Contains(got, `"mode":"force"`) {
		t.Errorf("a field beyond an edit's own is not shown:\n%s", got)
	}
	other := protocol.ToolApprovalRequest{Server: "notes", Tool: "propose_edit", Arguments: `{"path":"a","search":"","replace":"x"}`}
	if _, ok := asEditCall(other); ok {
		t.Error("another server's propose_edit is drawn as Mochiii's")
	}
	req := editRequest(t, "propose_edit", map[string]string{"path": "trail/login.html", "search": "", "replace": "x"})
	if got := approvalOutcomeLine(req, protocol.ApprovalApprove); got != "✓ approved new file trail/login.html" {
		t.Errorf("the answer is recorded as %q", got)
	}
	ast := editRequest(t, "propose_ast_edit", map[string]string{"path": "a.go", "symbol": "Run", "replace": "func Run() {}\n"})
	if got := plain(renderApprovalPanel(ast, 80)); !strings.Contains(got, "Replace Run in a.go with 1 line ?") || !strings.Contains(got, " + func Run() {}") {
		t.Errorf("an AST edit reads:\n%s", got)
	}
	evil := editRequest(t, "propose_edit", map[string]string{"path": "a\x1b[2J.go", "search": "", "replace": "x\x1b]0;owned\x07"})
	if v := sanEscapeViolation(renderApprovalPanel(evil, 80)); v != "" {
		t.Errorf("the model's text reached the screen raw: %s", v)
	}
}

// THE EDIT REVIEW draws the same lines, numbered from where the edit is in the file.
func TestTheReviewNumbersTheLinesInTheFile(t *testing.T) {
	p := &editapply.PreparedEdit{Block: editapply.EditBlock{FilePath: "app.go", Search: "a\nb", Replace: "c"}, StartLine: 9, EndLine: 10, SyntaxNote: "ok"}
	got := plain(renderReviewPanel("", 0, 1, p, 40))
	for _, want := range []string{"\n  9 - a", "\n 10 - b", "\n  9 + c"} {
		if !strings.Contains(got, want) {
			t.Errorf("the review is missing %q:\n%s", want, got)
		}
	}
	if unbounded := renderDiff("", "a", 0, 0); plain(unbounded) != " + a" {
		t.Errorf("at width 0 a line is %q", plain(unbounded))
	}
}
