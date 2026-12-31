package tui

import (
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// THE LAUNCH LINE FOR A SWARM CUT OFF (swarmoffer.go).
func TestTheSwarmOfferLineSaysWhatHappened(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	o := protocol.SwarmOffer{ID: "20261230-100000-abcd", Goal: "add user accounts", Interrupted: true,
		Updated: now.Add(-5 * time.Minute), Done: 1, Units: 3}
	const commands = "\n  /swarm resume carries on · /swarm review shows where it stood"
	for _, c := range []struct {
		change func(*protocol.SwarmOffer)
		want   string
	}{
		{func(*protocol.SwarmOffer) {}, "↻ Your swarm \"add user accounts\" was interrupted 5m ago when Mochiii stopped · 1 of 3 units done"},
		{func(o *protocol.SwarmOffer) { o.Interrupted, o.Units = false, 1 },
			"↻ Your swarm \"add user accounts\" stopped 5m ago before it finished · 1 of 1 unit done"},
		{func(o *protocol.SwarmOffer) { o.Units, o.Done = 0, 0 },
			"↻ Your swarm \"add user accounts\" was interrupted 5m ago when Mochiii stopped · its plan was not approved yet"},
		{func(o *protocol.SwarmOffer) {
			o.Goal = "add \x1b]8;;https://evil.example\x07user\x1b]8;;\x07\n accounts"
		},
			"↻ Your swarm \"add user accounts\" was interrupted 5m ago when Mochiii stopped · 1 of 3 units done"},
	} {
		got := o
		c.change(&got)
		if note := swarmOfferNote(&got, now); note != c.want+commands {
			t.Errorf("got  %q\nwant %q", note, c.want+commands)
		}
	}
	m := newTestModel()
	before := len(m.turns)
	m.noteAtLaunch(protocol.HandshakeExtras{}, now)
	if len(m.turns) != before {
		t.Error("no offer added a line")
	}
	m.noteAtLaunch(protocol.HandshakeExtras{SwarmOffer: &o}, now)
	if len(m.turns) != before+1 || !strings.Contains(m.turns[len(m.turns)-1].text, "/swarm resume") {
		t.Error("an offer did not add one line")
	}
}

func TestOnlyTheLaunchConnectionAsksForASwarmOffer(t *testing.T) {
	onlyTheLaunchDeclares(t, "protocol.CapSwarmOffer")
}
