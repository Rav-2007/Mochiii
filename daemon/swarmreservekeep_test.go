package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// THE RESERVE KEEPS WHAT THE JOIN NEEDS (swarmelastic.go reserveKeep,
// swarmbudget.go admitIntegrator). round18-reach Run 1, four_endpoints: the
// writers borrowed the reserve down to its keep of two writers' floors, the
// goal check spent one call of it and named the gap the hidden test then
// failed on, and the goal review was refused, one call short.

// drainToKeep lends all the reserve will lend, as borrowing writers do.
func drainToKeep(b *swarmBudget) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		if got := b.lendLocked(poolReserve); got.Calls <= 0 && got.USD <= 1e-9 && got.Tokens <= 0 {
			return
		}
	}
}

// A 150-call trial's reserve, lent down to its keep, still pays the goal
// check twice, the goal review and one repair.
//
// Neuter checks: drop swarmGoalCheckKeep from reserveKeep (the reserve is
// lent down to 24 calls); drop .most(swarmWriterFloor) in admitIntegrator
// (the repair gets half of 12 and is refused).
func TestTheReserveKeepsTheGoalCheckAndTwoIntegrators(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 150, USD: 5})
	if keep := b.reserveKeep(); keep.Calls != 26 || keep.USD < 0.2-1e-9 || keep.USD > 0.2+1e-9 {
		t.Fatalf("the reserve keeps %+v; want two floors and the goal check twice: 26 calls, $0.20", keep)
	}
	drainToKeep(b)
	if left := b.leftIn(poolReserve); left.Calls != 26 {
		t.Fatalf("the reserve was lent down to %d calls; its keep is 26", left.Calls)
	}
	for range 2 { // the early check, and once more after a merge made it stale
		b.spendPool(poolReserve, swarmAmount{Calls: 1, USD: 0.001, Tokens: 9481})
	}
	review, err := b.admitIntegrator(swarmReviewID)
	if err != nil {
		t.Fatalf("the goal review was refused: %v", err)
	}
	repair, err := b.admitIntegrator("i2")
	if err != nil {
		t.Fatalf("the repair after the review was refused: %v", err)
	}
	if review.limit.Calls != 12 || repair.limit.Calls != 12 {
		t.Errorf("the review got %d calls and the repair %d; want a writer's floor, 12, each",
			review.limit.Calls, repair.limit.Calls)
	}
	review.release(true)
	repair.release(true)
	if left := b.leftIn(poolReserve); left.Calls != 24 {
		t.Errorf("the reserve has %d calls after two unspent grants; want 24 back", left.Calls)
	}

	// Never more than the reserve was cut with: a 100-call swarm's is 20.
	if small := newSwarmBudget(swarmAmount{Calls: 100, USD: 5}); small.reserveKeep().Calls != 20 {
		t.Errorf("a 20-call reserve keeps %d calls", small.reserveKeep().Calls)
	}
}

