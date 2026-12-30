package protocol

import "time"

// A SWARM THAT WAS CUT OFF, OFFERED AT THE NEXT LAUNCH (docs/SWARM_DESIGN.md,
// "Resuming"; owner, 2026-12-30): what taskoffer.go does for a long task. One
// line, never a question, and no model is called.

// CapSwarmOffer asks the daemon to report a swarm that was cut off
// (HandshakeExtras.SwarmOffer). Declared on the launch connection only: each
// interruption is reported once.
const CapSwarmOffer = "swarm_offer"

// SwarmOffer is the workspace's latest swarm, reported because it was cut off
// before it ended. /swarm resume carries it on.
type SwarmOffer struct {
	ID string `json:"id"`
	// Goal is the user's own text, shortened, read back from disk: sanitise it
	// before a terminal sees it.
	Goal string `json:"goal"`
	// Interrupted: Mochiii itself stopped while the swarm ran. False means its
	// client went away.
	Interrupted bool      `json:"interrupted,omitempty"`
	Updated     time.Time `json:"updated"`
	// Done of Units are finished and kept. Units is 0 for a swarm cut off
	// before its plan was approved.
	Done  int `json:"done"`
	Units int `json:"units"`
}
