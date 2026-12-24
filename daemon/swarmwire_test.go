package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// WHERE THE SUPERVISOR MEETS THE LANES AND THE QUESTIONS (swarmwire.go).

// A CHILD WAITING FOR A LANE IS NOT STUCK: the lanes report the wait through
// the context the supervisor gave it.
//
// Neuter check: drop withSwarmWaits from spawnAt and the waiting child is
// stopped as stuck.
func TestALaneWaitFreezesTheChildsLease(t *testing.T) {
	s, clk := testSupervisor(t)
	inWait, release := make(chan struct{}), make(chan struct{})
	_ = s.spawn("w1", childWriter, func(ctx context.Context) error {
		done := waitingFor(ctx, waitLaneProvider) // what swarmlanes.go does around a lane wait
		close(inWait)
		select { // a child stopped as stuck must still end, or the test would hang instead of failing
		case <-release:
		case <-ctx.Done():
		}
		done()
		<-ctx.Done()
		return ctx.Err()
	})
	<-inWait
	clk.add(10 * time.Minute)
	if got := s.checkLeases(); len(got) != 0 {
		t.Fatalf("a child waiting for a lane was stopped: %v", got)
	}
	close(release)
}

// Each kind waits at its own priority; a writer on the longest chain goes
// before the others.
//
// Neuter check: drop withLanePriority from spawnAt and every child reads
// laneOtherWriters.
func TestChildrenWaitAtTheirPriority(t *testing.T) {
	r, h := testRun(t)
	got := make(chan lanePriority, 8)
	r.hooks = prioHooks{fakeHooks: h, got: got}
	_ = r.sup.spawn("i1", childIntegrator, func(ctx context.Context) error { got <- lanePriorityFrom(ctx); return nil })
	if p := <-got; p != laneJoin {
		t.Errorf("the integrator waits at %d", p)
	}
	units := []swarmUnit{
		{ID: "a", Kind: "edit", Owns: []string{"a.go"}, Check: "t"},
		{ID: "a2", Kind: "edit", Owns: []string{"a2.go"}, Check: "t", Deps: []string{"a"}},
		{ID: "b", Kind: "edit", Owns: []string{"b.go"}, Check: "t"},
	}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	_, _ = act(t, r, map[string]any{"action": "spawn_writer", "unit": "a"})
	if p := <-got; p != laneCriticalPath {
		t.Errorf("unit a, on the longest chain, waits at %d", p)
	}
	_, _ = act(t, r, map[string]any{"action": "spawn_writer", "unit": "b"})
	if p := <-got; p != laneOtherWriters {
		t.Errorf("unit b waits at %d", p)
	}
	_, _ = act(t, r, map[string]any{"action": "spawn_reader", "area": "api"})
	if p := <-got; p != laneReaderReview {
		t.Errorf("a reader waits at %d", p)
	}
}

type prioHooks struct {
	*fakeHooks
	got chan lanePriority
}

func (p prioHooks) runWriter(ctx context.Context, child string, u swarmUnit, g *swarmShare, hint string) error {
	p.got <- lanePriorityFrom(ctx)
	if u.ID == "a" { // a stays running, so the chain a → a2 is still the longest when b starts
		<-ctx.Done()
	}
	return nil
}

func (p prioHooks) runReader(ctx context.Context, id, area, focus string) error {
	p.got <- lanePriorityFrom(ctx)
	<-ctx.Done()
	return nil
}

// A STREAMING CALL RENEWS THE LEASE as it streams, and a question freezes it.
//
// Neuter check: make renewing return cb unchanged and the long think is
// stopped as stuck.
func TestALongThinkAndAQuestionAreNotStuck(t *testing.T) {
	s, clk := testSupervisor(t)
	block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	_ = s.spawn("thinker", childWriter, block)
	_ = s.spawn("asker", childWriter, block)
	stream := s.renewing("thinker", renewingStream{})
	for i := 0; i < 5; i++ { // a five-minute call, streaming reasoning
		clk.add(time.Minute)
		stream.onReasoning("…")
	}
	_ = stream.onToken("done")
	stream.onActivity(protocol.ToolActivity{})

	asked, answer := make(chan struct{}), make(chan struct{})
	appr := leaseApprover{inner: approverFunc(func(context.Context, protocol.ToolApprovalRequest) approvalDecision {
		close(asked)
		<-answer
		return approvalDecision{}
	}), sup: s, id: "asker"}
	go appr.Ask(context.Background(), protocol.ToolApprovalRequest{})
	<-asked
	clk.add(time.Minute)
	if got := s.checkLeases(); len(got) != 0 {
		t.Fatalf("stopped %v: a streaming call and an open question are progress and a wait", got)
	}
	close(answer)
}

type approverFunc func(context.Context, protocol.ToolApprovalRequest) approvalDecision

func (f approverFunc) Ask(ctx context.Context, req protocol.ToolApprovalRequest) approvalDecision {
	return f(ctx, req)
}

// THE MASTER HEARS THE BREAKER: three provider give-ups trip the real lane,
// and the trip arrives as an event that is never dropped as progress.
func TestTheMasterHearsTheBreaker(t *testing.T) {
	r, _ := testRun(t)
	lanes := newSwarmLanes(4, quietLogger(), r.laneHeard)
	api := "https://provider.example/v1"
	release, err := lanes.providerCall(context.Background(), api)
	if err != nil {
		t.Fatal(err)
	}
	release()
	for i := 0; i < 3; i++ {
		lanes.providerFailed(api)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	evs, _, err := r.sup.nextEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var trip *swarmEvent
	for i := range evs {
		if evs[i].Kind == "breaker" {
			trip = &evs[i]
		}
	}
	if trip == nil || !strings.Contains(trip.Detail, "→1") || trip.progress() || strings.Contains(trip.Detail, "provider.example") {
		t.Errorf("events %+v", evs)
	}
}
