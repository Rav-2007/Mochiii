package main

// THE SWARM'S POOLS LEND TO EACH OTHER (Round 18, Run 1, 2026-12-27).
//
// The four pools of swarmbudget.go were cut once, when the swarm started, and
// never moved. Run 1 measured what that did, on six wide tasks, 150 calls a
// trial, DeepSeek V4 Flash:
//
//   - the master's 10% (15 calls) was spent by the time it had planned in 5 of
//     6 trials, so the autopilot ran the rest: no retry, no hint, no answer to
//     a failed unit;
//   - writers were admitted with 21 to 24 calls, and two units ran out mid-work
//     and failed;
//   - the swarm used 37 to 88 of its 150 calls. The reserve was never touched.
//
// So a pool that runs out now borrows from what the others will not need: a
// chunk at a time, never past the swarm's total, the money only moving.
//
//   - The master borrows from the readers, then the reserve, then the writers'
//     spare.
//   - A writer whose share runs out borrows from the writers' spare, then the
//     reserve, then the readers.
//
// What is never lent:
//
//   - THE RESERVE'S KEEP (reserveKeep): enough for the join's goal check, asked
//     twice, and for one integrator at a writer's floor and one repair, so the
//     join is still sure of something;
//   - THE WRITERS' NEED: each unit not yet started, at what a unit has been
//     measured to need (writerNeed);
//   - A THIRD OF THE READERS' POOL, for the readers already asked to map an
//     area.

// swarmLendChunks is how many chunks the total is cut into for lending: a
// loan is a 25th of the swarm's budget, with a floor (swarmLendFloorCalls).
const swarmLendChunks = 25

// swarmLendFloorCalls is the smallest loan in calls: fewer is not enough for a
// segment's work and its check.
const swarmLendFloorCalls = 6

// lendChunk is the size of one loan.
func (b *swarmBudget) lendChunk() swarmAmount {
	c := b.total.divide(swarmLendChunks)
	c.Calls = max(c.Calls, swarmLendFloorCalls)
	return c
}

// positive is a with every measure below zero made zero.
func (a swarmAmount) positive() swarmAmount {
	return swarmAmount{Calls: max(a.Calls, 0), USD: max(a.USD, 0), Tokens: max(a.Tokens, 0)}
}

// least is the smaller of a and b in each measure.
func (a swarmAmount) least(b swarmAmount) swarmAmount {
	return swarmAmount{Calls: min(a.Calls, b.Calls), USD: min(a.USD, b.USD), Tokens: min(a.Tokens, b.Tokens)}
}

// most is the larger of a and b in each measure.
func (a swarmAmount) most(b swarmAmount) swarmAmount {
	return swarmAmount{Calls: max(a.Calls, b.Calls), USD: max(a.USD, b.USD), Tokens: max(a.Tokens, b.Tokens)}
}

// THE RESERVE KEEPS THE GOAL CHECK'S CALLS TOO (round18-reach Run 1,
// 2027-01-02). The keep was one integrator at a writer's floor and one
// repair: 24 of a 150-call trial's 30. The goal check came later
// (goalcheck.go), and the reserve pays it. In four_endpoints the writers
// borrowed the reserve down to its keep, the check spent one call and named
// the very gap the hidden test then failed on, and the goal review was
// refused: half of 23 calls is 11, and a writer's floor is 12.
//
// So the keep holds the check as well, asked twice: when the last unit is done
// (checkGoalEarly), and once more when a merge after it made it stale. 18
// checks measured in three paid rounds spent 1 call each, at most 9,481
// tokens and under $0.001; a check's prompt and answer are capped near 20,000
// tokens (goalCheckDocsBytes, goalCheckChangeBytes, goalCheckAnswerBytes).
var swarmGoalCheckKeep = swarmAmount{Calls: 2, USD: 0.10, Tokens: 40_000}

// reserveKeep is what the reserve never lends: the goal check twice and two
// integrators at a writer's floor, never more than the reserve was cut with.
func (b *swarmBudget) reserveKeep() swarmAmount {
	return swarmWriterFloor.add(swarmWriterFloor).add(swarmGoalCheckKeep).least(b.initial[poolReserve])
}

