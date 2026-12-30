package tui

import (
	"fmt"
	"time"

	"mochiii/protocol"
)

// A SWARM CUT OFF, SAID AT LAUNCH (2026-12-30, docs/SWARM_DESIGN.md, "Resuming";
// daemon/swarmresume.go decides, protocol/swarmoffer.go carries it): what
// taskoffer.go does for a long task, in the same shape. A line, never a
// question.

// noteSwarmOffer adds the launch line for a swarm that was cut off, if any.
func (m *chatModel) noteSwarmOffer(o *protocol.SwarmOffer, now time.Time) {
	if note := swarmOfferNote(o, now); note != "" {
		m.appendTurn(turn{role: roleSystem, text: note})
	}
}

// swarmOfferNote is the line for a swarm that was cut off; "" for none.
func swarmOfferNote(o *protocol.SwarmOffer, now time.Time) string {
	if o == nil || o.ID == "" {
		return ""
	}
	s := "↻ Your swarm"
	if goal := oneLineGoal(o.Goal); goal != "" { // the user's own words, read back from a file
		s += " \"" + goal + "\""
	}
	when := chatWhen(protocol.HistoryEntry{Ended: o.Updated.Format(time.RFC3339)}, now)
	if o.Interrupted {
		s += " was interrupted " + when + " when Mochiii stopped"
	} else {
		s += " stopped " + when + " before it finished"
	}
	if o.Units > 0 {
		s += fmt.Sprintf(" · %d of %d unit%s done", o.Done, o.Units, plural(o.Units))
	} else {
		s += " · its plan was not approved yet"
	}
	return s + "\n  /swarm resume carries on · /swarm review shows where it stood"
}
