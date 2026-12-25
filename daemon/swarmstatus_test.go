package main

import (
	"io"
	"log"
	"testing"

	"mochiii/protocol"
)

// ONLY THE LATEST STATUS IS HELD: while a question is open a swarm's status is
// sent every change and every 2 s, and the board needs only the newest, so a
// later one replaces the held one in place. Two swarms keep one each, and a
// tool call is never taken for a status.
func TestSwarmHeldStatusKeepsOnlyTheLatest(t *testing.T) {
	var written []protocol.TokenResponse
	conn := newSwarmConn(func(r protocol.TokenResponse) error {
		written = append(written, r)
		return nil
	}, nil, log.New(io.Discard, "", 0))
	status := func(id, phase string) {
		resp := protocol.TokenResponse{}
		resp.SwarmStatus = &protocol.SwarmStatus{ID: id, Phase: phase}
		_ = conn.send(resp)
	}
	step := func(callID string) {
		a := activity(callID, protocol.ToolPhaseRunning)
		_ = conn.send(protocol.TokenResponse{ToolActivity: &a})
	}

	conn.asking = true
	status("s1", protocol.SwarmPhaseRunning)
	step("s1") // a call whose id is the swarm's: its own row
	for range 50 {
		status("s1", protocol.SwarmPhaseRunning)
	}
	status("s2", protocol.SwarmPhaseRunning)
	status("s1", protocol.SwarmPhaseJoining)
	if len(conn.held) != 3 {
		t.Fatalf("held %d events, want 3 (one status a swarm, one call): %+v", len(conn.held), conn.held)
	}
	if st := conn.held[0].SwarmStatus; st == nil || st.ID != "s1" || st.Phase != protocol.SwarmPhaseJoining {
		t.Errorf("the held status is not the latest, in its first place: %+v", conn.held[0])
	}
	if conn.held[1].ToolActivity == nil || conn.held[1].ToolActivity.CallID != "s1" {
		t.Errorf("the call was taken for a status: %+v", conn.held[1])
	}

	conn.answered()
	if len(written) != 3 || conn.dropped != 0 {
		t.Errorf("wrote %d after the answer (dropped %d), want the 3 held", len(written), conn.dropped)
	}
	status("s1", protocol.SwarmPhaseDone)
	if len(written) != 4 || written[3].SwarmStatus.Phase != protocol.SwarmPhaseDone {
		t.Errorf("with no question open a status is not written at once: %d written", len(written))
	}
}
