package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"mochiii/protocol"
)

// A UNIT ADDED DURING THE RUN (the owner's rule, 2026-12-26): with
// auto-approve on, nobody reads the diff before it is applied, so the person
// answers the card; with it off, the client answers it and the review lists
// the unit. The master's plan card is untouched: auto-approve never answers it.
//
// Neuter check: drop the Added case in autoCovers and the card is asked with
// auto-approve off, and never with it on... both directions fail here.
func TestAnAddedUnitIsAskedOnlyUnderAutoApprove(t *testing.T) {
	m := newTestModel()
	m.streamCh = make(chan tea.Msg)
	req := planCard()
	req.SwarmPlan.Added = &protocol.SwarmAdded{By: "w2", Why: "the handlers need docs"}
	req.Auto = &protocol.AutoVerdict{}

	m.autoApprove = false
	if !m.autoCovers(req) {
		t.Error("with auto-approve off, the client did not answer the added unit (the review lists it)")
	}
	m.autoApprove = true
	if m.autoCovers(req) {
		t.Error("with auto-approve on, the added unit was answered without the person")
	}
	q, body := swarmApproval(req, 80)
	if !strings.Contains(q, "Add a unit to the running swarm") || !strings.Contains(q, "w2") ||
		!strings.Contains(body, "why: the handlers need docs") {
		t.Errorf("card: %q\n%s", q, body)
	}
	plain := planCard()
	m.autoApprove = false
	if m.autoCovers(plain) {
		t.Error("the master's plan card was answered with auto-approve off")
	}
}

// THE BOARD SAYS WHAT THE GUARD SEES: a writer it warned about, or stopped.
func TestTheBoardShowsTheGuard(t *testing.T) {
	for drift, want := range map[string]string{"warn": "may be drifting", "stopped": "stopped for drifting", "": ""} {
		c := protocol.SwarmChild{ID: "w1", Kind: protocol.SwarmKindWriter, State: protocol.SwarmChildRunning, Unit: "u1", Drift: drift}
		row := swarmChildRow(c, "", protocol.SwarmUnit{ID: "u1", Title: "status"}, nil, false, 0)
		switch {
		case want != "" && !strings.Contains(row, want):
			t.Errorf("drift %q: %q", drift, row)
		case want == "" && strings.Contains(row, "drifting"):
			t.Errorf("no drift: %q", row)
		}
	}
}
