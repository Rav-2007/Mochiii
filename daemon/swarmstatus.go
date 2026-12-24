package main

import (
	"sync"
	"sync/atomic"
	"time"

	"mochiii/protocol"
)

// A SWARM'S STATUS ON THE WIRE (S6). The terminal draws its board from
// protocol.SwarmStatus, sent whenever the swarm changes (swarmStart.OnChange)
// and every swarmStatusTick besides, so the times on the board move while
// nothing else does.
//
//   - One goroutine sends. OnChange is called from whichever goroutine made
//     the change, and two may overlap; each only kicks the sender, which
//     takes one snapshot and writes it. A burst of changes is one status.
//   - It writes through the swarm's bus (swarmbus.go), so while a question is
//     open the status is held -- only the latest of each swarm (heldKey).
//   - A child's time is kept when it ends: the snapshot says when a child
//     started but not when it stopped, and the end card's timeline needs both.
//   - The last status goes out before the turn's Done, so the terminal's end
//     card is drawn from the swarm as it ended.

// swarmStatusTick is a var so a test can make the status come often.
var swarmStatusTick = 2 * time.Second

type swarmStatusSender struct {
	bus   *swarmConn
	q     *swarmQuestions
	total swarmAmount
	start time.Time
	now   func() time.Time

	run  atomic.Pointer[swarmRun]
	card atomic.Bool // the plan card is open: the phase the person sees is "waiting"

	kick chan struct{}
	stop chan struct{}
	done chan struct{}

	mu   sync.Mutex
	secs map[string]int // each child's time, as last seen while it ran
}

func newSwarmStatusSender(bus *swarmConn, q *swarmQuestions, total swarmAmount, start time.Time) *swarmStatusSender {
	return &swarmStatusSender{bus: bus, q: q, total: total, start: start, now: time.Now,
		kick: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), secs: map[string]int{}}
}

// begin starts the sender.
func (p *swarmStatusSender) begin(tick time.Duration) {
	go p.loop(tick)
}

// onRun is swarmStart.OnRun.
func (p *swarmStatusSender) onRun(r *swarmRun) {
	p.run.Store(r)
	p.changed()
}

// changed is swarmStart.OnChange: it never blocks and never writes.
func (p *swarmStatusSender) changed() {
	select {
	case p.kick <- struct{}{}:
	default: // a status is already due
	}
}

// cardOpen says the plan card is up, or no longer.
func (p *swarmStatusSender) cardOpen(open bool) {
	p.card.Store(open)
	p.changed()
}

// end sends the last status and stops the sender. Called once, before the
// turn's Done.
func (p *swarmStatusSender) end() {
	close(p.stop)
	<-p.done
}

func (p *swarmStatusSender) loop(tick time.Duration) {
	defer close(p.done)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			p.send()
			return
		case <-p.kick:
		case <-t.C:
		}
		p.send()
	}
}

// send writes the swarm as it stands. Nothing before the run exists.
func (p *swarmStatusSender) send() {
	r := p.run.Load()
	if r == nil {
		return
	}
	snap := r.snapshot()
	st := p.status(snap)
	live := 0
	for _, c := range snap.Children {
		if !swarmChildState(c.State).terminal() {
			live++
		}
	}
	p.bus.setLive(live)
	// A failed write has cancelled the turn already (turnwriter.go).
	resp := protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion}
	resp.SwarmStatus = &st
	_ = p.bus.send(resp)
}

// status is snap in the protocol's words.
func (p *swarmStatusSender) status(snap swarmSnapshot) protocol.SwarmStatus {
	now := p.now()
	st := protocol.SwarmStatus{
		ID: snap.ID, Goal: snap.Goal, Phase: snap.Phase, Autopilot: snap.Autopilot,
		Seconds: int(now.Sub(p.start).Seconds()),
		Budget:  wireAmount(p.total),
		Waiting: p.q.waiting(),
	}
	if p.card.Load() && !swarmPhaseEnded(snap.Phase) {
		st.Phase = protocol.SwarmPhaseWaiting
	}
	var spent swarmAmount
	for _, pool := range snap.Pools {
		spent = spent.add(pool.Spent)
	}
	st.Spent = wireAmount(spent)
	for _, u := range snap.Units {
		st.Units = append(st.Units, protocol.SwarmUnit{ID: u.ID, Title: u.Title, Owns: u.Owns, Deps: u.Deps,
			Check: u.Check, Status: u.Status, Child: u.Child, Attempts: u.Tries})
	}
	failedBy := map[string]bool{} // writers whose unit failed
	for _, u := range snap.Units {
		if u.Status == string(unitFailed) && u.Child != "" {
			failedBy[u.Child] = true
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range snap.Children {
		ended := swarmChildState(c.State).terminal()
		if !ended && !c.Started.IsZero() {
			p.secs[c.ID] = max(int(now.Sub(c.Started).Seconds()), 0)
		}
		child := protocol.SwarmChild{ID: c.ID, Kind: c.Kind, State: wireChildState(c.State, failedBy[c.ID]), Unit: c.Unit,
			Seconds: p.secs[c.ID], Calls: c.Calls}
		if !c.Started.IsZero() {
			child.StartedAt = max(int(c.Started.Sub(p.start).Seconds()), 0)
		}
		if !ended && !c.Waiting {
			child.Idle = int(c.LeaseAge.Seconds())
		}
		st.Children = append(st.Children, child)
	}
	return st
}

// wireAmount is a budget amount as the protocol carries it.
func wireAmount(a swarmAmount) protocol.SwarmAmount {
	return protocol.SwarmAmount{USD: a.USD, Calls: a.Calls, Tokens: int(a.Tokens)}
}

// wireChildState is a child's state in the protocol's words. An ended child
// is "reclaimed" once its resources are given back, which hides how it ended
// (swarmsupervisor.go reclaimChild): until the snapshot keeps that, a writer
// whose unit failed is shown failed and every other ended child done.
func wireChildState(s string, unitFailed bool) string {
	if swarmChildState(s) != stateReclaimed {
		return s
	}
	if unitFailed {
		return protocol.SwarmChildFailed
	}
	return protocol.SwarmChildDone
}

// swarmPhaseEnded reports whether a swarm in phase has ended.
func swarmPhaseEnded(phase string) bool {
	switch phase {
	case swarmPhaseDone, swarmPhaseFailed, swarmPhaseStopped:
		return true
	}
	return false
}
