package main

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// ONE BUDGET FOR A SWARM, SPLIT SO NO PART CAN DRINK ANOTHER'S
// (docs/SWARM_DESIGN.md, "Master, readers and the rolling join").
//
// A swarm's budget -- model calls, dollars, and tokens for a provider that
// reports no cost -- is cut into four pools when the swarm starts:
//
//	master   20%   the agent that plans and delegates
//	readers  10%   the long-lived read-only agents, shared between them
//	writers  50%   taken per unit when it is admitted; what it does not spend comes back
//	reserve  20%   the join and the integrator
//
// THE RESERVE'S KEEP IS UNREACHABLE BY THE OTHERS. The first run of the
// pipeline's cost comparison (MULTI_AGENT_DESIGN.md §14) went incomplete
// because its early phases spent the whole pool and the answering phase had
// nothing; a swarm whose workers spend everything has nothing left to join
// them with. What the reserve holds above its keep is lent when a pool runs
// out (swarmelastic.go): Run 1 of Round 18 measured the master's 10% spent by
// planning in 5 of 6 trials, with the reserve untouched in all six.
//
// A WRITER IS ADMITTED OR REFUSED, never started short. admitWriter gives a
// unit an equal share of what is left in the writers' pool for the units not
// yet started, and refuses when that share is below what a unit has been
// measured to need (the median spend of the units already finished, with a
// floor). A refusal goes back to the master with the reason, so it can merge
// units or finish with what it has. Time is not a pool: the swarm has one
// deadline, and every child runs under it.
//
// Every method is safe from any goroutine: the children spend at once.

// swarmPool is one of the four parts.
type swarmPool int

const (
	poolMaster swarmPool = iota
	poolReaders
	poolWriters
	poolReserve
	swarmPools
)

var swarmPoolNames = [swarmPools]string{"master", "readers", "writers", "reserve"}

func (p swarmPool) String() string {
	if p < 0 || p >= swarmPools {
		return fmt.Sprintf("pool(%d)", int(p))
	}
	return swarmPoolNames[p]
}

// swarmPoolShares are the parts, in hundredths. They sum to 100.
var swarmPoolShares = [swarmPools]int{20, 10, 50, 20}

// swarmAmount is an amount of budget. Tokens 0 means tokens are not bounded:
// they are, only when the provider reports no cost.
type swarmAmount struct {
	Calls  int     `json:"calls"`
	USD    float64 `json:"usd"`
	Tokens int64   `json:"tokens,omitempty"`
}

func (a swarmAmount) add(b swarmAmount) swarmAmount {
	return swarmAmount{Calls: a.Calls + b.Calls, USD: a.USD + b.USD, Tokens: a.Tokens + b.Tokens}
}

func (a swarmAmount) sub(b swarmAmount) swarmAmount {
	return swarmAmount{Calls: a.Calls - b.Calls, USD: a.USD - b.USD, Tokens: a.Tokens - b.Tokens}
}

// part is a share of a, in hundredths, rounded down for calls and tokens.
func (a swarmAmount) part(hundredths int) swarmAmount {
	return swarmAmount{Calls: a.Calls * hundredths / 100, USD: a.USD * float64(hundredths) / 100,
		Tokens: a.Tokens * int64(hundredths) / 100}
}

// divide is a / n, rounded down.
func (a swarmAmount) divide(n int) swarmAmount {
	if n <= 1 {
		return a
	}
	return swarmAmount{Calls: a.Calls / n, USD: a.USD / float64(n), Tokens: a.Tokens / int64(n)}
}

// covers reports whether a is at least b in every measure that is bounded.
func (a swarmAmount) covers(b swarmAmount, tokensBounded bool) bool {
	return a.Calls >= b.Calls && a.USD >= b.USD-1e-9 && (!tokensBounded || a.Tokens >= b.Tokens)
}

// spentOut reports whether nothing is left of a in a bounded measure.
func (a swarmAmount) spentOut(tokensBounded bool) bool {
	return a.Calls <= 0 || a.USD <= 1e-9 || (tokensBounded && a.Tokens <= 0)
}

// The least a writer is admitted with when no unit has finished yet, and the
// floor under the measured need after.
var swarmWriterFloor = swarmAmount{Calls: 12, USD: 0.05, Tokens: 60_000}

// Errors admitWriter returns, as the master is told them.
var (
	errSwarmBudgetShort = errors.New("not enough of the writers' budget is left for another unit")
	errSwarmPoolSpent   = errors.New("this part of the swarm's budget is spent")
)

// swarmBudget is the swarm's budget and what each part has left.
type swarmBudget struct {
	mu            sync.Mutex
	total         swarmAmount
	tokensBounded bool
	left          [swarmPools]swarmAmount // not yet granted or spent
	initial       [swarmPools]swarmAmount // as cut at the start: what a pool keeps is measured against it
	lent          [swarmPools]swarmAmount // borrowed by a pool, or by the shares taken from it (swarmelastic.go)
	spent         [swarmPools]swarmAmount // spent, by pool
	grants        map[*swarmShare]bool    // live writer grants
	finished      []swarmAmount           // what each finished writer spent
	pending       int                     // writer units planned and not yet started
}

