package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// THE SWARM'S BUDGET FROM REAL BILLS (swarmmaster.go billed, usage.go
// withChildTally): every model call a child makes is charged, from the
// provider's own usage chunk, to that child's part -- and still reaches the
// turn's tally exactly once.

// billedSSE is a scripted reply that ends with the provider's bill.
func billedSSE(reply []string, usd float64) []string {
	bill := fmt.Sprintf(`data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":100,"cost":%g}}`, usd)
	out := append([]string{}, reply[:len(reply)-1]...)
	return append(out, bill, reply[len(reply)-1])
}

// billedRun is a run inside a turn that keeps a usage tally, as a real
// swarm's supervisor is started from the turn's context.
func billedRun(t *testing.T, total swarmAmount, hooks swarmHooks) (*swarmRun, context.Context, *usageTally) {
	t.Helper()
	turn, tally := withUsageTally(context.Background())
	sup := newSwarmSupervisor(turn)
	r := newSwarmRun(sup, newSwarmBudget(total), hooks)
	t.Cleanup(func() {
		sup.shutdown(nil)
		checkBudget(t, r, total)
	})
	return r, turn, tally
}

func poolSpent(r *swarmRun, p swarmPool) swarmAmount {
	r.budget.mu.Lock()
	defer r.budget.mu.Unlock()
	return r.budget.spent[p]
}

// waitChild waits for child id to end, failing rather than hanging when it does not.
func waitChild(t *testing.T, sup *swarmSupervisor, id string) {
	t.Helper()
	ended := make(chan struct{})
	go func() { sup.wait(id); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never ended", id)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// THE MASTER'S CALLS ARE CHARGED TO ITS PART, from the bills the provider
// sent, and the turn's tally counts each of them once.
//
// Neuter check: drop the r.billed wrapping of mctx in runSwarmMaster and the
// master's part spends nothing.
func TestTheMastersCallsAreChargedToItsPart(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 2}
	r, turn, tally := billedRun(t, total, newFakeHooks())
	ctx, cancel := context.WithTimeout(turn, 30*time.Second)
	defer cancel()
	_, auto, _, _, err := runMasterOn(t, ctx, r, "",
		billedSSE(swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}), 0.01),
		billedSSE(swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}), 0.01),
		billedSSE(swarmCall(t, "3", map[string]any{"action": "wait"}), 0.01),
		billedSSE(swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}), 0.01),
		billedSSE(swarmCall(t, "5", map[string]any{"action": "finish"}), 0.01),
		billedSSE(textSSE("done"), 0.01),
	)
	if err != nil || auto != "" {
		t.Fatalf("err %v, autopilot %q", err, auto)
	}
	m := poolSpent(r, poolMaster)
	if m.Calls != 6 || !near(m.USD, 0.06) || m.Tokens != 6600 {
		t.Errorf("the master's part spent %+v; want 6 calls, $0.06, 6600 tokens", m)
	}
	if rd := poolSpent(r, poolReaders); rd != (swarmAmount{}) {
		t.Errorf("the readers' part was charged for the master: %+v", rd)
	}
	if calls, usd := tally.spent(); calls != 6 || !near(usd, 0.06) {
		t.Errorf("the turn counted %d calls, $%.2f; want each of the 6 once", calls, usd)
	}
}

// A CALL WITH NO BILL STILL COUNTS AGAINST THE SWARM: a local server that
// sends no usage left the swarm's call budget at zero however long it ran.
// The turn's own tally still counts nothing for it (/usage does not guess).
//
// Neuter check: put back provider.go's `!billed && !ended` (or drop the
// onBill call in addUnbilled) and the master's part spends no calls.
func TestACallWithNoBillStillCountsAgainstTheSwarm(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 2}
	r, turn, tally := billedRun(t, total, newFakeHooks())
	ctx, cancel := context.WithTimeout(turn, 30*time.Second)
	defer cancel()
	_, auto, _, _, err := runMasterOn(t, ctx, r, "",
		swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "wait"}),
		swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}),
		swarmCall(t, "5", map[string]any{"action": "finish"}),
		textSSE("done"),
	)
	if err != nil || auto != "" {
		t.Fatalf("err %v, autopilot %q", err, auto)
	}
	if m := poolSpent(r, poolMaster); m != (swarmAmount{Calls: 6}) {
		t.Errorf("the master's part spent %+v; want 6 calls and nothing else", m)
	}
	if calls, usd := tally.spent(); calls != 0 || usd != 0 {
		t.Errorf("the turn counted %d calls, $%.2f with no usage on the wire; want nothing", calls, usd)
	}
}

