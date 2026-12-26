package main

import (
	"errors"
	"fmt"
	"strings"

	"mochiii/daemon/mcp"
)

// NEW UNITS DURING THE RUN (S7; docs/SWARM_DESIGN.md, "New units during the
// run").
//
// A writer that finds work outside its unit proposes it with propose_unit:
// the goal, the files, the dependencies, the check, and why. No model decides
// whether it joins: the daemon's checks accept it only if
//
//   - its files are owned by no unit (validateUnits, as for the master's plan),
//     or are whole entries of the proposer's own unit that the proposer has not
//     changed in its copy -- those are handed over: the proposer's unit stops
//     owning them, in the plan and in its copy, so its merge cannot overwrite
//     the new unit's work with the bytes it forked;
//   - the plan stays at 12 units or fewer (validateUnits);
//   - enough of the writers' budget is unspent for one more unit's share
//     (roomForOneMore).
//
// An accepted unit joins the plan and starts when a worker is free; the master
// is told. A refused one comes back with the reason. An integrator is never
// proposed (validateUnits refuses it): the join starts the integrator.

// swarmProposalWhyRunes bounds a proposal's reason.
const swarmProposalWhyRunes = 600

// proposeUnit adds u to the plan for writer from, after the checks, and
// returns the entries of from's unit it handed over. unchanged reports whether
// one entry of the proposer's unit is as it was when its copy was made.
func (r *swarmRun) proposeUnit(from string, u swarmUnit, why string, unchanged func(entry string) (bool, error)) ([]string, error) {
	if r.off.replan {
		return nil, errors.New(extraOff("proposing a unit", "replan"))
	}
	why = truncateRunes(strings.TrimSpace(why), swarmProposalWhyRunes)
	u.ID, u.Title, u.Kind = strings.TrimSpace(u.ID), strings.TrimSpace(u.Title), strings.TrimSpace(u.Kind)
	switch {
	case why == "":
		return nil, errors.New("say why the swarm needs this unit")
	case u.Title == "" || strings.TrimSpace(u.Goal) == "":
		return nil, errors.New("a unit needs a title and a goal")
	}
	switch u.Kind {
	case "":
		u.Kind = "edit"
	case "race":
		return nil, errors.New("a race is the master's to plan: propose an edit, contract or research unit")
	}

	// Which of the proposed files are the proposer's own, to hand over.
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return nil, errors.New("the swarm is finishing; nothing more can be planned")
	}
	mine := r.childUnit[from]
	var mineOwns []string
	for _, pu := range r.units {
		if pu.ID == mine {
			mineOwns = pu.Owns
			if pu.Kind == "race" {
				r.mu.Unlock()
				return nil, errors.New("a race's attempt proposes no unit: say what you found, and the master can plan it")
			}
		}
	}
	if u.ID == "" {
		u.ID = r.proposalIDLocked()
	}
	r.mu.Unlock()
	var handed []string
	for _, p := range u.Owns {
		c := cleanOwned(p)
		if c == "" {
			continue // validateUnits says why
		}
		for _, e := range mineOwns {
			switch {
			case e == c:
				handed = append(handed, e)
			case ownsOverlap(e, c):
				return nil, fmt.Errorf("%s overlaps %s of your own unit: hand over a whole entry of it, or none", c, e)
			}
		}
	}
	if len(handed) > 0 && len(handed) == len(mineOwns) {
		return nil, errors.New("that hands over every file of your unit: finish your unit instead, and say what is left")
	}
	for _, e := range handed {
		same, err := unchanged(e)
		switch {
		case err != nil:
			return nil, fmt.Errorf("could not compare %s with how it was: %v", e, err)
		case !same:
			return nil, fmt.Errorf("you have changed %s, so it is not handed over: finish it in your unit, or propose other files", e)
		}
	}

	asked, err := r.askAdded(from, u, why, mine, handed) // swarmguard.go: a goal change is the person's
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	if r.finished || r.childUnit[from] != mine {
		r.mu.Unlock()
		return nil, errors.New("the swarm changed while the proposal was checked; propose it again")
	}
	accepted := make([]swarmUnit, len(r.units))
	copy(accepted, r.units)
	for i := range accepted {
		if accepted[i].ID == mine && len(handed) > 0 {
			accepted[i].Owns = withoutEntries(accepted[i].Owns, handed) // a new slice: snapshots share the old
		}
	}
	if err := validateUnits(accepted, []swarmUnit{u}); err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("refused: %v", err)
	}
	if err := r.budget.roomForOneMore(r.countLocked(unitPlanned)); err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("refused: %v", err)
	}
	owns := make([]string, 0, len(u.Owns))
	for _, p := range u.Owns {
		owns = append(owns, cleanOwned(p))
	}
	u.Owns = owns
	r.units = append(accepted, u)
	r.status[u.ID] = unitPlanned
	r.budget.setPending(r.countLocked(unitPlanned))
	what := fmt.Sprintf("%s proposed unit %s (%s), accepted: %s", from, u.ID, u.Title, why)
	if len(handed) > 0 {
		what += "; handed over from unit " + mine + ": " + strings.Join(handed, ", ")
	}
	l := r.noteLocked(what)
	r.mu.Unlock()
	r.recordAdded(swarmAddedUnit{ID: u.ID, Title: u.Title, By: from, Why: why, Asked: asked})
	r.persistRecord(l)
	r.sup.emit(swarmEvent{Kind: "proposed", Child: from, Detail: truncateForClient(fmt.Sprintf("unit %s (%s), owns %s: %s",
		u.ID, u.Title, orNone(u.Owns), why), swarmEventMaxBytes)})
	return handed, nil
}