// newSwarmBudget cuts total into the four pools. A Tokens of 0 leaves tokens unbounded.
func newSwarmBudget(total swarmAmount) *swarmBudget {
	b := &swarmBudget{total: total, tokensBounded: total.Tokens > 0, grants: map[*swarmShare]bool{}}
	given := swarmAmount{}
	for p := swarmPool(0); p < swarmPools; p++ {
		b.left[p] = total.part(swarmPoolShares[p])
		given = given.add(b.left[p])
	}
	b.left[poolReserve] = b.left[poolReserve].add(total.sub(given)) // what rounding left goes to the reserve
	b.initial = b.left
	return b
}

// swarmShare is a share a writer holds while it runs. pool is where it was
// taken from, and where what it does not spend goes back: the writers' pool,
// or the reserve for an integrator (admitIntegrator).
type swarmShare struct {
	b      *swarmBudget
	unit   string
	pool   swarmPool
	limit  swarmAmount
	used   swarmAmount
	closed bool
}

// setPending says how many writer units are planned and not yet started, so
// a share is what is left divided between them.
func (b *swarmBudget) setPending(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = max(n, 0)
}

// writerNeed is what a unit is measured to need: the median of what the
// finished units spent, never below the floor.
func (b *swarmBudget) writerNeed() swarmAmount {
	need := swarmWriterFloor
	if len(b.finished) == 0 {
		return need
	}
	calls := make([]int, len(b.finished))
	usd := make([]float64, len(b.finished))
	tokens := make([]int64, len(b.finished))
	for i, f := range b.finished {
		calls[i], usd[i], tokens[i] = f.Calls, f.USD, f.Tokens
	}
	sort.Ints(calls)
	sort.Float64s(usd)
	sort.Slice(tokens, func(i, j int) bool { return tokens[i] < tokens[j] })
	mid := len(b.finished) / 2
	need.Calls = max(need.Calls, calls[mid])
	need.USD = max(need.USD, usd[mid])
	need.Tokens = max(need.Tokens, tokens[mid])
	return need
}

// admitWriter takes a share of the writers' pool for unit: what is left,
// divided between it and the units still waiting to start. Refused, with the
// reason, when that share is less than a unit is measured to need.
func (b *swarmBudget) admitWriter(unit string) (*swarmShare, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	share := b.left[poolWriters].divide(max(b.pending, 1))
	need := b.writerNeed()
	if !share.covers(need, b.tokensBounded) {
		return nil, fmt.Errorf("%w: unit %s would get %s, and a unit has needed %s", errSwarmBudgetShort, unit,
			share.say(b.tokensBounded), need.say(b.tokensBounded))
	}
	b.left[poolWriters] = b.left[poolWriters].sub(share)
	if b.pending > 0 {
		b.pending--
	}
	g := &swarmShare{b: b, unit: unit, pool: poolWriters, limit: share}
	b.grants[g] = true
	return g, nil
}

// errSwarmReserveShort is admitIntegrator's refusal.
var errSwarmReserveShort = errors.New("not enough of the reserve is left for an integrator")

// admitIntegrator takes an integrator's share from the reserve: half of what
// is left of it, so a second repair (the whole check's, swarmjoin.go) still
// finds some; a writer's floor when half is less and the reserve holds that
// much. Refused only when the reserve holds less than the least a writer
// starts with. Besides integrators only the join's goal check and the loans
// above its keep (swarmelastic.go) take from the reserve: it is what the join
// is sure of.
//
// THE FLOOR WHEN HALF IS SHORT (round18-reach Run 1, 2027-01-02): with half
// alone, a reserve at its keep of two floors admitted one integrator, and the
// repair the keep was for got half of the rest and was refused. A grant half
// already covered is the same as before; the floor is given only where half
// was refused, so no step of the join is admitted with less than it was.
func (b *swarmBudget) admitIntegrator(unit string) (*swarmShare, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	left := b.left[poolReserve]
	share := left.divide(2).most(swarmWriterFloor).least(left)
	if !share.covers(swarmWriterFloor, b.tokensBounded) {
		return nil, fmt.Errorf("%w: it would get %s, and a writer starts with %s", errSwarmReserveShort,
			share.say(b.tokensBounded), swarmWriterFloor.say(b.tokensBounded))
	}
	b.left[poolReserve] = b.left[poolReserve].sub(share)
	g := &swarmShare{b: b, unit: unit, pool: poolReserve, limit: share}
	b.grants[g] = true
	return g, nil
}

// spend records what a writer spent, and reports whether its share is gone.
func (g *swarmShare) spend(a swarmAmount) (exhausted bool) {
	b := g.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.closed {
		return true
	}
	g.used = g.used.add(a)
	b.spent[g.pool] = b.spent[g.pool].add(a)
	return g.limit.sub(g.used).spentOut(b.tokensBounded) && !g.growLocked() // a loan first (swarmelastic.go)
}

