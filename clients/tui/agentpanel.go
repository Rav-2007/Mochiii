package tui

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// THE CHAT READS AS AN AGENT AT WORK (owner, 2026-12-20, with a picture of one and
// their own screen beside it: "it simply looks something which is in a normal
// message, it doesn't even look like agent chat. add it formal"). In the picture
// what Mochiii does is a panel: its name, what it is doing and for how long, and
// under that its steps, ticked off, with the one being done last.
//
//	╭────────────────────────────────────────╮
//	│ ✦ Mochiii  Working…                12s │
//	│ ✓ Read   main.go · 3 KB                │
//	│ ⠹ Run    go test ./... …               │
//	╰────────────────────────────────────────╯
//
// While a turn runs the panel is the last thing in the chat and is redrawn as the
// steps come in; its bottom edge runs from pink to blue, like the prompt's. When
// the answer goes on, or the turn ends, the steps stay behind as a card that says
// how many there were and how long they took. The words of an answer are never
// inside one: a drag over them copies only them.
//
// THE TURNS THEMSELVES ARE NOT CHANGED FOR IT. One answer is one turn and each call
// is one, as they are counted, saved, folded and sent; shownTurns makes the list
// that is drawn out of them, every time, and nothing keeps it.

// roleSteps is a run of calls drawn as one card. It is in the list shownTurns makes
// and never in chatModel.turns.
const roleSteps turnRole = roleDaemonRefused + 1

// panelPart is what drawing the panel needs to know of a turn.
type panelPart struct {
	// said is how much of the answer had been written when this turn was added,
	// in bytes; 0 when none had, or no turn was running. from and till are when it
	// was added and last changed, in seconds since the question, and run is which
	// question that was (thinkingGen).
	said, from, till, run int
	// steps and spent are a roleSteps turn's calls and how long they took.
	steps []activityView
	spent int
	// continued is a part of an answer whose header is already above it.
	continued bool
}

// place records where in the answer, and when, a turn is added (appendTurn).
func (m *chatModel) place(t turn) turn {
	if m.streamCh == nil {
		return t
	}
	t.panel.from, t.panel.till, t.panel.run = m.elapsed.secs, m.elapsed.secs, m.thinkingGen
	if i := m.streamAssistant; i >= 0 && i < len(m.turns) && turnShown(m.turns[i]) {
		t.panel.said = len(m.turns[i].text)
	}
	return t
}

// replacedBy is the turn a call's line becomes when the call moves on: in the same
// place, changed now.
func (t turn) replacedBy(next turn, secs int) turn {
	next.panel = t.panel
	next.panel.till = max(secs, t.panel.from)
	return next
}

// shownTurns is the chat as it is drawn: the calls of a run as one card, an answer
// that went on after them in the parts it was written in, and no answer that says
// nothing. at is where in the list the part being written is, -1 for nowhere;
// writing is the same for turns. run is the question being answered, -1 for none.
//
// A TURN THAT IS IN THE LIST STAYS WHERE IT IS AND AS IT IS as turns are added,
// apart from the last card and the part being written. What has been printed is
// found again by its place and its words (inlineBase), so a list that changed higher
// up would print the whole chat twice. It is why a part keeps its blank lines (they
// draw nothing at its ends) and why a card takes no calls of another question.
func shownTurns(turns []turn, writing, run int) (shown []turn, at int) {
	if !slices.ContainsFunc(turns, func(t turn) bool {
		return t.role == roleActivity || t.panel.said > 0 || !turnShown(t)
	}) {
		return turns, writing // the same list: nothing to allocate for a plain chat
	}
	shown, at = make([]turn, 0, len(turns)+2), -1
	answer, done := -1, 0 // the answer the turns after it belong to, and how much of it is in shown
	part := func(to int) {
		if answer < 0 {
			return
		}
		t := turns[answer]
		if to = min(to, len(t.text)); to <= done || strings.TrimSpace(t.text[done:to]) == "" {
			return
		}
		n := len(shown)
		t.panel = panelPart{continued: done > 0 || n > 0 && shown[n-1].role == roleSteps}
		t.text, done = t.text[done:to], to
		shown = append(shown, t)
	}
	rest := func() {
		if n := len(shown); answer >= 0 {
			if part(len(turns[answer].text)); answer == writing && len(shown) > n {
				at = n
			}
		}
	}
	for i, t := range turns {
		switch {
		case t.role == roleAssistant && !t.plainAnswer():
			rest()
			answer, done = i, 0
			continue
		case t.role == roleUser:
			rest()
			answer = -1
		case t.panel.said > 0:
			part(t.panel.said)
		default:
			rest()
		}
		if t.role != roleActivity || t.act == nil {
			if turnShown(t) {
				shown = append(shown, t)
			}
			continue
		}
		step := *t.act
		if step.state == activityRunning && t.panel.run != run {
			step.state, step.meta = activityRefused, "stopped" // the turn ended before the call did
		}
		if n := len(shown) - 1; n >= 0 && shown[n].role == roleSteps && shown[n].panel.run == t.panel.run {
			p := &shown[n].panel
			p.steps = append(p.steps, step)
			p.spent = max(p.spent, t.panel.till-p.from)
			continue
		}
		shown = append(shown, turn{role: roleSteps, panel: panelPart{run: t.panel.run,
			from: t.panel.from, steps: []activityView{step}, spent: t.panel.till - t.panel.from}})
	}
	rest()
	return shown, at
}