// proposalIDLocked is an id no unit has. The caller holds r.mu.
func (r *swarmRun) proposalIDLocked() string {
	used := map[string]bool{}
	for _, u := range r.units {
		used[u.ID] = true
	}
	for n := 1; ; n++ {
		if id := fmt.Sprintf("p%d", n); !used[id] {
			return id
		}
	}
}

// ownsOf is unit id's files as the plan stands: a proposal may have handed
// some of them over since its writer started.
func (r *swarmRun) ownsOf(id string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, u := range r.units {
		if u.ID == id {
			return u.Owns
		}
	}
	return nil
}

// withoutEntries is owns less drop, in a new slice.
func withoutEntries(owns, drop []string) []string {
	out := make([]string, 0, len(owns))
	for _, e := range owns {
		keep := true
		for _, d := range drop {
			if e == d {
				keep = false
			}
		}
		if keep {
			out = append(out, e)
		}
	}
	return out
}

// roomForOneMore reports whether the writers' budget holds a share for one
// more unit. The running writers hold shares of the pool and give back what
// they do not spend, so what is counted is everything the writers have not
// spent -- left in the pool and unspent in live shares -- spread evenly over
// the running units, the pending ones and this one. An accepted unit's writer
// is admitted (admitWriter) once that much is back in the pool: when a worker
// is free.
func (b *swarmBudget) roomForOneMore(pending int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	unspent := b.left[poolWriters]
	for g := range b.grants {
		u := g.limit.sub(g.used)
		unspent = unspent.add(swarmAmount{Calls: max(u.Calls, 0), USD: max(u.USD, 0), Tokens: max(u.Tokens, 0)})
	}
	share := unspent.divide(pending + len(b.grants) + 1)
	if need := b.writerNeed(); !share.covers(need, b.tokensBounded) {
		return fmt.Errorf("%w: one more unit would get %s, and a unit has needed %s", errSwarmBudgetShort,
			share.say(b.tokensBounded), need.say(b.tokensBounded))
	}
	return nil
}

// unchangedIn reports whether entry's files in the writer's copy are the bytes
// they had when the copy was made (ancestor): none changed, added or removed.
func unchangedIn(copy *stagedWorkspace, ancestor map[string][]byte, entry string) (bool, error) {
	o := ownedSet([]string{entry})
	now, err := ownedFiles(copy, o)
	if err != nil {
		return false, err
	}
	for rel, b := range now {
		if old, ok := ancestor[rel]; !ok || string(old) != string(b) {
			return false, nil
		}
	}
	for rel := range ancestor {
		if _, ok := now[rel]; !ok && o.covers(rel) {
			return false, nil
		}
	}
	return true, nil
}

// proposeUnitResult is propose_unit for writer child, whose copy was made with
// ancestor's bytes. What it hands over it can no longer edit.
func proposeUnitResult(r *swarmRun, child string, u swarmUnit, why string, copy *stagedWorkspace, ancestor map[string][]byte) mcp.Result {
	handed, err := r.proposeUnit(child, u, why, func(entry string) (bool, error) { return unchangedIn(copy, ancestor, entry) })
	if err != nil {
		return mcp.Result{Content: "Not added: " + err.Error(), IsError: true}
	}
	text := "Accepted: the unit joins the plan and starts when a worker is free. Carry on with your own unit."
	if len(handed) > 0 {
		r.mu.Lock()
		mine := r.childUnit[child]
		r.mu.Unlock()
		// The writer's tool calls run one at a time on its own goroutine, so no
		// edit of its reads the ownership while it is swapped.
		owns, err := newOwnership(child, r.ownsOf(mine))
		if err != nil {
			owns = &ownership{worker: child, refused: &refusalCount{}}
		}
		if copy.owns != nil && copy.owns.refused != nil {
			owns.refused = copy.owns.refused // the guard's count goes on across the hand-over
		}
		copy.owns = owns
		text += " It now owns " + strings.Join(handed, ", ") + ", so your unit no longer does: leave them to it."
	}
	return mcp.Result{Content: text}
}
