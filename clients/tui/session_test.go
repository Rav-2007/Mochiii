package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"mochiii/protocol"
)

// THE SESSION LOOKS LIKE THE OPENING (owner, 2026-12-20, with a picture of it: "it
// must be formal and minimalist same as the opening of mochiii now").

// inlineSession is an inline chat with a question just sent.
func inlineSession(t *testing.T, width, height int) chatModel {
	t.Helper()
	m := homeModel(t, width, height)
	m = typeText(m, "why does it hang")
	m, _ = pressEnter(m)
	return m
}

// WHO IS WORKING AND FOR HOW LONG heads the panel at the end of the chat, and the
// time moves with the ticks, not with the drawing.
//
// Neuter check: leave secs out of panelKey -- the second panel is the first.
func TestThePanelSaysForHowLong(t *testing.T) {
	asked := time.Now()
	m := inlineSession(t, 100, 30)
	rows := strings.Split(plain(m.workPanel()), "\n")
	if len(rows) != 4 || strings.TrimSpace(strings.Trim(rows[1], "│")) != "✦ Mochiii  Thinking…" ||
		strings.TrimSpace(strings.Trim(rows[2], "│")) != workingFrames[0]+" "+panelNext {
		t.Errorf("the panel starts as:\n%s", strings.Join(rows, "\n"))
	}
	began := m.elapsed.began
	if began.Before(asked) || began.After(time.Now()) { // the clock starts with the question
		t.Fatalf("the turn began at %v", began)
	}
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{{12 * time.Second, "12s"}, {184 * time.Second, "3m 04s"}, {3725 * time.Second, "1h 02m"}} {
		m.tickWorking(began.Add(tc.after))
		m.thinkingFrame = 0 // the same frame each time: only the time is different
		head := strings.Split(plain(m.workPanel()), "\n")[1]
		if !strings.HasSuffix(head, " "+tc.want+" │") || !strings.Contains(head, "Thinking…") {
			t.Errorf("after %v the panel's header is %q, want it to end in %q", tc.after, head, tc.want)
		}
	}
	m.tickWorking(began.Add(-time.Hour)) // a clock set back
	if got := plain(m.workPanel()); strings.Contains(got, "-") {
		t.Errorf("a clock set back gives %q", got)
	}
}

// THE ROW ABOVE AN INLINE CHAT'S PROMPT IS BLANK while nothing needs saying there:
// the last line of the chat says it is working, a failed prompt has its card. What
// is said nowhere else still is: an error after part of an answer, a spec, a paste
// that was cut.
//
// Neuter checks: drop the role switch in chatHeader -- the error is said twice;
// return "" always -- the broken-off answer's error is said nowhere.
func TestTheRowAboveThePromptSaysOnlyWhatNothingElseDoes(t *testing.T) {
	m := inlineSession(t, 100, 30)
	if got := m.renderHeader(); got != "" {
		t.Errorf("while a turn runs the row says %q", plain(got))
	}
	boom := streamErrMsg{err: errors.New("the provider went away"), sent: true}

	next, _ := m.Update(boom)
	if got := plain(next.(chatModel).renderHeader()); got != "" {
		t.Errorf("under a failed prompt's card the row says %q", got)
	}

	next, _ = m.Update(tokenMsg("Half an ans"))
	next, _ = next.(chatModel).Update(boom)
	broken := next.(chatModel)
	if got := plain(broken.renderHeader()); got != "  error: the provider went away" {
		t.Errorf("after a broken-off answer the row says %q", got)
	}

	broken.state = stateIdle
	broken.activeSpec = "specs/login.md"
	if got := plain(broken.renderHeader()); got != "  spec: login" {
		t.Errorf("with a spec active the row says %q", got)
	}
	for _, w := range []int{100, 20, 8} {
		broken.state, broken.width = stateError, w
		if got := lipgloss.Width(broken.renderHeader()); got > w {
			t.Errorf("at %d columns the row is %d wide", w, got)
		}
	}
}

