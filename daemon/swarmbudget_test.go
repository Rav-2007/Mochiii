package main

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

// THE SWARM'S BUDGET (swarmbudget.go).

func budgetSum(t *testing.T, b *swarmBudget) {
	t.Helper()
	spent, unspent := b.totals()
	all := spent.add(unspent)
	if all.Calls != b.total.Calls || math.Abs(all.USD-b.total.USD) > 1e-6 || all.Tokens != b.total.Tokens {
		t.Errorf("spent %+v + unspent %+v = %+v, not the total %+v: budget leaked or was made", spent, unspent, all, b.total)
	}
}

// The four pools are 20/10/50/20 and add up to the whole.
func TestTheSwarmBudgetIsCutIntoFourPools(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 601, USD: 2, Tokens: 1_000_003})
	if b.left[poolMaster].Calls != 120 || b.left[poolReaders].Calls != 60 || b.left[poolWriters].Calls != 300 {
		t.Errorf("pools: %+v", b.left)
	}
	if b.left[poolReserve].Calls != 121 { // 120 + the call rounding left
		t.Errorf("the reserve has %d calls, want 121", b.left[poolReserve].Calls)
	}
	budgetSum(t, b)
}

// THE RESERVE IS NOT REACHABLE BY A WRITER: the writers' pool runs out and
// admission is refused while the reserve is still whole.
//
// Neuter check: let admitWriter take from left[poolReserve] when the writers'
// pool is short, and this fails.
func TestWritersCannotReachTheReserve(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 100, USD: 1})
	b.setPending(4) // 50 calls between 4 units: 12 each, the floor
	var grants []*swarmShare
	for i := 0; i < 4; i++ {
		g, err := b.admitWriter("w")
		if err != nil {
			t.Fatalf("unit %d refused: %v", i, err)
		}
		grants = append(grants, g)
	}
	if _, err := b.admitWriter("w5"); !errors.Is(err, errSwarmBudgetShort) {
		t.Errorf("a fifth unit was admitted from what is left: %v", err)
	}
	if b.left[poolReserve].Calls != 20 {
		t.Errorf("the reserve moved: %+v", b.left[poolReserve])
	}
	if b.spendPool(poolWriters, swarmAmount{Calls: 1}) != true {
		t.Error("the writers' pool was spent outside a grant")
	}
	for _, g := range grants {
		g.release(false)
	}
	budgetSum(t, b)
}

// What a writer does not spend comes back, and what finished writers spent is
// the measure the next ones are admitted against.
func TestAWritersUnspentShareComesBack(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 200, USD: 2})
	b.setPending(2)
	g, err := b.admitWriter("w1")
	if err != nil {
		t.Fatal(err)
	}
	if g.limit.Calls != 50 { // 100 / 2
		t.Fatalf("share %+v", g.limit)
	}
	g.spend(swarmAmount{Calls: 30, USD: 0.3})
	g.release(true)
	g.release(true) // twice is once
	if got := b.left[poolWriters].Calls; got != 70 {
		t.Errorf("the writers' pool has %d calls after the unspent 20 came back, want 70", got)
	}
	if need := b.writerNeed(); need.Calls != 30 {
		t.Errorf("the measured need is %+v, want 30 calls (the finished unit's)", need)
	}
	budgetSum(t, b)
}

// A share below what a unit has been measured to need is refused, with both
// numbers in the reason.
func TestAUnitIsNotStartedShort(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 100, USD: 5})
	b.setPending(1)
	g, _ := b.admitWriter("w1")
	g.spend(swarmAmount{Calls: 50, USD: 0.1})
	g.release(true)
	b.setPending(1)
	_, err := b.admitWriter("w2")
	if !errors.Is(err, errSwarmBudgetShort) || !strings.Contains(err.Error(), "50 calls") {
		t.Errorf("w2 with 5 calls left after a unit needed 50: %v", err)
	}
}

// A grant's share running out is reported once nothing is left to lend it,
// and the budget is held to its total while many writers spend and borrow at
// once: the master's pool is never lent, nor the reserve's keep, nor a third
// of the readers'.
func TestWritersSpendAtOnce(t *testing.T) {
	b := newSwarmBudget(swarmAmount{Calls: 1000, USD: 10})
	b.setPending(4)
	// All four are admitted before any spends. A writer that spent its 200 calls
	// and ended before the next was admitted would teach the budget that a unit
	// needs 200, and the next unit's share of 100 would rightly be refused
	// (17 in 12,000 runs; Windows CI on PR #274).
	grants := make([]*swarmShare, 4)
	for i := range grants {
		g, err := b.admitWriter("w")
		if err != nil {
			t.Fatal(err)
		}
		grants[i] = g
	}
	var wg sync.WaitGroup
	for _, g := range grants {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if g.spend(swarmAmount{Calls: 1, USD: 0.001}) {
					break
				}
			}
			g.release(true)
		}()
	}
	wg.Wait()
	budgetSum(t, b)
	// 50% the writers', then what the reserve holds above its keep (24 of 200
	// calls kept) and the readers above their third (33 of 100 kept).
	if f := b.spentFraction(); f <= 0.5 || f > 0.75 {
		t.Errorf("spent fraction %.2f", f)
	}
	if b.left[poolMaster].Calls != 200 {
		t.Errorf("the master's pool has %d calls; it lends to nobody", b.left[poolMaster].Calls)
	}
	if keep := swarmWriterFloor.add(swarmWriterFloor); b.left[poolReserve].Calls < keep.Calls {
		t.Errorf("the reserve has %d calls; its keep is %d", b.left[poolReserve].Calls, keep.Calls)
	}
	if !strings.Contains(b.dashboard(), "reserve") {
		t.Errorf("dashboard: %s", b.dashboard())
	}
}