// release ends the grant: what was not spent goes back to its pool, and when
// a writer's unit finished its work, what it spent becomes part of the
// measure the next units are admitted against (an integrator's is not: it
// repairs a join, it is no unit). Safe to call twice.
func (g *swarmShare) release(finished bool) {
	b := g.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.closed {
		return
	}
	g.closed = true
	delete(b.grants, g)
	unspent := g.limit.sub(g.used)
	if unspent.Calls > 0 || unspent.USD > 0 || unspent.Tokens > 0 {
		b.left[g.pool] = b.left[g.pool].add(swarmAmount{Calls: max(unspent.Calls, 0),
			USD: max(unspent.USD, 0), Tokens: max(unspent.Tokens, 0)})
	}
	if finished && g.pool == poolWriters {
		b.finished = append(b.finished, g.used)
	}
}

// spendPool records what the master, a reader or the join spent from its own
// pool, and reports whether that pool is gone. The reserve is spent only by
// the join: a writer's spending goes through its grant.
func (b *swarmBudget) spendPool(p swarmPool, a swarmAmount) (exhausted bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p == poolWriters || p < 0 || p >= swarmPools {
		return true
	}
	b.left[p] = b.left[p].sub(a)
	b.spent[p] = b.spent[p].add(a)
	if p == poolMaster {
		return !b.topUpMasterLocked() // a loan first (swarmelastic.go)
	}
	return b.left[p].spentOut(b.tokensBounded)
}

// poolLeft reports whether p has anything left.
func (b *swarmBudget) poolLeft(p swarmPool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.left[p].spentOut(b.tokensBounded)
}

// leftIn is what p has left.
func (b *swarmBudget) leftIn(p swarmPool) swarmAmount {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.left[p]
}

// spentFraction is the largest share of the total spent in any bounded
// measure: 0.8 is when the master is told to finish.
func (b *swarmBudget) spentFraction() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	var all swarmAmount
	for p := swarmPool(0); p < swarmPools; p++ {
		all = all.add(b.spent[p])
	}
	f := 0.0
	if b.total.Calls > 0 {
		f = max(f, float64(all.Calls)/float64(b.total.Calls))
	}
	if b.total.USD > 0 {
		f = max(f, all.USD/b.total.USD)
	}
	if b.tokensBounded {
		f = max(f, float64(all.Tokens)/float64(b.total.Tokens))
	}
	return f
}

// totals is what has been spent in all, and what is still unspent anywhere
// (left in pools plus the unspent part of live grants). The two always add
// up to the total: the leak check in the tests holds the budget to that.
func (b *swarmBudget) totals() (spent, unspent swarmAmount) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for p := swarmPool(0); p < swarmPools; p++ {
		spent = spent.add(b.spent[p])
		unspent = unspent.add(b.left[p])
	}
	for g := range b.grants {
		unspent = unspent.add(g.limit.sub(g.used))
	}
	return spent, unspent
}

// snapshot is what the ledger keeps of the budget: what each pool spent, and
// what each finished writer spent (the measure the next units are admitted
// against). A live grant's unspent part is not kept: a resumed swarm has no
// live grants, and what they had not spent is back in its pool.
func (b *swarmBudget) snapshot() (spent map[string]swarmAmount, finishes []swarmAmount) {
	b.mu.Lock()
	defer b.mu.Unlock()
	spent = map[string]swarmAmount{}
	for p := swarmPool(0); p < swarmPools; p++ {
		if a := b.spent[p]; a != (swarmAmount{}) {
			spent[p.String()] = a
		}
	}
	return spent, append([]swarmAmount(nil), b.finished...)
}

// restore takes back what a saved swarm had spent, from a budget with nothing
// granted yet. A pool name it does not know is refused rather than dropped:
// dropping it would hand the resumed swarm money its first run already spent.
func (b *swarmBudget) restore(spent map[string]swarmAmount, finishes []swarmAmount) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.grants) > 0 {
		return errors.New("a budget is restored before any writer starts")
	}
	for name, a := range spent {
		p := swarmPool(-1)
		for q := swarmPool(0); q < swarmPools; q++ {
			if q.String() == name {
				p = q
			}
		}
		if p < 0 {
			return fmt.Errorf("the saved budget names a pool %q this version does not have", name)
		}
		if a.Calls < 0 || a.USD < 0 || a.Tokens < 0 {
			return fmt.Errorf("the saved budget has a negative amount spent from %s", name)
		}
		b.left[p] = b.left[p].sub(a)
		b.spent[p] = b.spent[p].add(a)
	}
	b.finished = append(b.finished, finishes...)
	return nil
}

// dashboard is the line the master reads after every wait.
func (b *swarmBudget) dashboard() string {
	frac := b.spentFraction()
	b.mu.Lock()
	defer b.mu.Unlock()
	return fmt.Sprintf("budget: %.0f%% spent · writers' pool %s left · %d unit(s) running · reserve %s held for the join",
		frac*100, b.left[poolWriters].say(b.tokensBounded), len(b.grants), b.left[poolReserve].say(b.tokensBounded))
}

// say is a in words.
func (a swarmAmount) say(tokens bool) string {
	s := fmt.Sprintf("%d calls, $%.2f", a.Calls, a.USD)
	if tokens {
		s += fmt.Sprintf(", %dk tokens", a.Tokens/1000)
	}
	return s
}
