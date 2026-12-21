package tui

import (
	"errors"
	"strings"
	"testing"
)

// THE REPORTED BUG, AS A TEST.
//
// Live, against a stopped daemon: five prompts in a row, five "You: ..." lines,
// and not one word underneath any of them. The failure WAS reported -- into
// m.statusErr, a single header line that each identical failure overwrote with
// identical text, so it read as a stale line from earlier rather than as five
// fresh refusals. The transcript, which is where a reader looking for their
// answer is actually looking, said nothing at all.
const severedDetail = "daemon not found (expected a lockfile at /run/user/1000/mochiii/daemon-e06123af88966937.lock)"

func TestAPromptThatNeverLeftIsRecordedInTheTranscript(t *testing.T) {
	m := newTestModel()
	m = typeText(m, "who is the current cm of tamil nadu")
	m, _ = pressEnter(m)

	updated, _ := m.Update(streamErrMsg{err: errors.New(severedDetail)})
	m = updated.(chatModel)

	var severed []turn
	for _, tn := range m.turns {
		if tn.role == roleSevered {
			severed = append(severed, tn)
		}
	}
	if len(severed) != 1 {
		t.Fatalf("got %d severed turn(s), want 1 — the transcript records the failure nowhere", len(severed))
	}
	// VERBATIM. A marker that looks striking and swallows the daemon's own
	// words would be a worse bug than the silence it replaced.
	if severed[0].text != severedDetail {
		t.Errorf("severed turn text = %q, want the daemon's error unchanged", severed[0].text)
	}
	// The header keeps working; this is an addition, not a replacement.
	if m.statusErr != severedDetail {
		t.Errorf("statusErr = %q, want the error still in the header too", m.statusErr)
	}

	rendered := renderTranscript(m.turns, 200) // wide enough for its path on one row
	if !strings.Contains(cardWords(rendered), severedDetail) {
		t.Error("the rendered transcript does not contain the error text")
	}
	if !strings.Contains(rendered, "LINK SEVERED") {
		t.Error("the rendered transcript carries no severed marker")
	}
}

// The actual reported experience: several failures in a row. Each must leave
// its own mark, under the message that caused it.
func TestEveryFailedPromptLeavesItsOwnMark(t *testing.T) {
	m := newTestModel()
	for _, prompt := range []string{"who is the current cm of tamil nadu", "hi", "klnkjb", "mbjj", "m"} {
		m = typeText(m, prompt)
		m, _ = pressEnter(m)
		updated, _ := m.Update(streamErrMsg{err: errors.New(severedDetail)})
		m = updated.(chatModel)
	}

	n := 0
	for _, tn := range m.turns {
		if tn.role == roleSevered {
			n++
		}
	}
	if n != 5 {
		t.Fatalf("got %d severed marker(s) for 5 failed prompts, want 5", n)
	}
	// Interleaved, so each marker sits under its own prompt rather than
	// collecting at the end.
	for i := 0; i+1 < len(m.turns); i += 2 {
		if m.turns[i].role != roleUser || m.turns[i+1].role != roleSevered {
			t.Fatalf("turn %d/%d = %v/%v, want user then severed", i, i+1, m.turns[i].role, m.turns[i+1].role)
		}
	}
}

// A MESSAGE THAT NEVER LEFT MUST NEVER REACH THE MODEL AS THOUGH IT HAD.
// roleSevered is display-only, exactly like roleSystem.
func TestSeveredTurnsAreNeverSentAsHistory(t *testing.T) {
	turns := []turn{
		{role: roleUser, text: "who is the current cm of tamil nadu"},
		{role: roleSevered, text: severedDetail},
		{role: roleUser, text: "hi"},
		{role: roleSevered, text: severedDetail},
	}
	history := buildHistory(turns)
	if len(history) != 2 {
		t.Fatalf("history has %d turn(s), want 2 (the two user prompts only)", len(history))
	}
	for _, h := range history {
		if strings.Contains(h.Content, "LINK SEVERED") || strings.Contains(h.Content, "daemon not found") {
			t.Errorf("TUI chrome leaked into model history: %+v", h)
		}
		if h.Role != "user" {
			t.Errorf("unexpected role %q in history", h.Role)
		}
	}
}

// A failure PART-WAY through keeps the existing behaviour: the partial answer
// is marked incomplete and no severed marker is added, because the prompt did
// reach the daemon. The two failures are different events and must not look
// alike.
func TestAMidStreamFailureIsNotMarkedSevered(t *testing.T) {
	m := newTestModel()
	m = typeText(m, "explain goroutines")
	m, _ = pressEnter(m)
	updated, _ := m.Update(tokenMsg("A goroutine is"))
	m = updated.(chatModel)
	updated, _ = m.Update(streamErrMsg{err: errors.New("connection reset by peer")})
	m = updated.(chatModel)

	for _, tn := range m.turns {
		if tn.role == roleSevered {
			t.Fatal("a mid-stream drop was marked as never-sent; the prompt did reach the daemon")
		}
	}
	// The pre-existing path still fires.
	marked := false
	for _, h := range buildHistory(m.turns) {
		if h.Incomplete != "" {
			marked = true
		}
	}
	if !marked {
		t.Error("the partial answer lost its incomplete marking")
	}
}
