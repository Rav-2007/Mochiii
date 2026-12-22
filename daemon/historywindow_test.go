package main

import (
	"fmt"
	"testing"

	"mochiii/protocol"
)

// 2026-12-02: the history budget scales with the model's context window, so a
// large-window model keeps far more of the conversation before the oldest is
// folded -- the "ideal size as Claude Code" the owner asked for, where a fixed
// twelve-message cap folded a million-token model after six exchanges. Small,
// mid and unknown windows are unchanged.
func TestHistoryBudgetScalesWithTheWindow(t *testing.T) {
	cases := []struct {
		name       string
		window     int
		wantBytes  int
		wantTurns  int
		scalesPast bool // true when the window lifts the budget above the floor
	}{
		{"unknown window keeps the fixed bytes and no count", 0, maxHistoryBytes, historyNoTurnCap, false},
		{"tiny window stays at the floor", 8_000, maxHistoryBytes, historyNoTurnCap, false},
		{"a window at the floor boundary", maxHistoryBytes / localCharsPerToken, maxHistoryBytes, historyNoTurnCap, false},
		{"large window keeps a share of itself", 1_024_000, int(float64(1_024_000) * localCharsPerToken * foldKeepFraction), historyNoTurnCap, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := historyBytesBudget(tc.window); got != tc.wantBytes {
				t.Errorf("historyBytesBudget(%d) = %d, want %d", tc.window, got, tc.wantBytes)
			}
			if got := historyTurnsBudget(tc.window); got != tc.wantTurns {
				t.Errorf("historyTurnsBudget(%d) = %d, want %d", tc.window, got, tc.wantTurns)
			}
			// Never below today's behaviour.
			if historyBytesBudget(tc.window) < maxHistoryBytes {
				t.Errorf("budget fell below the %d floor", maxHistoryBytes)
			}
			if tc.scalesPast && historyBytesBudget(tc.window) <= maxHistoryBytes {
				t.Error("a large window did not lift the budget above the floor")
			}
		})
	}
}

// THE OWNER'S RULE (2026-12-22): a chat is cut only when it is full. Thirty-two
// short messages -- which the removed twelve-message count folded after six
// exchanges -- are kept whole whatever the window, an unknown one included.
//
// Neuter check: put maxHistoryTurns back as historyCountCap and this fails.
func TestAChatOfShortMessagesIsKeptWholeOnAnyWindow(t *testing.T) {
	const total = maxHistoryTurns + 20
	turns := make([]protocol.Turn, total)
	for i := range turns {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		turns[i] = protocol.Turn{Role: role, Content: fmt.Sprintf("turn-%d", i)}
	}
	if o := prepareHistory(turns, false); o.Truncated || o.KeptTurns != total {
		t.Fatalf("the default budget cut a short chat: kept %d of %d", o.KeptTurns, total)
	}
	for _, window := range []int{0, 8_000, 128_000, 1_024_000} {
		o := prepareHistoryWithin(turns, false, historyTurnsBudget(window), historyBytesBudget(window))
		if o.Truncated || o.KeptTurns != total {
			t.Errorf("window %d cut a short chat: kept %d of %d", window, o.KeptTurns, total)
		}
	}
}

// Past the bytes the window holds, the oldest part goes: that is "full".
func TestAChatPastItsBytesIsCut(t *testing.T) {
	turns := make([]protocol.Turn, 40)
	for i := range turns {
		turns[i] = protocol.Turn{Role: "user", Content: fmt.Sprintf("%02d %s", i, string(make([]byte, 10_000)))}
	}
	o := prepareHistoryWithin(turns, false, historyTurnsBudget(0), historyBytesBudget(0))
	if !o.Truncated || o.KeptTurns >= len(turns) || o.SentBytes > maxHistoryBytes {
		t.Errorf("400 KB of history against a 256 KB budget: truncated %v, kept %d, sent %d bytes", o.Truncated, o.KeptTurns, o.SentBytes)
	}
}
