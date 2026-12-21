package tui

import (
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-isatty"
	"github.com/muesli/termenv"
)

// A DARK NAVY GROUND WHILE THE CHAT IS OPEN (owner, 2026-12-20, with a picture of
// the chat on one; asked whether Mochiii should change the terminal's own colour,
// they chose "dark navy while open"). The terminal is asked to draw its default
// background and text in these two colours, and given its own back at the end.
//
// ONLY A TERMINAL THAT ANSWERS IS CHANGED. Its colours are read first, because
// they are what has to come back, and read again after the change, because the
// colours this client picks for a dark ground are unreadable on a light one that
// ignored the request. One that does not say what it has -- tmux, screen, a
// Windows console as termenv asks it, a plain one -- keeps its own.
//
// GIVEN BACK ON EVERY WAY OUT THIS PROGRAM HAS: main.go calls it as soon as Run
// returns, which is where quitting, every signal (exitsignals_unix.go) and a
// panic in the chat all end up. A kill -9 is not one of them, and leaves the tab
// navy until `reset`.

const (
	groundBack = "#0d0f1a"
	groundText = "#d7dae6"
	// groundEnv set to groundEnvKeep leaves the terminal's colours alone.
	groundEnv     = "MOCHIII_COLORS"
	groundEnvKeep = "terminal"
)

// darkGround changes the terminal's colours, and returns what gives them back:
// something to call in every case, which does nothing when nothing was changed.
// Called by the chat alone, after pinColorProfile.
func darkGround() (giveBack func()) {
	nothing := func() {}
	if os.Getenv(groundEnv) == groundEnvKeep || lipgloss.ColorProfile() == termenv.Ascii ||
		!isatty.IsTerminal(os.Stdout.Fd()) || !isatty.IsTerminal(os.Stdin.Fd()) {
		return nothing
	}
	term := termenv.NewOutput(os.Stdout)
	back, ok := term.BackgroundColor().(termenv.RGBColor) // another type is termenv's guess, not an answer
	if !ok {
		return nothing
	}
	text, ok := term.ForegroundColor().(termenv.RGBColor)
	if !ok {
		return nothing
	}
	put := func(s string) { _, _ = os.Stdout.WriteString(s) } // a terminal that is gone has no colours to keep
	giveBack = func() { put(groundReset(string(text), string(back))) }
	put(groundSet(groundText, groundBack))
	if now, _ := term.BackgroundColor().(termenv.RGBColor); !strings.EqualFold(string(now), groundBack) {
		giveBack()
		return nothing
	}
	lipgloss.SetHasDarkBackground(true)
	return giveBack
}

// groundSet sets the terminal's default text and background (OSC 10 and 11).
func groundSet(text, back string) string {
	return "\x1b]10;" + text + "\x1b\\\x1b]11;" + back + "\x1b\\"
}

// groundReset sets them to what they were, then asks for the terminal's own
// (OSC 110 and 111). Both: not every terminal knows the second, and one that does
// goes back to following its theme, which the first would have pinned.
func groundReset(text, back string) string {
	return groundSet(text, back) + "\x1b]110\x1b\\\x1b]111\x1b\\"
}