// An integrator gets half of the reserve, or a writer's floor when half is
// less and the reserve holds a floor; a reserve below the floor admits none.
//
// Neuter checks: drop .most(swarmWriterFloor) (23 calls refuse); drop
// .least(left) (11 calls admit a 12-call integrator, and an unbounded
// reserve grants tokens it never had).
func TestAnIntegratorGetsAWritersFloorWhenHalfIsShort(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 200, USD: 10})
	b.left[poolReserve] = swarmAmount{Calls: 40, USD: 2}
	g, err := b.admitIntegrator("half")
	if err != nil || g.limit.Calls != 20 || g.limit.Tokens != 0 {
		t.Fatalf("a reserve of 40 calls: %+v, %v; want half, 20", g, err)
	}
	g.release(true)

	b.left[poolReserve] = swarmAmount{Calls: 23, USD: 2}
	g, err = b.admitIntegrator("floor")
	if err != nil || g.limit.Calls != 12 {
		t.Fatalf("a reserve of 23 calls: %+v, %v; want a writer's floor, 12", g, err)
	}
	if left := b.leftIn(poolReserve); left.Calls != 11 {
		t.Errorf("the reserve kept %d calls; want 11", left.Calls)
	}
	if _, err := b.admitIntegrator("short"); !errors.Is(err, errSwarmReserveShort) {
		t.Errorf("a reserve of 11 calls admitted an integrator: %v", err)
	}
	if left := b.leftIn(poolReserve); left.Calls != 11 {
		t.Errorf("a refusal took from the reserve: %d calls left", left.Calls)
	}
	g.release(true)

	b.left[poolReserve] = swarmAmount{Calls: 30, USD: 0.04}
	if _, err := b.admitIntegrator("cheap"); !errors.Is(err, errSwarmReserveShort) {
		t.Errorf("a reserve of $0.04 admitted an integrator: %v", err)
	}

	tb := newSwarmBudget(swarmAmount{Calls: 200, USD: 10, Tokens: 1_000_000})
	tb.left[poolReserve] = swarmAmount{Calls: 40, USD: 2, Tokens: 100_000}
	g, err = tb.admitIntegrator("tokens")
	if err != nil || g.limit.Calls != 20 || g.limit.Tokens != 60_000 {
		t.Fatalf("a reserve of 100,000 tokens: %+v, %v; want 20 calls and a floor's 60,000 tokens", g, err)
	}
	if left := tb.leftIn(poolReserve); left.Tokens != 40_000 {
		t.Errorf("the reserve kept %d tokens; want 40,000", left.Tokens)
	}
	g.release(true)
}

// THROUGH THE JOIN'S GOAL REVIEW: the writers borrowed the reserve down to its
// keep and left their own pool empty, the check spent its call, and the
// review still starts, paid from the reserve.
//
// Neuter check: undo both changes (the keep without the goal check, and no
// floor in admitIntegrator) and the review is refused, as it was in
// four_endpoints.
func TestTheGoalReviewStartsWhenWritersBorrowedTheReserve(t *testing.T) {
	r, h := testRun(t)
	r.rec = newSwarmRecorder(t.TempDir(), "make one errcode package and use it in all three places",
		swarmAmount{Calls: 600, USD: 2}, time.Now())
	r.mu.Lock()
	r.units = slices.Clone(fourUnits)
	for _, u := range fourUnits {
		r.status[u.ID] = unitDone
	}
	r.mu.Unlock()

	r.budget.setPending(1)
	w, err := r.budget.admitWriter("w-a")
	if err != nil {
		t.Fatal(err)
	}
	for spent := false; !spent; {
		spent = w.spend(swarmAmount{Calls: 1, USD: 0.0001}) // past its share, on loans, till none is left
	}
	w.release(true)
	r.budget.setPending(0)
	if left := r.budget.leftIn(poolReserve); left.Calls != r.budget.reserveKeep().Calls {
		t.Fatalf("the writer left the reserve %d calls; its keep is %d", left.Calls, r.budget.reserveKeep().Calls)
	}
	if left := r.budget.leftIn(poolWriters); left.Calls >= swarmWriterFloor.Calls {
		t.Fatalf("the writers' pool has %d calls: the review would not need the reserve", left.Calls)
	}
	r.budget.spendPool(poolReserve, swarmAmount{Calls: 1, USD: 0.001}) // the goal check

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !r.runGoalReview(ctx, gapsCheck("api/b: an order with none answers [], never null")) {
		t.Fatalf("the goal review did not run: %s", decisionsOf(r))
	}
	if got := h.startedUnits(); len(got) != 1 || got[0] != swarmReviewID {
		t.Errorf("started %v", got)
	}
	if spent := poolSpent(r, poolReserve); spent.Calls != 1+3 {
		t.Errorf("the reserve paid %d calls; want the check's 1 and the review's 3", spent.Calls)
	}
}
