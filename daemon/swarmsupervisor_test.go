package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// THE SWARM'S SUPERVISOR (swarmsupervisor.go).

// fakeClock is a clock the tests move by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func testSupervisor(t *testing.T) (*swarmSupervisor, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	s := newSwarmSupervisor(context.Background())
	s.now = clk.now
	t.Cleanup(func() { s.shutdown(nil) })
	return s, clk
}

// eventKinds drains the events and returns "child:kind" for each.
func eventKinds(t *testing.T, s *swarmSupervisor) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	evs, _, err := s.nextEvents(ctx)
	if err != nil {
		t.Fatalf("no events: %v", err)
	}
	var out []string
	for _, e := range evs {
		out = append(out, e.Child+":"+e.Kind)
	}
	return out
}

// RECLAIM RUNS EXACTLY ONCE, newest first, however the child ends: done,
// failed, crashed or cancelled, and a resource taken after it ended is
// released at once.
//
// Neuter check: in reclaimChild, drop both c.once.Do (call the body directly)
// and the `c.reclaim = nil` that takes the list under the lock, and "a release
// ran twice" fails when the second reclaim runs. Either one alone holds.
func TestEveryChildIsReclaimedExactlyOnce(t *testing.T) {
	s, _ := testSupervisor(t)
	var mu sync.Mutex
	released := map[string]int{}
	var order []string
	rel := func(name string) func() {
		return func() { mu.Lock(); released[name]++; order = append(order, name); mu.Unlock() }
	}
	runs := map[string]func(ctx context.Context) error{
		"done":    func(context.Context) error { return nil },
		"failed":  func(context.Context) error { return errors.New("check failed") },
		"crashed": func(context.Context) error { panic("boom") },
		"stopped": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	}
	for id, run := range runs {
		if err := s.spawn(id, childWriter, run, rel(id+"/copy"), rel(id+"/port")); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.stop("stopped")
	for id := range runs {
		s.wait(id)
		s.reclaimChild(s.children[id]) // a second reclaim, as a shutdown would
	}
	// Each keeps how it ended; being reclaimed is told apart from that.
	want := map[string]swarmChildState{"done": stateDone, "failed": stateFailed, "crashed": stateFailed, "stopped": stateCancelled}
	for id, st := range want {
		got, _ := s.state(id)
		if got != st || !s.children[id].reclaimed || s.children[id].ended.IsZero() {
			t.Errorf("%s ended %s (reclaimed %v, ended %v)", id, got, s.children[id].reclaimed, s.children[id].ended)
		}
	}
	for name, n := range released {
		if n != 1 {
			t.Errorf("a release ran twice or not at all: %s ran %d times", name, n)
		}
	}
	if len(released) != 8 {
		t.Errorf("released %v", released)
	}
	// newest first: each child's port before its copy
	for i := 0; i+1 < len(order); i++ {
		if strings.HasSuffix(order[i], "/copy") && order[i+1] == strings.TrimSuffix(order[i], "/copy")+"/port" {
			t.Errorf("released %s before %s", order[i], order[i+1])
		}
	}
	late := 0
	s.onReclaim("done", func() { late++ })
	if late != 1 {
		t.Error("a resource registered after the child was reclaimed was left behind")
	}
}

// ONE CHILD'S CRASH IS ITS OWN: the others go on and finish.
func TestACrashedChildDoesNotStopTheOthers(t *testing.T) {
	s, _ := testSupervisor(t)
	release := make(chan struct{})
	_ = s.spawn("w1", childWriter, func(context.Context) error { <-release; return nil })
	_ = s.spawn("w2", childWriter, func(context.Context) error { panic(errors.New("index out of range")) })
	s.wait("w2")
	if st, err := s.state("w2"); st != stateFailed || err == nil || !strings.Contains(err.Error(), "crashed") {
		t.Errorf("w2: %s %v", st, err)
	}
	if st, _ := s.state("w1"); st != stateRunning {
		t.Errorf("w1 is %s after w2 crashed", st)
	}
	close(release)
	s.wait("w1")
	if _, err := s.state("w1"); err != nil {
		t.Errorf("w1 ended with %v", err)
	}
}

// A LEASE THAT RUNS OUT STOPS THE CHILD AS STUCK -- but not while it is
// waiting for a lane, a backoff or a question.
//
// Neuter check: drop "c.waits == 0" from checkLeases and the waiting child is
// stopped.
func TestALeaseRunsOutOnlyWithoutProgressOrAWait(t *testing.T) {
	s, clk := testSupervisor(t)
	block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	_ = s.spawn("busy", childWriter, block)
	_ = s.spawn("waiting", childWriter, block)
	_ = s.spawn("silent", childWriter, block)
	waitRunning(t, s, "busy", "waiting", "silent")
	done := s.waiting("waiting")

	for i := 0; i < 4; i++ { // 4 minutes, busy renewing every minute
		clk.add(time.Minute)
		s.renew("busy")
		if got := s.checkLeases(); i < 3 && len(got) != 0 {
			t.Fatalf("minute %d: stopped %v", i+1, got)
		} else if i == 3 && (len(got) != 1 || got[0] != "silent") {
			t.Fatalf("after 4 minutes stopped %v, want only silent", got)
		}
	}
	s.wait("silent")
	if st, err := s.state("silent"); st != stateStuck || !errors.Is(err, errSwarmStuck) {
		t.Errorf("silent: %s %v", st, err)
	}
	done()
	done() // twice is once
	clk.add(2 * time.Minute)
	if got := s.checkLeases(); len(got) != 0 {
		t.Errorf("a lease that restarted when the wait ended ran out early: %v", got)
	}
	clk.add(2 * time.Minute)
	if got := s.checkLeases(); len(got) != 2 {
		t.Errorf("after the wait, 4 minutes silent: stopped %v, want busy and waiting", got)
	}
}

func waitRunning(t *testing.T, s *swarmSupervisor, ids ...string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for _, id := range ids {
		for {
			if st, _ := s.state(id); st == stateRunning {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never ran", id)
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// Shutting the swarm down ends every child and reclaims it, and no child can
// be started after.
func TestShutdownEndsEveryChild(t *testing.T) {
	s, _ := testSupervisor(t)
	var reclaimed atomic.Int32
	for _, id := range []string{"master", "r1", "w1", "w2"} {
		_ = s.spawn(id, childWriter, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
			func() { reclaimed.Add(1) })
	}
	s.shutdown(errors.New("esc"))
	if reclaimed.Load() != 4 {
		t.Errorf("%d of 4 reclaimed", reclaimed.Load())
	}
	if err := s.spawn("w3", childWriter, func(context.Context) error { return nil }); err == nil {
		t.Error("a child started after the swarm ended")
	}
	for _, id := range []string{"master", "r1", "w1", "w2"} {
		if _, err := s.state(id); err == nil || err.Error() != "esc" {
			t.Errorf("%s ended with %v, want the swarm's cause", id, err)
		}
	}
}

// The master is told what happened, in order, bounded; when the queue is
// full the oldest progress event goes first and the drop is counted.
func TestEventsAreBoundedAndProgressIsDroppedFirst(t *testing.T) {
	s, _ := testSupervisor(t)
	_ = s.spawn("w1", childWriter, func(context.Context) error { return errors.New(strings.Repeat("x", 5000)) })
	s.wait("w1")
	kinds := eventKinds(t, s)
	if strings.Join(kinds, " ") != "w1:spawned w1:failed" {
		t.Errorf("events %v", kinds)
	}
	s.emit(swarmEvent{Kind: "done", Child: "keep"})
	for i := 0; i < swarmEventQueueMax+10; i++ {
		s.emit(swarmEvent{Kind: "finding", Child: "r1", Detail: strings.Repeat("y", 3000)})
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	evs, dropped, _ := s.nextEvents(ctx)
	if len(evs) != swarmEventQueueMax || dropped != 11 || evs[0].Child != "keep" {
		t.Errorf("%d events, %d dropped, first %+v", len(evs), dropped, evs[0].Child)
	}
	for _, e := range evs {
		if len(e.Detail) > swarmEventMaxBytes+16 {
			t.Fatalf("an event of %d bytes reached the master", len(e.Detail))
		}
	}
}

// THE MASTER'S UNITS ARE CHECKED BEFORE ANYTHING RUNS, every reason at once.
func TestTheMastersUnitsAreChecked(t *testing.T) {
	accepted := []swarmUnit{{ID: "c1", Kind: "contract", Owns: []string{"api/types.go"}, Check: "go test ./api"}}
	for _, tc := range []struct {
		name string
		add  []swarmUnit
		want string // "" = accepted
	}{
		{"fine", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"api/handlers"}, Deps: []string{"c1"}, Check: "go test ./api/handlers"}}, ""},
		{"same file", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"./api/types.go"}, Check: "x"}}, "overlaps api/types.go owned by unit c1"},
		{"folder holds it", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"api"}, Check: "x"}}, "overlaps api/types.go"},
		{"outside", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"../etc/passwd"}, Check: "x"}}, "not a path inside the project"},
		{"absolute", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"/etc/passwd"}, Check: "x"}}, "not a path inside the project"},
		{"no check", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"b.go"}}}, "has no check"},
		{"unknown dep", []swarmUnit{{ID: "w1", Kind: "edit", Owns: []string{"b.go"}, Check: "x", Deps: []string{"w9"}}}, "w9, which does not exist"},
		{"cycle", []swarmUnit{
			{ID: "a", Kind: "edit", Owns: []string{"a.go"}, Check: "x", Deps: []string{"b"}},
			{ID: "b", Kind: "edit", Owns: []string{"b.go"}, Check: "x", Deps: []string{"a"}}}, "cycle: a → b → a"},
		{"race one idea", []swarmUnit{{ID: "r", Kind: "race", Owns: []string{"r.go"}, Check: "x", Hypotheses: []string{"Cache stale", "cache  stale"}}}, "two different hypotheses"},
		{"research owns", []swarmUnit{{ID: "q", Kind: "research", Owns: []string{"q.go"}}}, "may own no files"},
		{"twice", []swarmUnit{{ID: "c1", Kind: "research"}}, "used twice"},
	} {
		err := validateUnits(accepted, tc.add)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	var many []swarmUnit
	for i := 0; i < swarmMaxUnits; i++ {
		many = append(many, swarmUnit{ID: string(rune('a' + i)), Kind: "research"})
	}
	if err := validateUnits(accepted, many); err == nil || !strings.Contains(err.Error(), "at most 12") {
		t.Errorf("13 units: %v", err)
	}
}

// The longest chain still to run is served first.
func TestTheCriticalPathIsTheLongestChain(t *testing.T) {
	units := []swarmUnit{
		{ID: "c1"}, {ID: "w1", Deps: []string{"c1"}}, {ID: "w2", Deps: []string{"w1"}}, {ID: "w3"},
	}
	got := criticalPath(units, map[string]bool{})
	if got["c1"] != 3 || got["w1"] != 2 || got["w2"] != 1 || got["w3"] != 1 {
		t.Errorf("critical path %v", got)
	}
	got = criticalPath(units, map[string]bool{"c1": true})
	if _, ok := got["c1"]; ok || got["w1"] != 2 {
		t.Errorf("with c1 done: %v", got)
	}
}
