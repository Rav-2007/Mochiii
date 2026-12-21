package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// cardWords is what a card says, on one line: without its box, and without the
// breaks its text was wrapped at.
func cardWords(rendered string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("╭", "", "╮", "", "╰", "", "╯", "", promptSide, "", promptRule, "").
		Replace(ansi.Strip(rendered))), " ")
}

// cardTurns is one of each thing the chat draws as a card.
func cardTurns() map[string]turn {
	const long = "see /connect or " + severedDetail + " 你好世界 /a/very/long/path/that/has/no/space/in/it/at/all/and/goes/on/and/on/and/on/past/the/edge.go\tend"
	return map[string]turn{
		"not sent":      {role: roleSevered, text: long},
		"dropped":       {role: roleUnanswered, text: long},
		"refused":       {role: roleProviderRefused, text: long},
		"own limit":     {role: roleDaemonRefused, text: long},
		"lost approval": {role: roleApprovalLost, text: "✗ approval expired — it did not run\n" + long},
		"note":          {role: roleSystem, text: noteOpening + long + "\n" + noteOpening + "and another"},
		"a key":         {role: roleAssistant, local: true, card: true, text: "Connect a working key\n" + long + "\n\npress Esc"},
	}
}

// EVERY ROW OF A CARD IS EXACTLY THE WINDOW'S WIDTH, and the wrap that runs over
// the whole transcript afterwards leaves it alone: a column too many folds a row,
// and a fold in a box reads as damage.
//
// Neuter check: draw a card two columns too wide in renderCard.
func TestACardIsAsWideAsTheWindow(t *testing.T) {
	for name, tn := range cardTurns() {
		for w := cardMinWidth; w <= 200; w++ {
			out := renderTurnBlock(tn, w)
			for i, row := range strings.Split(out, "\n") {
				if got := lipgloss.Width(row); got != w {
					t.Fatalf("%s at %d: row %d is %d columns: %q", name, w, i, got, ansi.Strip(row))
				}
			}
			if wrapToWidth(out, w) != out {
				t.Fatalf("%s at %d: the transcript's wrap changed the card", name, w)
			}
		}
	}
}

// NOTHING IN A CARD IS CUT: the daemon's own words are the point of it. A word
// longer than the card is broken over rows, so letters are compared, not words.
// Without room for a box, and for /copy (width 0), it is the words with nothing
// round them.
//
// Neuter check: skip the wrap in renderCard -- the end of every long line goes.
func TestACardSaysAllOfIt(t *testing.T) {
	letters := func(s string) string { return strings.Join(strings.Fields(s), "") }
	for name, tn := range cardTurns() {
		want := letters(strings.ReplaceAll(tn.text, noteOpening, ""))
		for w := -5; w <= 200; w++ {
			out := ansi.Strip(renderTurnBlock(tn, w))
			if !strings.Contains(letters(cardWords(out)), want) {
				t.Fatalf("%s at %d lost words:\n%s", name, w, out)
			}
			if boxed := strings.ContainsAny(out, "╭│─"); boxed != (w >= cardMinWidth) {
				t.Fatalf("%s at %d: boxed is %v", name, w, boxed)
			}
		}
	}
}

// The colour of the words holds on every row, the side's does not run into them,
// and the command and the key to press are picked out -- wherever the text wraps.
//
// Neuter check: colour the text before it is wrapped.
func TestACardsRowsKeepTheirColour(t *testing.T) {
	withColorProfile(t, termenv.ANSI256, func() {
		out := renderTurnBlock(cardTurns()["a key"], 60)
		rows := strings.Split(out, "\n")
		for i, row := range rows[2 : len(rows)-1] {
			words := strings.TrimSpace(strings.Trim(ansi.Strip(row), promptSide+" "))
			if words != "" && !strings.Contains(row, "38;5;252m") && !strings.Contains(row, "38;5;75m") {
				t.Errorf("row %d is in the terminal's own colour: %q", i, row)
			}
		}
		for _, want := range []string{inkCommandStyle.Render("/connect"), inkCommandStyle.Render("Esc")} {
			if !strings.Contains(out, want) {
				t.Errorf("%q is not picked out:\n%s", want, out)
			}
		}
	})
}

// A card and the same words without one are different drawings, so one kept for
// the other would be wrong: the cache and the record of what was printed both
// tell them apart.
func TestACardIsNotTakenForTheSameWords(t *testing.T) {
	plain := turn{role: roleAssistant, local: true, text: "Title\nbody"}
	card := plain
	card.card = true
	var c transcriptCache
	for _, tn := range []turn{plain, card, plain} {
		if got, want := c.render([]turn{tn}, 60), renderTranscript([]turn{tn}, 60); got != want {
			t.Errorf("card %v was drawn as:\n%s\nwant:\n%s", tn.card, got, want)
		}
	}
	if inlineFP(plain) == inlineFP(card) {
		t.Error("a printed card has the fingerprint of the plain words")
	}
}

// Answers and other people's text are never in a card: they are what is copied.
func TestAnAnswerIsNotACard(t *testing.T) {
	for _, tn := range []turn{
		{role: roleAssistant, text: "Note: this is the model's\n\n```go\nx := 1\n```"},
		{role: roleAssistant, local: true, verbatim: true, text: "Note: a commit's message"},
		{role: roleUser, text: "Note: what I asked"},
		{role: roleSystem, text: "Indexed. Code search is on for this folder."},
	} {
		if out := ansi.Strip(renderTurnBlock(tn, 80)); strings.ContainsAny(out, "╭╰") {
			t.Errorf("%q is drawn as a card:\n%s", tn.text, out)
		}
	}
}