// A QUESTION IS A CARD: its title, the question in full, what it risks. The model's
// words in it are not coloured as if they were Mochiii's commands.
//
// Neuter check: drop asIs from the question's part -- /connect is picked out.
func TestAnApprovalIsACard(t *testing.T) {
	long := "echo /connect Esc " + strings.Repeat("a-long-argument ", 20) + "END"
	req := protocol.ToolApprovalRequest{Server: "builtin", Tool: "sandbox_exec", Confined: true, InPlace: true,
		Arguments: `{"command":"` + long + `"}`}
	for _, w := range []int{cardMinWidth, 60, 100} {
		rows := strings.Split(plain(renderApprovalPanel(req, w)), "\n")
		for i, r := range rows {
			if lipgloss.Width(r) != w {
				t.Errorf("at %d columns row %d is %d wide: %q", w, i, lipgloss.Width(r), r)
			}
		}
		if !strings.HasPrefix(rows[1], "│ "+approvalTitle) {
			t.Errorf("at %d columns the card is titled %q", w, rows[1])
		}
		said := cardWords(renderApprovalPanel(req, w))
		if !strings.Contains(strings.ReplaceAll(said, " ", ""), strings.ReplaceAll(long, " ", "")) || !strings.Contains(strings.ReplaceAll(said, " ", ""), "REALPROJECT") {
			t.Errorf("at %d columns part of the question is missing:\n%s", w, said)
		}
	}
	withColorProfile(t, termenv.ANSI256, func() {
		if panel := renderApprovalPanel(req, 100); strings.Contains(panel, inkCommandStyle.Render("/connect")) || strings.Contains(panel, inkCommandStyle.Render("Esc")) {
			t.Errorf("the command's own text is coloured as Mochiii's: %q", panel)
		}
	})
}

// WHAT WAS ANSWERED IS A STEP AMONG THE STEPS, with no blank lines round it and no
// "builtin__"; a no is red like a call that did not happen.
//
// Neuter check: record it as a roleSystem turn -- blank lines come back.
func TestTheAnswerToAQuestionIsAStep(t *testing.T) {
	m := inlineSession(t, 100, 30)
	m.inline.on = false // the whole chat in one piece
	m.turns = nil
	m.noteToolActivity(call("c1", "read_file", "a.go", protocol.ToolPhaseSucceeded, 10))
	for _, decision := range []string{protocol.ApprovalApprove, protocol.ApprovalDeny} {
		next, _ := m.Update(toolApprovalMsg{req: protocol.ToolApprovalRequest{Server: "builtin", Tool: "run_command", Arguments: `{"command":"make"}`}, reply: make(chan string, 1)})
		next, _ = next.(chatModel).answerApproval(decision)
		m = next.(chatModel)
	}
	want := "✓ Read   a.go · 10 bytes\n✓ Approved run_command\n✗ Denied run_command"
	if got := plain(renderTranscript(m.turns, 100)); got != want {
		t.Errorf("the steps read:\n%s\nwant:\n%s", got, want)
	}
	if len(buildHistory(m.turns)) != 0 {
		t.Error("an answer to a question is sent to the model as part of the conversation")
	}
	evil := approvalTurn("✓ approved notes__\x1b[2Jtool")
	if v := sanEscapeViolation(renderSystemTurn(evil, 80)); v != "" {
		t.Errorf("a server's tool name reached the screen raw: %s", v)
	}
}

// NO GAP ABOVE A QUESTION: with every step printed, the card is one blank row under
// them.
//
// Neuter check: drop the TrimLeft in setLive.
func TestAQuestionIsDrawnRightUnderItsSteps(t *testing.T) {
	m := inlineSession(t, 100, 30)
	next, _ := m.Update(toolActivityMsg{call("c1", "read_file", "a.go", protocol.ToolPhaseSucceeded, 10)})
	m = next.(chatModel)
	for i := 0; i < 4; i++ { // everything final reaches the terminal
		next, _ = m.Update(inlinePrintedMsg{})
		m = next.(chatModel)
	}
	next, _ = m.Update(toolApprovalMsg{req: inProjectRequest(), reply: make(chan string, 1)})
	lines := strings.Split(plain(next.(chatModel).View()), "\n")
	if lines[0] != "" || !strings.HasPrefix(lines[1], "╭") {
		t.Errorf("the program's own rows start:\n%s", strings.Join(lines[:min(6, len(lines))], "\n"))
	}
}

// THE LAST ROW NEVER LOSES WHAT MATTERS MOST: the key that stops a running turn,
// and that auto-approve is on.
//
// Neuter check: put auto-approve first in actionRow's running row -- at 30 columns
// the key is cut off.
func TestTheLastRowKeepsTheStopKeyAndAutoApprove(t *testing.T) {
	for w := 24; w <= 140; w += 4 {
		m := inlineSession(t, w, 30)
		m.whoami = "ravi-kiran@SCARX"
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlAt})
		m = next.(chatModel)
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		last := lines[len(lines)-1]
		if !strings.HasPrefix(last, "  "+interruptHelpText) {
			t.Errorf("at %d columns the stop key is not on the last row: %q", w, last)
		}
		if w >= 36 && !strings.Contains(last, autoMarkOn+" auto") {
			t.Errorf("at %d columns auto-approve being on is not on the last row: %q", w, last)
		}
		if got := lipgloss.Width(last); got > w-promptBoxSides/2 {
			t.Errorf("at %d columns the last row is %d wide: %q", w, got, last)
		}
	}
}
