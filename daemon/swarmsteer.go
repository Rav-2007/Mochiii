package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"mochiii/protocol"
)

// STEERING A RUNNING SWARM (S7; docs/SWARM_DESIGN.md, "Steering").
//
// /swarm tell w2 <text>, /swarm stop w2 (or all) and /swarm restart w2 come
// on a second connection: the first is busy carrying the swarm. The daemon
// finds the swarm in its list of the ones running, by workspace, as it finds
// a running long task. The second connection passed the same peer check as
// every connection.
//
// Each acts on ONE worker (or, for stop all, on the workers -- never the
// master), and the master is told what the person did.

// runningSwarm is a swarm a steering request can reach.
type runningSwarm struct {
	run     *swarmRun
	workers *swarmWorkers // nil: its workers take no notes (tests' fakes)
}

var runningSwarms = struct {
	mu     sync.Mutex
	byRoot map[string]runningSwarm
}{byRoot: map[string]runningSwarm{}}

// registerRunningSwarm makes r reachable by steering, until the returned
// function is called.
func registerRunningSwarm(root string, r *swarmRun, w *swarmWorkers) func() {
	runningSwarms.mu.Lock()
	runningSwarms.byRoot[root] = runningSwarm{run: r, workers: w}
	runningSwarms.mu.Unlock()
	return func() {
		runningSwarms.mu.Lock()
		if runningSwarms.byRoot[root].run == r {
			delete(runningSwarms.byRoot, root)
		}
		runningSwarms.mu.Unlock()
	}
}

func runningSwarmIn(root string) (runningSwarm, bool) {
	runningSwarms.mu.Lock()
	defer runningSwarms.mu.Unlock()
	rs, ok := runningSwarms.byRoot[root]
	return rs, ok
}

// isSwarmSteer reports whether action steers a running swarm.
func isSwarmSteer(action string) bool {
	switch action {
	case protocol.SwarmActionTell, protocol.SwarmActionStop, protocol.SwarmActionRestart:
		return true
	}
	return false
}

// swarmRestartWait is how long a restart waits for the worker it stopped to
// have ended before it starts the unit again.
var swarmRestartWait = 30 * time.Second

// steerSwarm acts on the swarm running in this workspace, and says what it
// did.
func (s *Server) steerSwarm(req protocol.PromptRequest) (string, error) {
	root, err := s.realWorkspaceRoot()
	if err != nil {
		return "", err
	}
	rs, ok := runningSwarmIn(root)
	if !ok {
		return "", errors.New("no swarm is running in this workspace")
	}
	r, child := rs.run, strings.ToLower(strings.TrimSpace(req.SwarmChild))
	if r.off.steering {
		return "", errors.New(extraOff("steering a running swarm", "steering"))
	}
	if req.SwarmAction == protocol.SwarmActionStop && child == protocol.SwarmChildAll {
		return r.stopAllWorkers(), nil
	}
	kind, unit, err := r.workerOf(child)
	if err != nil {
		return "", err
	}
	switch req.SwarmAction {
	case protocol.SwarmActionTell:
		text := strings.TrimSpace(req.SwarmText)
		switch {
		case text == "":
			return "", errors.New("say what to tell it: /swarm tell " + child + " <text>")
		case rs.workers == nil:
			return "", errors.New("this swarm's workers take no notes")
		}
		if err := rs.workers.tellFromPerson(child, truncateForClient(text, swarmEventMaxBytes)); err != nil {
			return "", err
		}
		r.note("the person told " + child + ": " + text)
		r.sup.emit(swarmEvent{Kind: "steer", Child: child, Detail: "the person told it: " + truncateForClient(text, 300)})
		return child + " reads this at its next segment.", nil
	case protocol.SwarmActionStop:
		if err := r.sup.stop(child); err != nil {
			return "", err
		}
		r.note("the person stopped " + child)
		r.sup.emit(swarmEvent{Kind: "steer", Child: child, Detail: "the person stopped it"})
		if unit != "" {
			return fmt.Sprintf("%s is stopping; units that depend on %s wait. /swarm restart %s runs it again.", child, unit, child), nil
		}
		return child + " is stopping.", nil
	case protocol.SwarmActionRestart:
		if kind != childWriter {
			return "", fmt.Errorf("%s is not a writer: only a writer's unit is started again", child)
		}
		return r.restartWorker(child, unit)
	}
	return "", fmt.Errorf("unknown swarm action %q", req.SwarmAction)
}

