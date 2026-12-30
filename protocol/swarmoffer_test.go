package protocol

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// THE OFFER IS AN ORDINARY KEY OF THE HANDSHAKE, absent when there is none.
func TestTheSwarmOfferRidesTheHandshakeAsOneKey(t *testing.T) {
	hs := HandshakeResponse{ProtocolVersion: ProtocolVersion, Ok: true, HandshakeExtras: HandshakeExtras{
		SwarmOffer: &SwarmOffer{ID: "20261230-093000-abcd", Goal: "g", Interrupted: true, Done: 1, Units: 3,
			Updated: time.Date(2026, 12, 30, 9, 30, 0, 0, time.UTC)}}}
	data, err := json.Marshal(hs)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top["swarm_offer"] == nil {
		t.Fatalf("no top-level swarm_offer key in %s (%v)", data, err)
	}
	var back HandshakeResponse
	if err := json.Unmarshal(data, &back); err != nil || back.SwarmOffer == nil || *back.SwarmOffer != *hs.SwarmOffer {
		t.Errorf("round trip = %+v (%v), want %+v", back.SwarmOffer, err, hs.SwarmOffer)
	}
	if none, _ := json.Marshal(HandshakeResponse{Ok: true}); strings.Contains(string(none), "swarm_offer") {
		t.Errorf("a handshake with no offer carries the key: %s", none)
	}
}
