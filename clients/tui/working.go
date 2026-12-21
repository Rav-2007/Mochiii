package tui

import (
	"fmt"
	"time"
)

// THE CHAT SAYS IT IS WORKING FOR AS LONG AS IT IS (owner, 2026-11-21: "show any
// indicator while it working"). Until then the one line was "💭 thinking", and
// only until the answer's first word: once a reply had started, nothing at the
// end of the chat moved while a tool ran or the model worked out its next step
// -- only a small spinner on the line above the prompt, easy to miss.
//
// Now the chat ends in one line for the whole turn, from the question to the
// last word: a spinner, "thinking" until anything has happened and "working"
// once a tool has run or the answer has begun, and the key that stops it. It is not there while a question waits for
// you (that panel is the thing to look at) nor during a rate-limit wait, which
// says its own countdown in the same place (ratewait.go).
//
// IT IS A PANEL SINCE 2026-12-20 (owner, twice, with a picture of the session): who
// is working, on what and for how long, and the steps so far -- agentpanel.go. The
// key that stops it is on the row under the prompt, where every other key is
// (withStatusLine).

// workingFrames is the spinner, one frame a tick (thinkingInterval).
var workingFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// turnClock is how long the turn in flight has been running. The time is read when
// a tick arrives and kept as whole seconds, so drawing it asks nobody the time
// (renderprofile.go) and a frame drawn twice is the same frame.
type turnClock struct {
	began time.Time
	secs  int
}

// tickWorking moves the line on by one frame.
func (m *chatModel) tickWorking(now time.Time) {
	m.thinkingFrame++
	m.elapsed.secs = int(now.Sub(m.elapsed.began) / time.Second) // below zero, after a clock set back, is not drawn
}

// elapsedText is a number of seconds as the line writes it: "12s", "3m 04s",
// "1h 02m".
func elapsedText(secs int) string {
	switch {
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm %02ds", secs/60, secs%60)
	}
	return fmt.Sprintf("%dh %02dm", secs/3600, secs/60%60)
}

// workingShown reports whether the panel says so: a turn is running and is
// not waiting on the person.
func (m chatModel) workingShown() bool {
	return m.turnInFlight()
}

// withIndicator puts the panel at the end of the chat, after a blank line when
// there is chat above it -- in one concatenation (refreshViewport).
func withIndicator(content, line string) string {
	sep := ""
	if content != "" {
		sep = turnSeparator
	}
	return content + sep + line
}
