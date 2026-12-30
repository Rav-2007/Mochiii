package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// THE SWARM'S ONE ENTRY AND WHAT A CLIENT MAY SEE OF IT (docs/SWARM_DESIGN.md,
// "Master, readers and the rolling join").
//
// runSwarm is what the /swarm command calls (S6, swarmstatus.go and the
// routing in server.go): a new swarm from a goal, or a saved one resumed. It
// builds the supervisor, the budget, the record and the run, hands the run to
// the caller, runs the master (and the autopilot after it, when it must), and
// ends every child before it returns.
//
// snapshot is the run as plain values, so the status sent to a client is
// built from a copy and nothing outside the swarm reaches into its fields.
// onChange is told after every change the record keeps.

// swarmStart is what runSwarm takes from the turn.
type swarmStart struct {
	Goal   string      // a new swarm's goal; ignored when resuming
	Resume string      // "" for a new swarm; protocol.TaskLatest or a swarm's ID
	Budget swarmAmount // a new swarm's budget; a resumed one keeps its own
	Hooks  swarmHooks  // the writers, readers and asks (S4, S4b)
	Turn   swarmMasterTurn

	// ConfirmPlan shows the person each plan the master makes, before any of
	// it can start (nil: every plan is taken, as in an unattended run).
	ConfirmPlan func(ctx context.Context, units []swarmUnit) (bool, error)
	// OnRun is given the run as soon as it exists, before its first change;
	// OnChange is told after every change, outside every lock the swarm
	// holds, so it may call snapshot -- and from whichever goroutine made the
	// change (a writer ends on its own), so two calls may overlap.
	OnChange func()
	OnRun    func(*swarmRun)
}

var errSwarmNoWriters = errors.New("the swarm has no writers to start")

// runSwarm runs one swarm to its end and returns the run (for its last
// snapshot) and the master's result.
func (s *Server) runSwarm(ctx context.Context, st swarmStart) (*swarmRun, agentResult, error) {
	if st.Hooks == nil {
		return nil, agentResult{}, errSwarmNoWriters
	}
	realRoot, err := s.realWorkspaceRoot()
	if err != nil {
		return nil, agentResult{}, err
	}
	sup := newSwarmSupervisor(ctx)
	defer sup.shutdown(nil) // the readers end with the swarm; the record keeps them for a resume

	var (
		r      *swarmRun
		goal   string
		resume string
	)
	if st.Resume == "" {
		goal = strings.TrimSpace(st.Goal)
		switch {
		case goal == "":
			return nil, agentResult{}, errors.New("a swarm needs a goal")
		case st.Budget.Calls <= 0 || st.Budget.USD <= 0 || st.Budget.Tokens < 0:
			return nil, agentResult{}, fmt.Errorf("a swarm needs a budget of calls and dollars; it was given %s", st.Budget.say(true))
		}
		r = newSwarmRun(sup, newSwarmBudget(st.Budget), st.Hooks)
		r.lean = swarmLeanRuns // swarmlean.go: the daemon runs the master's plan
		r.rec = newSwarmRecorder(realRoot, goal, st.Budget, time.Now())
		r.confirmPlan, r.onChange = st.ConfirmPlan, st.OnChange
		if st.OnRun != nil {
			st.OnRun(r) // before the first change, so OnChange can always snapshot
		}
		r.note("started: " + goal)
	} else {
		l, err := loadSwarmLedger(realRoot, st.Resume)
		if err != nil {
			return nil, agentResult{}, err
		}
		var interrupted []string
		r, interrupted, err = resumeSwarm(l, sup, st.Hooks)
		if err != nil {
			return nil, agentResult{}, err
		}
		r.lean = swarmLeanRuns // swarmlean.go
		// Set before any reader starts: a reader's end is a change too.
		r.confirmPlan, r.onChange = st.ConfirmPlan, st.OnChange
		if st.OnRun != nil {
			st.OnRun(r)
		}
		goal = l.Goal
		resume = renderSwarmState(l, r, interrupted, r.restoreReaders(l.Readers))
	}
	t := st.Turn
	t.goal, t.resume = goal, resume
	res, _, err := s.runSwarmMaster(ctx, r, t)
	return r, res, err
}