// lendableLocked is what pool p can lend now, without touching what it keeps.
func (b *swarmBudget) lendableLocked(p swarmPool) swarmAmount {
	switch p {
	case poolReserve:
		return b.left[p].sub(b.reserveKeep()).positive()
	case poolWriters:
		need := b.writerNeed()
		owed := swarmAmount{Calls: need.Calls * b.pending, USD: need.USD * float64(b.pending),
			Tokens: need.Tokens * int64(b.pending)}
		return b.left[p].sub(owed).positive()
	case poolReaders:
		return b.left[p].sub(b.initial[poolReaders].divide(3)).positive()
	default: // the master lends to nobody: it has to see the swarm to its end
		return swarmAmount{}
	}
}

// lendLocked takes up to one chunk from lenders, in order, and returns what it
// took: zero in a measure no lender had. Measures that are not bounded (tokens,
// when the provider reports cost) are not lent and do not stop a loan.
func (b *swarmBudget) lendLocked(lenders ...swarmPool) swarmAmount {
	want := b.lendChunk()
	if !b.tokensBounded {
		want.Tokens = 0
	}
	var got swarmAmount
	for _, p := range lenders {
		give := b.lendableLocked(p).least(want.sub(got).positive())
		if !b.tokensBounded {
			give.Tokens = 0
		}
		if give.Calls <= 0 && give.USD <= 1e-9 && give.Tokens <= 0 {
			continue
		}
		b.left[p] = b.left[p].sub(give)
		got = got.add(give)
	}
	return got
}

// loanCovers reports whether a loan lifts what is left out of spent: every
// bounded measure that was out is back above zero.
func loanCovers(left swarmAmount, tokensBounded bool) bool {
	return !left.spentOut(tokensBounded)
}

// topUpMasterLocked lends to the master's pool when it is spent; true when the
// master can go on.
func (b *swarmBudget) topUpMasterLocked() bool {
	if loanCovers(b.left[poolMaster], b.tokensBounded) {
		return true
	}
	got := b.lendLocked(poolReaders, poolReserve, poolWriters)
	b.left[poolMaster] = b.left[poolMaster].add(got)
	b.lent[poolMaster] = b.lent[poolMaster].add(got)
	return loanCovers(b.left[poolMaster], b.tokensBounded)
}

// growLocked lends to a writer's or an integrator's share when what is left
// of it is spent; true when it can go on.
func (g *swarmShare) growLocked() bool {
	b := g.b
	if loanCovers(g.limit.sub(g.used), b.tokensBounded) {
		return true
	}
	got := b.lendLocked(poolWriters, poolReserve, poolReaders)
	g.limit = g.limit.add(got)
	b.lent[g.pool] = b.lent[g.pool].add(got)
	return loanCovers(g.limit.sub(g.used), b.tokensBounded)
}

// topUp is a writer's long task asking for more at its budget's edge
// (taskRun.check): its share grows by a loan when it is nearly spent, and the
// run's limits follow the share. false when nothing could be lent, and the
// run ends on its budget as before.
func (g *swarmShare) topUp(run *taskRun, reserve int) bool {
	if g == nil || run == nil {
		return false
	}
	spent := run.spent() // before the budget's lock: the run's usage has its own
	b := g.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.closed {
		return false
	}
	near := func() bool {
		return spent.Calls+reserve >= g.limit.Calls || spent.USD >= g.limit.USD-1e-9
	}
	if near() {
		got := b.lendLocked(poolWriters, poolReserve, poolReaders)
		g.limit = g.limit.add(got)
		b.lent[g.pool] = b.lent[g.pool].add(got)
	}
	if near() {
		return false
	}
	run.budget.calls = min(g.limit.Calls, maxTaskCalls)
	run.budget.usd = min(g.limit.USD, maxTaskUSD)
	return spent.Calls+reserve < run.budget.calls && spent.USD < run.budget.usd
}

// lentTo is what each pool and share has borrowed, for the dashboard and the
// tests: the money moved, the total did not.
func (b *swarmBudget) lentTo(p swarmPool) swarmAmount {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lent[p]
}

// swarmTopUp is the long task's hook at its budget's edge: a swarm writer's
// run asks its share for a loan before it ends on its budget.
func (r *taskRun) swarmTopUp(reserve int) bool {
	return r != nil && r.swarm != nil && r.swarm.grant != nil && r.swarm.grant.topUp(r, reserve)
}
