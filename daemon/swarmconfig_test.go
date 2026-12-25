package main

import (
	"strings"
	"sync"
	"testing"

	"mochiii/protocol"
)

// EACH EXTRA HAS ITS OWN SETTING TO TURN IT OFF, and off it is refused with
// the setting's name where it would be used; left out, each is on.
func TestEachExtraCanBeTurnedOff(t *testing.T) {
	no := false
	if off := (&Server{cfg: &Config{}}).swarmExtrasOff(); off != (swarmExtrasOff{}) {
		t.Errorf("with no settings some extra is off: %+v", off)
	}
	m := newSwarmModel(t, nil)
	addr, srv := steerServerWith(t, m, func(c *MCPConfig) {
		c.Swarm = MCPSwarmConfig{Race: &no, Notes: &no, Replan: &no, Steering: &no}
	})
	off := srv.swarmExtrasOff()
	if off != (swarmExtrasOff{race: true, notes: true, replan: true, steering: true}) {
		t.Fatalf("the settings were read as %+v", off)
	}
	r, _ := testRun(t)
	r.off = off
	race := raceUnit()
	if _, err := act(t, r, map[string]any{"action": "plan", "units": []swarmUnit{race}}); err == nil ||
		!strings.Contains(err.Error(), "mcp.swarm.race") {
		t.Errorf("a race planned with races off: %v", err)
	}
	units := []swarmUnit{{ID: "e1", Title: "a", Kind: "edit", Owns: []string{"a.go"}, Check: "true"}}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.childUnit["w1"] = "e1"
	r.mu.Unlock()
	if err := r.postNote("w1", noteFinding, nil, "x"); err == nil || !strings.Contains(err.Error(), "mcp.swarm.notes") {
		t.Errorf("a note posted with notes off: %v", err)
	}
	if res := readNotesResult(r, "w1", nil); !res.IsError || !strings.Contains(res.Content, "mcp.swarm.notes") {
		t.Errorf("notes read with notes off: %+v", res)
	}
	u := swarmUnit{Title: "b", Goal: "b", Owns: []string{"b.go"}, Check: "true"}
	if _, err := r.proposeUnit("w1", u, "needed", func(string) (bool, error) { return true, nil }); err == nil ||
		!strings.Contains(err.Error(), "mcp.swarm.replan") {
		t.Errorf("a unit proposed with replanning off: %v", err)
	}
	root, err := srv.realWorkspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	unregister := registerRunningSwarm(root, r, nil)
	defer unregister()
	if said, why := steer(t, addr, protocol.SwarmActionStop, "w1", ""); !strings.Contains(why, "mcp.swarm.steering") {
		t.Errorf("steered with steering off: said %q, refused %q", said, why)
	}
}

// The settings reach a running swarm: with notes off, a writer's post_note
// comes back refused, naming the setting.
func TestTheSettingsReachARunningSwarm(t *testing.T) {
	no := false
	units := []swarmUnit{{ID: "a1", Title: "one", Kind: "edit", Owns: []string{"one.txt"}, Check: "grep -q one one.txt"}}
	m := newSwarmModel(t, units)
	var mu sync.Mutex
	var said string
	m.script["a1"] = func(n int, body []byte) []string {
		if n == 0 {
			return toolCallSSE("n", "builtin__swarm", `{"action":"post_note","kind":"finding","text":"hello"}`)
		}
		if n == 1 {
			msgs := sentMessages(t, body)
			mu.Lock()
			said = msgs[len(msgs)-1].Content
			mu.Unlock()
		}
		return workSteps("one.txt", `one\n`, "grep -q one one.txt")(n - 1)
	}
	addr, _ := steerServerWith(t, m, func(c *MCPConfig) { c.Swarm.Notes = &no })
	res := runSwarmClient(t, addr, swarmGoal("write one"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(said, "mcp.swarm.notes") {
		t.Errorf("post_note with notes off came back as %q", said)
	}
}