// A MASTER WHOSE PART AND LOANS ARE SPENT IS STOPPED, and the autopilot
// finishes its plan: the master is not a single point of failure, and it
// cannot spend the writers' money on its own thinking. A loan is one chunk
// (swarmelastic.go), so a call that overdraws by more than one is the end.
func TestAMasterWhosePartIsSpentGivesWayToTheAutopilot(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 1} // the master's part is $0.20, a loan $0.04
	r, turn, _ := billedRun(t, total, newFakeHooks())
	ctx, cancel := context.WithTimeout(turn, 30*time.Second)
	defer cancel()
	_, auto, _, _, err := runMasterOn(t, ctx, r, "",
		billedSSE(swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}), 0.15),
		billedSSE(swarmCall(t, "2", map[string]any{"action": "tell", "child": "w1"}), 0.50), // past the part and a loan
		billedSSE(swarmCall(t, "3", map[string]any{"action": "finish"}), 0.05),              // never reached
		textSSE("unreached"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(auto, errMasterBudgetSpent.Error()) {
		t.Errorf("autopilot reason %q", auto)
	}
	if r.statusOf("c1") != unitDone || r.statusOf("w-a") != unitDone {
		t.Errorf("c1 %s, w-a %s", r.statusOf("c1"), r.statusOf("w-a"))
	}
	if m := poolSpent(r, poolMaster); m.Calls != 2 {
		t.Errorf("the master made %d billed calls; it should stop at the one that spent its part", m.Calls)
	}
}

// A MASTER THAT RUNS PAST ITS PART BORROWS, and goes on to finish the swarm
// itself. Round 18's Run 1 measured the master's 10% spent by planning in 5 of
// 6 trials, and the autopilot -- which retries nothing and answers nothing --
// running the rest. The money moves; the total does not.
//
// Neuter check: make spendPool return the master's pool spent without
// topUpMasterLocked, and the autopilot takes over at the fifth call.
func TestAMasterThatRunsPastItsPartBorrows(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 1} // the master's part is $0.20: four of these calls
	r, turn, _ := billedRun(t, total, newFakeHooks())
	ctx, cancel := context.WithTimeout(turn, 30*time.Second)
	defer cancel()
	_, auto, _, _, err := runMasterOn(t, ctx, r, "",
		billedSSE(swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}), 0.05),
		billedSSE(swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}), 0.05),
		billedSSE(swarmCall(t, "3", map[string]any{"action": "wait"}), 0.05),
		billedSSE(swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}), 0.05),
		billedSSE(swarmCall(t, "5", map[string]any{"action": "wait"}), 0.05), // past its part
		billedSSE(swarmCall(t, "6", map[string]any{"action": "finish"}), 0.05),
		textSSE("done"),
	)
	if err != nil || auto != "" {
		t.Fatalf("err %v, autopilot %q: the master should have borrowed", err, auto)
	}
	if m := poolSpent(r, poolMaster); m.Calls != 7 || !near(m.USD, 0.30) {
		t.Errorf("the master spent %+v; want its seven calls (the last, its answer, unbilled), $0.30", m)
	}
	if lent := r.budget.lentTo(poolMaster); lent.USD <= 0 {
		t.Errorf("the master borrowed %+v; it ran past its $0.20", lent)
	}
	spent, unspent := r.budget.totals()
	if !near(spent.USD+unspent.USD, total.USD) || spent.Calls+unspent.Calls != total.Calls {
		t.Errorf("spent %+v + unspent %+v is not the total %+v: a loan made money", spent, unspent, total)
	}
}

// spendingHooks are writers and readers that make billed model calls.
type spendingHooks struct{ *fakeHooks }

func bill(ctx context.Context, usd float64) {
	usageTallyFrom(ctx).add(chunkUsage{PromptTokens: 1000, CompletionTokens: 100, Cost: &usd}, "test")
}

func (h spendingHooks) runWriter(ctx context.Context, child string, u swarmUnit, g *swarmShare, hint string) error {
	for i := 0; i < 10_000; i++ {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		bill(ctx, 0.01)
	}
	return errors.New("the writer was never stopped")
}

func (h spendingHooks) ask(ctx context.Context, id, q string) (string, error) {
	bill(ctx, 0.05)
	return "api/status.go:40", nil
}

