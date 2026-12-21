package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// THE CHAT READS AS AN AGENT AT WORK (owner, 2026-12-20: "it doesn't even look like
// agent chat. add it formal"): agentpanel.go.

// feed gives an inline chat each message in turn, the way the program does --
// every print acknowledged before the next message -- and returns everything
// printed into the terminal's scrollback.
func feed(t *testing.T, m chatModel, msgs ...tea.Msg) (chatModel, string) {
	t.Helper()
	var all strings.Builder
	keep := func(out string) {
		if out != "" {
			all.WriteString(plain(out) + "\n")
		}
	}
	for _, msg := range msgs {
		var out string
		m, out = step(t, m, msg)
		keep(out)
		for i := 0; m.inline.inFlight && i < 20; i++ {
			m, out = ack(t, m)
			keep(out)
		}
	}
	return m, all.String()
}

func live(m chatModel) string { return trimLineEnds(plain(m.viewport.View())) }

// WHILE MOCHIII WORKS ITS STEPS ARE IN THE PANEL, the one running with the spinner,
// and nothing of them is printed; when the answer goes on they are left behind as a
// card that says how many there were, and the answer goes on under it.
//
// Neuter checks: drop takeLiveSteps -- the steps are drawn twice; make stepsOpen
// return false -- a running step is printed.
func TestTheStepsAreInThePanelThenACard(t *testing.T) {
	m := inlineSession(t, 100, 30)
	m, printed := feed(t, m, toolActivityMsg{call("c1", "read_file", "main.go", protocol.ToolPhaseRunning, 0)})
	screen := live(m)
	if strings.Contains(printed, "main.go") || strings.Count(screen, "main.go") != 1 {
		t.Fatalf("a running step must be drawn once, in the panel, and not printed; printed %q, screen:\n%s", printed, screen)
	}
	if !strings.Contains(screen, "│ ✦ Mochiii  Working…") || !strings.Contains(screen, workingFrames[0]+" Read   main.go …") {
		t.Errorf("the panel does not show the running step:\n%s", screen)
	}
	m, more := feed(t, m, toolActivityMsg{call("c1", "read_file", "main.go", protocol.ToolPhaseSucceeded, 2048)},
		toolActivityMsg{call("c2", "list_directory", ".", protocol.ToolPhaseSucceeded, 300)})
	if printed += more; strings.Contains(printed, "main.go") {
		t.Fatalf("a card still being added to was printed: %q", printed)
	}
	if screen = live(m); !strings.Contains(screen, "✓ Read   main.go · 2 KB") || !strings.Contains(screen, panelNext) {
		t.Errorf("with no step running the panel says what comes next:\n%s", screen)
	}
	m, more = feed(t, m, tokenMsg("The build hangs in retry.go.\n\n"), streamDoneMsg{})
	printed += more
	if strings.Count(printed, "main.go") != 1 || !strings.Contains(printed, "✦ Mochiii  2 steps") {
		t.Errorf("the steps are not left behind as one card:\n%s", printed)
	}
	card, answer := strings.Index(printed, "2 steps"), strings.Index(printed, "The build hangs")
	if card < 0 || answer < card {
		t.Errorf("the answer is not under its steps:\n%s", printed)
	}
	if strings.Contains(printed[card:], assistantLabel+"\n") {
		t.Errorf("the answer under the card has a header of its own:\n%s", printed)
	}
	if screen = live(m); strings.Contains(screen, "Working…") {
		t.Errorf("the panel outlived the turn:\n%s", screen)
	}
}

// WHAT IS SAID BEFORE THE STEPS STAYS ABOVE THEM, and what is said after them comes
// under them, with no second header -- one answer turn as it is kept and sent.
//
// Neuter check: drop the `said` of place -- the whole answer is drawn above the card.
func TestAnAnswerIsDrawnAroundItsSteps(t *testing.T) {
	m := inlineSession(t, 100, 40)
	m.inline.on = false // the whole chat in one piece
	m, _ = feed(t, m, tokenMsg("I will check the weather.\n\n*Checking current sources on the web…*\n\n"),
		toolActivityMsg{call("c1", "web_search", "weather today", protocol.ToolPhaseSucceeded, 900)},
		tokenMsg("It is 14 °C and clear."), streamDoneMsg{})
	if n := len(buildHistory(m.turns)); n != 2 {
		t.Errorf("the conversation sent is %d messages, want the question and the one answer", n)
	}
	shown, _ := m.shownNow()
	got := trimLineEnds(plain(renderTranscript(shown, 100)))
	want := []string{"✦ Mochiii\nI will check the weather.", "Checking current sources on the web…",
		"✦ Mochiii  1 step", "✓ Search web weather today", "It is 14 °C and clear."}
	at := 0
	for _, w := range want {
		i := strings.Index(got[at:], w)
		if i < 0 {
			t.Fatalf("%q is missing, or out of order:\n%s", w, got)
		}
		at += i + len(w)
	}
	if n := strings.Count(got, assistantLabel+"\n"); n != 1 {
		t.Errorf("the answer has %d headers, want 1:\n%s", n, got)
	}
	if v := live(m); !strings.Contains(v, "It is 14 °C") || !strings.Contains(v, "✓ Search web") {
		t.Errorf("the screen is not the drawn chat:\n%s", v)
	}
}

