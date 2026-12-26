package main

// THE EXTRAS' SETTINGS (S7; docs/SWARM_DESIGN.md, "Settings"). Each extra is
// on inside /swarm and has its own setting to turn it off, in models.json:
//
//	{ "mcp": { "swarm": { "race": false, "notes": false, "replan": false, "steering": false } } }
//
// Off, an extra is refused with the reason, where it would be used: a plan
// with a race unit, post_note and read_notes, propose_unit, and /swarm tell,
// stop and restart. None of them changes anything outside /swarm.

// MCPSwarmConfig is mcp.swarm. A switch left out is on.
type MCPSwarmConfig struct {
	Race     *bool `json:"race,omitempty"`     // the hypothesis race (swarmrace.go)
	Notes    *bool `json:"notes,omitempty"`    // the workers' shared notes (swarmnotes.go)
	Replan   *bool `json:"replan,omitempty"`   // units proposed during the run (swarmpropose.go)
	Steering *bool `json:"steering,omitempty"` // /swarm tell, stop and restart (swarmsteer.go)
}

// swarmExtrasOff is which extras a swarm runs without. The zero value has all
// of them on.
type swarmExtrasOff struct {
	race, notes, replan, steering bool
}

// swarmExtrasOff reads the settings.
func (s *Server) swarmExtrasOff() swarmExtrasOff {
	if s == nil || s.cfg == nil {
		return swarmExtrasOff{}
	}
	c := s.cfg.MCP.Swarm
	off := func(b *bool) bool { return b != nil && !*b }
	return swarmExtrasOff{race: off(c.Race), notes: off(c.Notes), replan: off(c.Replan), steering: off(c.Steering)}
}

// extraOff is the refusal for an extra turned off in the settings.
func extraOff(what, key string) string {
	return what + " is turned off in the settings (mcp.swarm." + key + " in models.json)"
}