// What a client may see of a swarm: plain values, copied.
type swarmSnapshot struct {
	ID        string
	Goal      string
	Phase     string // planning, running, finishing, joining, done, failed, stopped
	Autopilot string // why the master was replaced, "" while it is not
	Units     []swarmUnitView
	Children  []swarmChildView
	Pools     []swarmPoolView
}

type swarmUnitView struct {
	ID, Title, Kind, Check string
	Owns, Deps             []string
	Status                 string
	Child                  string // its running (or last) writer
	Tries                  int
}

type swarmChildView struct {
	ID, Kind, State string
	Unit            string // a writer's unit
	Started         time.Time
	Ended           time.Time     // when its reclaim finished; zero while it runs
	Reclaimed       bool          // its copy, programs and budget are given back
	LeaseAge        time.Duration // since its last progress; 0 once it has ended
	Waiting         bool          // its lease is frozen: a lane, a backoff, a question
	Calls           int           // billed model calls
	Drift           string        // the guard's level for a writer (swarmguard.go)
}

type swarmPoolView struct {
	Name         string
	Spent, Total swarmAmount
}

// Swarm phases a client shows.
const (
	swarmPhasePlanning  = "planning"
	swarmPhaseRunning   = "running"
	swarmPhaseFinishing = "finishing"
	swarmPhaseJoining   = "joining" // the requests, the whole check and its repairs (swarmjoin.go)
	swarmPhaseDone      = "done"
	swarmPhaseFailed    = "failed"
	swarmPhaseStopped   = "stopped"
)

// childViews is every child the supervisor has had, oldest first.
func (s *swarmSupervisor) childViews() []swarmChildView {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := make([]swarmChildView, 0, len(s.children))
	for _, c := range s.children {
		v := swarmChildView{ID: c.id, Kind: string(c.kind), State: string(c.state), Started: c.started, Ended: c.ended,
			Reclaimed: c.reclaimed, Waiting: c.waits > 0}
		if !c.state.terminal() {
			v.LeaseAge = now.Sub(c.lease)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.Before(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// snapshot is the run as plain values.
func (r *swarmRun) snapshot() swarmSnapshot {
	children := r.sup.childViews() // the supervisor's lock, then the run's: never both at once
	for i := range children {
		children[i].Drift = r.driftOf(children[i].ID) // the guard's lock, alone
	}
	spent, _ := r.budget.snapshot()

	r.mu.Lock()
	defer r.mu.Unlock()
	snap := swarmSnapshot{Autopilot: r.autopilot, Phase: r.phaseLocked()}
	if r.rec != nil {
		snap.ID, snap.Goal = r.rec.base.ID, r.rec.base.Goal
	}
	for _, u := range r.units {
		snap.Units = append(snap.Units, swarmUnitView{ID: u.ID, Title: u.Title, Kind: u.Kind, Check: u.Check,
			Owns: append([]string(nil), u.Owns...), Deps: append([]string(nil), u.Deps...),
			Status: string(r.status[u.ID]), Child: r.unitChild[u.ID], Tries: r.attempts[u.ID]})
	}
	for _, c := range children {
		c.Unit = r.childUnit[c.ID]
		c.Calls = r.calls[c.ID]
		snap.Children = append(snap.Children, c)
	}
	for p := swarmPool(0); p < swarmPools; p++ {
		snap.Pools = append(snap.Pools, swarmPoolView{Name: p.String(), Spent: spent[p.String()],
			Total: r.budget.total.part(swarmPoolShares[p])})
	}
	return snap
}

// phaseLocked is where the swarm stands. The caller holds r.mu.
func (r *swarmRun) phaseLocked() string {
	switch r.state {
	case swarmStateFinished:
		if r.endCheck != nil && !r.endCheck.Passed {
			return swarmPhaseFailed // ended without a passing whole check (protocol.SwarmPhaseFailed)
		}
		return swarmPhaseDone
	case swarmStateFailed:
		return swarmPhaseFailed
	case swarmStateStopped:
		return swarmPhaseStopped
	}
	switch {
	case r.joining:
		return swarmPhaseJoining
	case len(r.units) == 0:
		return swarmPhasePlanning
	case r.finished && r.countLocked(unitRunning) > 0:
		return swarmPhaseFinishing
	}
	return swarmPhaseRunning
}
