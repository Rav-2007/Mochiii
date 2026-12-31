package main

import (
	"sync"
	"testing"
)

// A worker is on the board as soon as it has started, and shown ended as soon as it
// has: the last status after each says so, without waiting for the tick.
//
// Neuter check: set sup.onEvent to r.observe in newSwarmRun.
func TestAStatusFollowsAWorkersStartAndEnd(t *testing.T) {
	r, h := testRun(t)
	hold := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(let)
	h.hold["c1"], h.hold["join"] = hold, hold
	var mu sync.Mutex
	last := map[string]string{} // child → state, as the latest status has it
	r.onChange = func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range r.snapshot().Children {
			last[c.ID] = c.State
		}
	}
	shown := func(child string) string {
		mu.Lock()
		defer mu.Unlock()
		return last[child]
	}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits[:1]}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err != nil {
		t.Fatal(err)
	}
	if got := shown("w1"); got != string(stateRunning) {
		t.Errorf("w1 has started and the last status has it %q", got)
	}
	// An integrator of the join is no unit's child.
	id, err := r.spawnIntegrator("", "the units", swarmUnit{ID: "join", Title: "the join"})
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(id); got != string(stateRunning) {
		t.Errorf("%s has started and the last status has it %q", id, got)
	}
	let()
	r.sup.wait(id)
	if got := shown(id); got != string(stateDone) {
		t.Errorf("%s has ended and the last status has it %q", id, got)
	}
}
