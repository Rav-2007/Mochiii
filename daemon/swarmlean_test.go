package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A LEAN RUN (swarmlean.go): THE MASTER PLANS, THE DAEMON RUNS THE PLAN.

func leanRun(t *testing.T) (*swarmRun, *fakeHooks) {
	t.Helper()
	r, h := testRun(t)
	r.lean = true
	return r, h
}

// leanWaitFor is the master's wait, failing rather than hanging past d.
func leanWaitFor(t *testing.T, r *swarmRun, d time.Duration) string {
	t.Helper()
	type res struct {
		out string
		err error
	}
	got := make(chan res, 1)
	go func() {
		out, err := act(t, r, map[string]any{"action": "wait"})
		got <- res{out, err}
	}()
	select {
	case g := <-got:
		if g.err != nil {
			t.Fatalf("wait: %v", g.err)
		}
		return g.out
	case <-time.After(d):
		t.Fatalf("the wait did not come back in %s", d)
	}
	return ""
}

// AN ACCEPTED PLAN STARTS ITSELF, AND ONE WAIT SEES IT THROUGH. The plan
// starts c1; spawn_writer for it says it runs, and starts nothing more; one
// wait starts w-a and w-b when c1 is done, w-c when w-a is, and comes back
// when every unit is done -- one call of the master's for all of it.
//
// Neuter checks: drop the r.startReady() call in plan's lean message, and c1
// does not run; drop startReady from leanWait's loop, and nothing after c1
// starts; make needsMaster true for "done", and the wait comes back after c1.
func TestALeanPlanRunsItself(t *testing.T) {
	r, h := leanRun(t)
	if out := leanWaitFor(t, r, 5*time.Second); !strings.Contains(out, "Nothing is planned") {
		t.Errorf("a wait before any plan: %q", out)
	}
	h.hold["c1"] = make(chan struct{})
	out, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits})
	if err != nil || !strings.Contains(out, "Started: w1 started on unit c1") || r.statusOf("c1") != unitRunning {
		t.Fatalf("plan: %q %v (c1 %s)", out, err, r.statusOf("c1"))
	}
	if out, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err != nil ||
		!strings.Contains(out, "already running as w1") {
		t.Errorf("spawn_writer on a running unit: %q %v", out, err)
	}
	r.mu.Lock()
	n := r.nWriters
	r.mu.Unlock()
	if n != 1 {
		t.Errorf("%d writers after a spawn_writer of a running unit; want 1", n)
	}
	close(h.hold["c1"])
	out = leanWaitFor(t, r, 20*time.Second)
	// The board, not the events: the last unit's "done" may be queued just
	// after the board settled, and is then told by the next wait.
	for _, want := range []string{"started: w2 started on unit w-", "started: w4 started on unit w-c", "unit w-c: done",
		"Every unit is done: call finish"} {
		if !strings.Contains(out, want) {
			t.Errorf("the wait did not say %q:\n%s", want, out)
		}
	}
	// The order the daemon started them in is the writers' names (w4 is w-c's,
	// above); the fake's own record is when each goroutine began.
	got := h.startedUnits()
	if len(got) != 4 || got[0] != "c1" {
		t.Errorf("started %v; want all four, c1 first", got)
	}
	for _, u := range fourUnits {
		if st := r.statusOf(u.ID); st != unitDone {
			t.Errorf("%s is %s", u.ID, st)
		}
	}
}