// A WRITER WHOSE SHARE IS SPENT BORROWS, AND IS STOPPED WHEN NOTHING IS LEFT
// TO LEND: its unit fails with that reason (so the master can retry it), every
// bill reached the turn, and what the others keep was never lent -- the units
// still waiting can start, and the join's keep is whole.
//
// Neuter check: drop the r.billed wrapping in spawnWriter and the writer is
// never stopped; drop the writers' owed amount in lendableLocked and the
// waiting units are refused.
func TestAWriterWhoseShareIsSpentIsStopped(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 2}
	r, _, tally := billedRun(t, total, spendingHooks{newFakeHooks()})
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err != nil {
		t.Fatal(err)
	}
	waitChild(t, r.sup, "w1")
	if r.statusOf("c1") != unitFailed {
		t.Fatalf("c1 is %s", r.statusOf("c1"))
	}
	_, cause := r.sup.state("w1")
	if !errors.Is(cause, errShareSpent) {
		t.Errorf("w1 ended with %v", cause)
	}
	w := poolSpent(r, poolWriters)
	// c1's share: the writers' $1.00 split between 4 units waiting = $0.25, then loans.
	if w.USD <= 0.25+1e-9 {
		t.Errorf("the writers' part spent %+v; the writer should have borrowed past its $0.25", w)
	}
	if calls, _ := tally.spent(); calls != w.Calls {
		t.Errorf("the turn counted %d calls; the writer made %d", calls, w.Calls)
	}
	if keep := swarmWriterFloor.add(swarmWriterFloor); !r.budget.leftIn(poolReserve).covers(keep, false) {
		t.Errorf("the reserve has %+v left; its keep is %+v", r.budget.leftIn(poolReserve), keep)
	}
	r.budget.setPending(3)
	for _, u := range []string{"w-a", "w-b", "w-c"} {
		g, err := r.budget.admitWriter(u)
		if err != nil {
			t.Errorf("%s could not start after c1 borrowed: %v", u, err)
			continue
		}
		g.release(false)
	}
}

// A READER'S ANSWER IS THE READERS' SPEND, even though the master asked it
// from inside its own call: a child's tally reports to the turn, never to
// another child, so nothing is charged twice.
//
// Neuter check: drop the root walk in withChildTally and the master's part is
// charged for the answer too.
func TestAReadersAnswerIsChargedToTheReadersOnly(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 2}
	r, turn, tally := billedRun(t, total, spendingHooks{newFakeHooks()})
	if _, err := r.spawnReader("daemon/", ""); err != nil {
		t.Fatal(err)
	}
	inMaster := r.billed(turn, "master", func(a swarmAmount) bool { return r.budget.spendPool(poolMaster, a) }, func() {})
	if _, err := r.ask(inMaster, "r1", "where is the handler?"); err != nil {
		t.Fatal(err)
	}
	if rd, m := poolSpent(r, poolReaders), poolSpent(r, poolMaster); rd.Calls != 1 || m.Calls != 0 {
		t.Errorf("readers %+v, master %+v; the answer is the readers' alone", rd, m)
	}
	if calls, _ := tally.spent(); calls != 1 {
		t.Errorf("the turn counted the answer %d times", calls)
	}
}

// WHEN THE READERS' PART IS SPENT, every reader is stopped: they share it.
func TestReadersStopWhenTheirPartIsSpent(t *testing.T) {
	total := swarmAmount{Calls: 600, USD: 0.2} // the readers' part is $0.03
	r, turn, _ := billedRun(t, total, spendingHooks{newFakeHooks()})
	for _, area := range []string{"daemon/", "protocol/"} {
		if _, err := r.spawnReader(area, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.ask(turn, "r1", "q"); err != nil { // $0.05: more than the part
		t.Fatal(err)
	}
	for _, id := range []string{"r1", "r2"} {
		waitChild(t, r.sup, id)
	}
	for _, id := range []string{"r1", "r2"} {
		if _, cause := r.sup.state(id); !errors.Is(cause, errReadersBudgetSpent) {
			t.Errorf("%s ended with %v", id, cause)
		}
	}
	if _, err := r.spawnReader("docs/", ""); !errors.Is(err, errSwarmPoolSpent) {
		t.Errorf("a new reader with the part spent: %v", err)
	}
}

// A CHILD IS STILL HELD TO THE TURN'S LIMITS: its own tally keeps no limits,
// so it must ask the turn's -- or a swarm would run past an unattended run's
// --max-tokens, or the session's and the day's spend limits.
//
// Neuter check: drop the parent branch of spendReached and the child sees no limit.
func TestAChildIsHeldToTheTurnsLimits(t *testing.T) {
	turn, tally := withUsageTally(context.Background())
	tally.limits = &connLimits{maxTokens: 1500}
	child := withChildTally(turn, func(int, float64) {})
	bill(child, 0.01)
	bill(child, 0.01)
	if usageTallyFrom(child).spendReached() == nil {
		t.Error("2200 tokens billed under a 1500-token limit, and the child was not stopped")
	}
}