// shownNow is shownTurns for this chat as it stands.
func (m *chatModel) shownNow() (shown []turn, at int) {
	if m.streamCh == nil {
		return shownTurns(m.turns, -1, -1)
	}
	return shownTurns(m.turns, m.streamAssistant, m.thinkingGen)
}

// takeLiveSteps takes the card still being added to off the end of the list, for the
// panel to draw (workPanel).
func (m *chatModel) takeLiveSteps(shown []turn) []turn {
	m.liveSteps = nil
	if n := len(shown); m.streamCh != nil && n > 0 && shown[n-1].role == roleSteps {
		m.liveSteps = shown[n-1].panel.steps
		return shown[:n-1]
	}
	return shown
}

// stepsOpen reports whether turn k of the list shown may still change: a call in it
// is running, or it is the last thing and the next call would join it.
func stepsOpen(shown []turn, k int) bool {
	return shown[k].role == roleSteps && (k == len(shown)-1 ||
		slices.ContainsFunc(shown[k].panel.steps, func(v activityView) bool { return v.state == activityRunning }))
}

// sameShown reports whether a drawing made from p is still the one for q.
func (p panelPart) sameShown(q panelPart) bool {
	return p.continued == q.continued && p.spent == q.spent && slices.Equal(p.steps, q.steps)
}

// renderReply draws an answer, or the part of one that goes on under its header.
func renderReply(t turn, width int) string {
	if t.panel.continued {
		return renderAnswerContinued(t.text, width)
	}
	return renderAnswer(t.text, width)
}

// panelHeader is Mochiii's name, said after it, and the time at the right end.
func panelHeader(said string, secs, width int) string {
	left := mdStyles[penLabel].Render(assistantLabel) + "  " + assistantStyle.Render(said)
	if secs <= 0 { // a clock set back is not drawn either
		return left
	}
	right := statusLineStyle.Render(elapsedText(secs))
	if width <= 0 {
		return left + "  " + right
	}
	return padToWidth(left, max(width-lipgloss.Width(right)-1, 0)) + " " + right
}

// renderSteps draws a finished run of calls: in a box, or as plain rows where there
// is no width to draw one to (renderCard says when).
func renderSteps(p panelPart, width int) string {
	boxed := width >= cardMinWidth
	inner := width
	if boxed {
		inner -= promptBoxSides
	}
	rows := make([]string, 0, len(p.steps)+1)
	rows = append(rows, panelHeader(fmt.Sprintf("%d step%s", len(p.steps), plural(len(p.steps))), p.spent, inner))
	for _, v := range p.steps {
		rows = append(rows, renderActivity(v, inner))
	}
	if !boxed {
		return strings.Join(rows, "\n")
	}
	return boxRows(rows, width, true)
}