// A LEAN WAIT COMES BACK WHEN A UNIT FAILS, not when one is done, and does
// not wait for the rest; when nothing runs, it says what the master can do --
// once: a wait after that holds for what comes next (the person stepping in),
// rather than answer the same board at once.
//
// Neuter checks: drop stateFailed from needsMaster, and the first wait holds
// until w-b ends; make the settled test in leanWait `if r.settled() {`, and
// the third wait comes back at once.
func TestALeanWaitComesBackForAFailedUnit(t *testing.T) {
	r, h := leanRun(t)
	h.fail["w-a"] = true
	h.hold["w-b"] = make(chan struct{})
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	out := leanWaitFor(t, r, 20*time.Second)
	if !strings.Contains(out, "failed") || r.statusOf("w-a") != unitFailed {
		t.Fatalf("the wait did not come back for w-a's failure:\n%s", out)
	}
	if r.statusOf("w-b") != unitRunning {
		t.Errorf("the wait came back after w-b ended (w-b %s)", r.statusOf("w-b"))
	}
	close(h.hold["w-b"])
	out = leanWaitFor(t, r, 20*time.Second)
	if !strings.Contains(out, "Nothing runs now. Retry a failed unit with a hint") || r.statusOf("w-c") != unitPlanned {
		t.Errorf("w-c waits on a failed unit; the wait: %s (w-c %s)", out, r.statusOf("w-c"))
	}
	got := make(chan string, 1)
	go func() {
		out, err := act(t, r, map[string]any{"action": "wait"})
		if err != nil {
			out = "error: " + err.Error()
		}
		got <- out
	}()
	select {
	case out := <-got:
		t.Fatalf("a wait with nothing new came back at once:\n%s", out)
	case <-time.After(300 * time.Millisecond):
	}
	r.sup.emit(swarmEvent{Kind: "steer", Child: "w2", Detail: "STEER-NEWS: the person restarted unit w-a"})
	select {
	case out := <-got:
		if !strings.Contains(out, "STEER-NEWS") {
			t.Errorf("the held wait: %s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held wait did not come back for the person's step")
	}
}

// A LEAN WAIT HOLDS THROUGH NEWS AND COMES BACK FOR A DRIFT WARNING, with the
// news it held.
//
// Neuter check: drop "drift" from needsMaster, and the wait holds after the
// warning.
func TestALeanWaitComesBackForADriftWarning(t *testing.T) {
	r, h := leanRun(t)
	h.hold["c1"] = make(chan struct{})
	defer close(h.hold["c1"])
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	_, _, _ = r.sup.nextEvents(context.Background()) // c1's start
	got := make(chan string, 1)
	go func() {
		out, _ := act(t, r, map[string]any{"action": "wait"})
		got <- out
	}()
	r.sup.emit(swarmEvent{Kind: "report", Child: "w1", Detail: "REPORT-NEWS: the types compile"})
	select {
	case out := <-got:
		t.Fatalf("the wait came back for a report:\n%s", out)
	case <-time.After(300 * time.Millisecond):
	}
	r.sup.emit(swarmEvent{Kind: "drift", Child: "w1", Detail: "DRIFT-WARNING: w1 edits api/b"})
	select {
	case out := <-got:
		if !strings.Contains(out, "REPORT-NEWS") || !strings.Contains(out, "DRIFT-WARNING") {
			t.Errorf("the wait lost what it held:\n%s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not come back for the drift warning")
	}
}

// A LEAN RUN KEEPS TO THE WRITER LIMIT, and starts the next unit as one ends.
//
// Neuter check: drop the live-writer limit in both places it is kept --
// startUnits' stop and spawnWriterLocked's refusal -- and the plan starts all
// five (either one alone still holds it).
func TestALeanRunKeepsToTheWriterLimit(t *testing.T) {
	r, h := leanRun(t)
	r.maxWriters = 2
	var units []swarmUnit
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("u%d", i)
		units = append(units, swarmUnit{ID: id, Title: id, Kind: "edit", Owns: []string{id + ".go"}, Check: "go vet ./" + id})
		h.hold[id] = make(chan struct{})
	}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	running := func() (n int) {
		for _, u := range units {
			if r.statusOf(u.ID) == unitRunning {
				n++
			}
		}
		return n
	}
	if n := running(); n != 2 {
		t.Fatalf("%d units run after the plan; the limit is 2", n)
	}
	for _, u := range units {
		close(h.hold[u.ID])
	}
	out := leanWaitFor(t, r, 20*time.Second)
	if !strings.Contains(out, "Every unit is done") {
		t.Errorf("the wait: %s", out)
	}
	if got := h.startedUnits(); len(got) != 5 || h.maxAtNow.Load() > 2 {
		t.Errorf("started %v, at most %d at once; want all 5, at most 2", got, h.maxAtNow.Load())
	}
	if slices.ContainsFunc(units, func(u swarmUnit) bool { return r.statusOf(u.ID) != unitDone }) {
		t.Error("a unit is not done")
	}
}

// A LEAN WAIT COMES BACK FOR A READER'S MAP: a master that starts a reader
// before it plans waits on what the reader found, not on the wait's limit.
//
// Neuter check: drop "finding" from needsMaster, and the second wait holds.
func TestALeanWaitComesBackForAReadersMap(t *testing.T) {
	r, _ := leanRun(t)
	if out := leanWaitFor(t, r, 5*time.Second); !strings.Contains(out, "Nothing is planned") {
		t.Fatalf("the first wait: %s", out)
	}
	got := make(chan string, 1)
	go func() {
		out, _ := act(t, r, map[string]any{"action": "wait"})
		got <- out
	}()
	select {
	case out := <-got:
		t.Fatalf("a wait with nothing new came back at once:\n%s", out)
	case <-time.After(300 * time.Millisecond):
	}
	r.sup.emit(swarmEvent{Kind: "finding", Child: "r1", Detail: "MAP-NEWS: mapped api; ask it about that area"})
	select {
	case out := <-got:
		if !strings.Contains(out, "MAP-NEWS") {
			t.Errorf("the wait: %s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not come back for the reader's map")
	}
}

// A MASTER THAT FINISHED RUNS NO MORE TOOLS. The join starts when the master's
// turn ends. In Round 18 (2026-12-31) a master called wait after finish, and
// the wait held its full swarmWaitLongest with nothing left to happen: four
// of that trial's fourteen minutes. Now the call is not run, the master ends,
// and the join follows at once. Without the fix this test runs into the
// client's 60-second deadline.
func TestAMasterThatFinishedRunsNoMoreTools(t *testing.T) {
	units := []swarmUnit{{ID: "a", Title: "the a file", Kind: "edit", Owns: []string{"a.txt"}, Check: "grep -q a a.txt"}}
	m := newSwarmModel(t, units)
	m.script["a"] = editCheckFinish("a.txt", "a\n", "grep -q a a.txt")
	m.master = func(n int, last string) []string {
		switch {
		case strings.Contains(last, "Not run: the task is finished"):
			return textSSE("Done.")
		case strings.Contains(last, "finishing: running writers end"):
			return swarmCall(t, fmt.Sprintf("m%d", n), map[string]any{"action": "wait"}) // as the model did
		}
		return nil
	}
	addr, _, _ := swarmWriterServer(t, m.serve(t))
	start := time.Now()
	res := runSwarmClient(t, addr, swarmGoal("write a"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s (text %q)", res.done.Error, res.text)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("the swarm took %s after its master finished early", took.Round(time.Second))
	}
	if text := m.masterText(); !strings.Contains(text, "Not run: the task is finished") {
		t.Errorf("the wait after finish ran:\n%s", text[max(0, len(text)-1500):])
	}
	if a := proposedPaths(res.done)["a.txt"]; a != "a\n" {
		t.Errorf("a.txt is %q; want the unit's change, joined", a)
	}
}
