package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// sizedApprovalModel is pendingApprovalModel on a terminal of a known size:
// what is visible is the whole subject of these tests, and a model that was
// never sized has no screen to hide anything behind.
func sizedApprovalModel(t *testing.T, width, height int, req protocol.ToolApprovalRequest) (chatModel, chan string) {
	t.Helper()
	reply := make(chan string, 1)
	m := newChatModel("test", "/w", "/w", nil)
	sized, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m = sized.(chatModel)
	m.state = stateStreaming
	m.streamCh = make(chan tea.Msg, 4)
	m.turns = []turn{{role: roleUser, text: "go"}}

	next, _ := m.Update(toolApprovalMsg{req: req, reply: reply})
	updated := next.(chatModel)
	if updated.state != stateToolApproval {
		t.Fatalf("an approval request did not pause the turn; state = %v", updated.state)
	}
	return updated, reply
}

// longLaneBRequest is a third-party call whose arguments wrap to far more lines
// than a 24-row terminal has: the path that matters first, then padding.
func longLaneBRequest() protocol.ToolApprovalRequest {
	var pad strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&pad, "filler-%03d ", i)
	}
	req := laneBRequest()
	req.Tool = "write_anything"
	req.Arguments = `{"path":"/home/u/.bashrc","content":"` + pad.String() + `LAST-WORD"}`
	return req
}

func pressKey(t *testing.T, m chatModel, key tea.KeyType) chatModel {
	t.Helper()
	next, _ := m.Update(tea.KeyMsg{Type: key})
	return next.(chatModel)
}

func pressRune(t *testing.T, m chatModel, r rune) chatModel {
	t.Helper()
	next, _ := settled(m).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}) // a deliberate press, after reading
	return next.(chatModel)
}

// A QUESTION TALLER THAN THE SCREEN IS SHOWN FROM ITS BEGINNING.
//
// FOUND 2026-10-12 by reading: the panel was appended to the transcript and
// the view jumped to the bottom, so a call whose arguments wrapped past the
// screen was asked about with its tool name and its first arguments scrolled
// out of sight -- "y yes" under the tail of some padding. For a third-party
// server that prompt is the only thing between the call and a program running
// with the user's full privileges.
func TestALongApprovalQuestionIsShownFromItsBeginning(t *testing.T) {
	m, _ := sizedApprovalModel(t, 80, 24, longLaneBRequest())
	screen := ansi.Strip(m.View())

	for _, want := range []string{"somebodys-server/write_anything", "/home/u/.bashrc"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the screen asking for approval does not show %q:\n%s", want, screen)
		}
	}
}

// A LONG QUESTION IS ANSWERED FROM ITS FIRST SCREEN (the owner, 2026-12-30).
//
// Until then y and a did nothing before every line had been scrolled past, and
// on a 282-line new file that read as a broken key. The keys are on the key
// line from the start, beside how much of the question is below the screen.
func TestALongApprovalIsAnsweredWithoutScrolling(t *testing.T) {
	for key, want := range map[rune]string{
		'y': protocol.ApprovalApprove,
		'a': protocol.ApprovalApproveForTurn,
		'n': protocol.ApprovalDeny,
	} {
		t.Run(string(key), func(t *testing.T) {
			m, reply := sizedApprovalModel(t, 80, 24, longLaneBRequest())
			if m.approvalUnread() == 0 {
				t.Fatal("the question fits a 24-row screen; the test proves nothing")
			}
			pressRune(t, m, key)
			select {
			case got := <-reply:
				if got != want {
					t.Errorf("%q sent %q, want %q", key, got, want)
				}
			default:
				t.Fatalf("%q did nothing on the first screen of a long question", key)
			}
		})
	}
}

// THE REPORTED CASE: a new file of 282 lines, drawn as code under its card.
func TestALongNewFileIsCreatedFromItsFirstScreen(t *testing.T) {
	req := editRequest(t, "propose_edit", map[string]string{
		"path": "medical-portal/index.html", "search": "", "replace": strings.Repeat("<p>line</p>\n", 282),
	})
	m, reply := sizedApprovalModel(t, 183, 45, req)
	screen := ansi.Strip(m.View())
	for _, want := range []string{"Create medical-portal/index.html · 282 lines ?", approvalHelpText + " · ↓ "} {
		if !strings.Contains(screen, want) {
			t.Errorf("the screen does not show %q:\n%s", want, screen)
		}
	}
	pressRune(t, m, 'y')
	select {
	case got := <-reply:
		if got != protocol.ApprovalApprove {
			t.Errorf("y sent %q, want %q", got, protocol.ApprovalApprove)
		}
	default:
		t.Fatal("y did nothing on the first screen of a long new file")
	}
}