// boxRows puts rows in a box width columns wide; quiet leaves its bottom edge grey.
func boxRows(rows []string, width int, quiet bool) string {
	side := promptEdgeStyle.Render(promptSide)
	var b strings.Builder
	b.WriteString(boxEdge(width, true, true, ""))
	for _, r := range rows {
		b.WriteString("\n" + side + " " + padToWidth(r, width-promptBoxSides) + " " + side)
	}
	b.WriteString("\n" + boxEdge(width, false, quiet, ""))
	return b.String()
}

const (
	// panelMinHeight is the shortest window the panel has its box in: under it the
	// rows are worth more to the answer.
	panelMinHeight = 16
	// panelStepsMin and panelStepsMax are how many of the steps it lists, by the
	// height of the window: the newest, and only the newest without a box. The card
	// left behind has all of them.
	panelStepsMin, panelStepsMax = 3, 8

	panelNext    = "Preparing the response"
	panelWriting = "Writing the response"
	panelWaiting = "Waiting for your answer"
)

// workPanel is the panel of the turn in flight, "" when none is drawn.
//
// DRAWN ONCE PER CHANGE, NOT PER TOKEN. It is on screen while an answer streams, and
// the chat is redrawn for every token: styling even one line of it each time took the
// allocations per token from under 45 to 55 (renderbench_test.go). So the last one
// drawn is kept, with everything it was drawn from.
func (m *chatModel) workPanel() string {
	working := m.workingShown()
	if !working && len(m.liveSteps) == 0 {
		return ""
	}
	key := panelKey{working: working, width: m.viewport.Width, most: 1,
		frame: m.thinkingFrame % len(workingFrames), secs: m.elapsed.secs,
		thinking: m.thinkingOnly(), writing: !m.awaitingAnswer() && m.liveSteps == nil, profile: lipgloss.ColorProfile()}
	if m.height >= panelMinHeight {
		key.boxed, key.most = key.width >= cardMinWidth, min(max((m.height-20)/2, panelStepsMin), panelStepsMax)
	}
	if working {
		key.wait = m.waitText()
	}
	panelCache.Lock()
	defer panelCache.Unlock()
	if panelCache.out == "" || panelCache.key != key || !slices.Equal(panelCache.steps, m.liveSteps) {
		panelCache.key, panelCache.steps, panelCache.out = key, m.liveSteps, key.draw(m.liveSteps)
	}
	return panelCache.out
}

// panelKey is what the panel is drawn from, besides its steps.
type panelKey struct {
	working, boxed, thinking, writing bool
	width, most, frame, secs          int
	wait                              string // what is waited for in place of the next step (waitText)
	profile                           termenv.Profile
}

// panelCache is shared by every model; the tests run them side by side.
var panelCache struct {
	sync.Mutex
	key   panelKey
	steps []activityView
	out   string
}

func (k panelKey) draw(steps []activityView) string {
	inner := k.width
	if k.boxed {
		inner -= promptBoxSides
	}
	said, next := "Working…", panelNext
	switch {
	case !k.working:
		said = panelWaiting
	case k.thinking:
		said = "Thinking…"
	case k.writing:
		next = panelWriting
	}
	rows := []string{panelHeader(said, k.secs, inner)}
	if hidden := len(steps) - k.most; hidden > 0 {
		steps = steps[hidden:]
		if k.most > 1 {
			rows = append(rows, statusLineStyle.Render(fmt.Sprintf("… %d earlier step%s", hidden, plural(hidden))))
		}
	}
	running, spin := false, activityTargetStyle.Render(workingFrames[k.frame])
	for _, v := range steps {
		row := renderActivity(v, inner)
		if v.state == activityRunning && k.working {
			running = true
			row = spin + strings.TrimPrefix(row, activityTargetStyle.Render(v.glyph()))
		}
		rows = append(rows, row)
	}
	switch {
	case k.wait != "":
		rows = append(rows, spin+" "+inkNoteStyle.Render(k.wait))
	case k.working && !running:
		rows = append(rows, spin+" "+activityTargetStyle.Render(next))
	}
	for i, r := range rows {
		if inner > 0 && ansi.StringWidth(r) > inner {
			rows[i] = ansi.Truncate(r, inner, "…")
		}
	}
	if !k.boxed {
		return strings.Join(rows, "\n")
	}
	return boxRows(rows, k.width, !k.working)
}