// A CALL THE TURN ENDED BEFORE IS "STOPPED", and stays so under the next question,
// whose steps go in a card of their own.
//
// Neuter check: compare no run in shownTurns -- the old call is running again.
func TestAStepLeftRunningIsStopped(t *testing.T) {
	m := inlineSession(t, 100, 30)
	m, printed := feed(t, m, toolActivityMsg{call("c1", "run_command", "make", protocol.ToolPhaseRunning, 0)}, streamDoneMsg{})
	if !strings.Contains(printed, "✗ Run    make · stopped") {
		t.Fatalf("a call the turn ended before reads:\n%s", printed)
	}
	m = typeText(m, "again")
	m, _ = pressEnter(m)
	m, more := feed(t, m, toolActivityMsg{call("c1", "read_file", "a.go", protocol.ToolPhaseRunning, 0)})
	if strings.Contains(more, "make") || strings.Count(live(m), "make") != 0 {
		t.Errorf("the last question's call is drawn again:\nprinted %q\nscreen:\n%s", more, live(m))
	}
	shown, _ := m.shownNow()
	if n := len(shown); n < 2 || shown[n-1].role != roleSteps || len(shown[n-1].panel.steps) != 1 {
		t.Errorf("the new question's call joined the old card: %+v", shown)
	}
}

// EVERY ROW OF THE PANEL IS THE WINDOW'S WIDTH, it lists the newest steps and says
// how many more there were, and a short window has the rows without the box.
//
// Neuter check: drop the hidden steps -- a long run is taller than the window.
func TestThePanelFitsTheWindow(t *testing.T) {
	for _, size := range [][2]int{{cardMinWidth, 30}, {60, 20}, {100, 30}, {184, 45}, {80, 12}, {24, 30}} {
		m := inlineSession(t, size[0], size[1])
		for i := range 30 {
			m.noteToolActivity(call(string(rune('a'+i)), "read_file", strings.Repeat("deep/", 12)+"file.go", protocol.ToolPhaseSucceeded, 10))
		}
		m.refreshViewport()
		panel := plain(m.workPanel())
		rows := strings.Split(panel, "\n")
		boxed := strings.HasPrefix(panel, "╭")
		if boxed != (size[1] >= panelMinHeight && m.viewport.Width >= cardMinWidth) {
			t.Errorf("at %v the panel is boxed: %v", size, boxed)
		}
		if len(rows) > max(size[1]/2, 5) {
			t.Errorf("at %v the panel is %d rows", size, len(rows))
		}
		for i, r := range rows {
			if w := lipgloss.Width(r); boxed && w != m.viewport.Width || w > m.viewport.Width {
				t.Errorf("at %v row %d is %d wide: %q", size, i, w, r)
			}
		}
		if boxed && !strings.Contains(panel, "earlier steps") {
			t.Errorf("at %v the panel does not say steps were left out:\n%s", size, panel)
		}
	}
}

// /COPY HAS THE CARD WITHOUT ITS BOX, and the answer whole.
func TestCopyHasTheStepsWithoutABox(t *testing.T) {
	m := inlineSession(t, 100, 30)
	m.noteToolActivity(call("c1", "read_file", "main.go", protocol.ToolPhaseSucceeded, 10))
	m.appendAnswer("Done.")
	m.state, m.streamCh = stateIdle, nil
	shown, _ := m.shownNow()
	got := plain(renderTranscript(shown, 0))
	if strings.ContainsAny(got, "╭│╰") || !strings.Contains(got, "✦ Mochiii  1 step\n✓ Read   main.go · 10 bytes\n\nDone.") {
		t.Errorf("/copy's chat is:\n%s", got)
	}
	if ansi.Strip(got) != got {
		t.Error("plain is not plain")
	}
}

// A CARD IS ONE QUESTION'S CALLS: two runs of calls with nothing between them --
// the parts of a long task -- are two cards, so a card already printed is never
// added to.
//
// Neuter check: join a call to the card before it whatever its run.
func TestACardTakesTheCallsOfOneQuestion(t *testing.T) {
	v := activityView{state: activityDone, verb: "Read", target: "a.go"}
	turns := []turn{
		{role: roleActivity, act: &v, panel: panelPart{run: 1}},
		{role: roleActivity, act: &v, panel: panelPart{run: 2}},
		{role: roleActivity, act: &v, panel: panelPart{run: 2}},
	}
	shown, _ := shownTurns(turns, -1, -1)
	if len(shown) != 2 || len(shown[0].panel.steps) != 1 || len(shown[1].panel.steps) != 2 {
		t.Errorf("the calls of two questions are drawn as %d cards: %+v", len(shown), shown)
	}
}

// A CARD IS TOLD FROM ANOTHER BY ITS STEPS, by the render cache and by what inline
// mode remembers having printed: it has no text of its own to differ in.
//
// Neuter checks: leave panel out of the cache's key, or the steps out of inlineFP.
func TestACardIsKnownByItsSteps(t *testing.T) {
	a := activityView{state: activityDone, verb: "Read", target: "a.go"}
	b := activityView{state: activityDone, verb: "List", target: "."}
	one := []turn{{role: roleSteps, panel: panelPart{steps: []activityView{a}}}}
	two := []turn{{role: roleSteps, panel: panelPart{steps: []activityView{a, b}}}}
	var cache transcriptCache
	cache.render(one, 80)
	if got, want := cache.render(two, 80), renderTranscript(two, 80); got != want {
		t.Errorf("the cache drew a card with a step more as it was:\n%s\nwant:\n%s", plain(got), plain(want))
	}
	if inlineFP(one[0]) == inlineFP(two[0]) {
		t.Error("two cards with different steps have one fingerprint: a chat replaced by another would not be printed")
	}
}