// workerOf is the kind of child id names and the unit it works, or why it
// cannot be steered.
func (r *swarmRun) workerOf(id string) (swarmChildKind, string, error) {
	if id == "" || id == protocol.SwarmKindMaster {
		return "", "", errors.New("name a worker (w2, r1): the master is not steered")
	}
	kind, ok := r.sup.kindOf(id)
	if !ok {
		return "", "", fmt.Errorf("this swarm has no worker %s", id)
	}
	if kind == childMaster {
		return "", "", errors.New("the master is not steered")
	}
	r.mu.Lock()
	unit := r.childUnit[id]
	r.mu.Unlock()
	return kind, unit, nil
}

// stopAllWorkers stops every worker still running, never the master.
func (r *swarmRun) stopAllWorkers() string {
	var stopped []string
	for _, id := range r.sup.liveIDs() {
		if kind, ok := r.sup.kindOf(id); ok && kind != childMaster && r.sup.stop(id) == nil {
			stopped = append(stopped, id)
		}
	}
	if len(stopped) == 0 {
		return "No worker is running."
	}
	r.note("the person stopped every worker: " + strings.Join(stopped, ", "))
	r.sup.emit(swarmEvent{Kind: "steer", Child: "master", Detail: "the person stopped every worker: " + strings.Join(stopped, ", ")})
	return "Stopping " + strings.Join(stopped, ", ") + "."
}

// restartWorker stops writer id, waits for it to have ended, and starts its
// unit again in a fresh copy from the integration copy as it stands.
func (r *swarmRun) restartWorker(id, unit string) (string, error) {
	if unit == "" {
		return "", fmt.Errorf("%s works no unit", id)
	}
	if st, _ := r.sup.state(id); !st.terminal() { // its second value is how it ended
		if err := r.sup.stop(id); err != nil {
			return "", err
		}
	}
	deadline := time.Now().Add(swarmRestartWait)
	for {
		if st, _ := r.sup.state(id); st.terminal() && r.unitSettled(unit) {
			break
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%s has not stopped yet; try the restart again in a moment", id)
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.sup.emit(swarmEvent{Kind: "steer", Child: id, Detail: "the person restarted unit " + unit})
	started, err := r.retry(unit, "the person restarted this unit: start again from the merged code as it stands")
	if err != nil {
		r.mu.Lock()
		now, st := r.unitChild[unit], r.status[unit]
		r.mu.Unlock()
		if st == unitRunning && now != id { // the master retried it first
			return fmt.Sprintf("restarted: %s is already working unit %s, started by the master", now, unit), nil
		}
		return "", fmt.Errorf("unit %s could not start again: %v", unit, err)
	}
	return "restarted: " + started, nil
}

// unitSettled reports whether unit's last writer has been counted as ended.
func (r *swarmRun) unitSettled(unit string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status[unit] != unitRunning
}

// kindOf is the kind of child id, if the supervisor has one by that name.
func (s *swarmSupervisor) kindOf(id string) (swarmChildKind, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.children[id]
	if !ok {
		return "", false
	}
	return c.kind, true
}

// liveIDs are the children that have not ended, in the order they started.
func (s *swarmSupervisor) liveIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, id := range s.order {
		if c := s.children[id]; c != nil && !c.state.terminal() {
			ids = append(ids, id)
		}
	}
	return ids
}