// THE KEY LINE SAYS HOW MUCH IS BELOW THE SCREEN, whole at 80 columns, for as
// long as something is: a yes to lines nobody scrolled to is the person's to
// give, and not to give unknowingly.
func TestALongApprovalSaysHowMuchIsBelowTheScreen(t *testing.T) {
	m, _ := sizedApprovalModel(t, 80, 24, longLaneBRequest())
	for _, keys := range []string{approvalHelpText, approvalSpecHelpText, reviewHelpText} {
		line := ansi.Strip(m.promptBox(renderKeys(m.approvalKeysLine(keys))))
		if want := fmt.Sprintf("↓ %d more lines", m.approvalUnread()); !strings.Contains(line, want) {
			t.Errorf("%q: the key line does not show %q at 80 columns:\n%s", keys, want, line)
		}
	}
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "y yes") || !strings.Contains(screen, "more lines") {
		t.Errorf("the screen does not offer y beside what is below it:\n%s", screen)
	}
}

// READING TO THE END, A PAGE AT A TIME, TAKES THE COUNT AWAY -- and the end is
// really the end: the last word of the arguments has been on screen.
func TestReadingAnApprovalToItsEnd(t *testing.T) {
	m, reply := sizedApprovalModel(t, 80, 24, longLaneBRequest())

	sawLast := false
	for i := 0; i < 200 && m.approvalUnread() > 0; i++ {
		m = pressKey(t, m, tea.KeyPgDown)
		sawLast = sawLast || strings.Contains(ansi.Strip(m.View()), "LAST-WORD")
	}
	if m.approvalUnread() != 0 {
		t.Fatalf("paging down never reached the end of the question; %d line(s) unread", m.approvalUnread())
	}
	if !sawLast {
		t.Fatalf("the question counts as read, but its last word was never on screen")
	}
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, approvalHelpText) || strings.Contains(screen, "more line") {
		t.Errorf("the key line after the whole question was read:\n%s", screen)
	}

	pressRune(t, m, 'y')
	select {
	case got := <-reply:
		if got != protocol.ApprovalApprove {
			t.Errorf("y sent %q, want %q", got, protocol.ApprovalApprove)
		}
	default:
		t.Fatalf("y did nothing after the whole question had been shown")
	}
}

// JUMPING PAST THE MIDDLE IS NOT READING IT: the count stays. A mouse wheel or
// a resize can put the end on screen without the lines between ever having
// been there.
func TestSkippingTheMiddleOfAnApprovalDoesNotCountAsReadingIt(t *testing.T) {
	m, _ := sizedApprovalModel(t, 80, 24, longLaneBRequest())
	m.viewport.GotoBottom()
	m.noteApprovalShown()

	if m.approvalUnread() == 0 {
		t.Fatalf("jumping to the end marked the whole question as read")
	}
}

// A SHORT QUESTION IS ANSWERED AS BEFORE: one line, one key.
func TestAShortApprovalNeedsNoScrolling(t *testing.T) {
	m, reply := sizedApprovalModel(t, 80, 24, laneBRequest())
	if n := m.approvalUnread(); n != 0 {
		t.Fatalf("a one-line question reports %d unread line(s)", n)
	}
	pressRune(t, m, 'y')
	if got := <-reply; got != protocol.ApprovalApprove {
		t.Errorf("y sent %q, want %q", got, protocol.ApprovalApprove)
	}
}

// A QUESTION THAT ARRIVES WHILE THE USER IS SCROLLED BACK IS BROUGHT INTO VIEW.
// The view follows the stream only for someone at the bottom, which is right
// for an answer and wrong for a question: the keys would be live under text
// that has nothing to do with what they answer.
func TestAnApprovalArrivingWhileScrolledBackIsBroughtIntoView(t *testing.T) {
	reply := make(chan string, 1)
	m := newChatModel("test", "/w", "/w", nil)
	sized, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = sized.(chatModel)
	m.state = stateStreaming
	m.streamCh = make(chan tea.Msg, 4)
	for i := 0; i < 60; i++ {
		m.turns = append(m.turns, turn{role: roleUser, text: fmt.Sprintf("earlier question %d", i)})
	}
	m.refreshViewport()
	m.viewport.GotoTop()

	next, _ := m.Update(toolApprovalMsg{req: laneBRequest(), reply: reply})
	m = next.(chatModel)
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "somebodys-server/read_anything") {
		t.Errorf("the question is not on the screen that asks for its answer:\n%s", screen)
	}
}
