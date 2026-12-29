package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// THE SWARM'S SUPERVISOR (docs/SWARM_DESIGN.md, "Master, readers and the
// rolling join"): Go code that owns every child's life. The master agent
// decides WHAT to do; the supervisor decides whether it may, starts it, watches
// it, and ends it. No model is trusted with a lifecycle.
//
//	spawned → running → done | failed | cancelled | stuck → reclaimed
//
//   - A CHILD IS A GOROUTINE WITH ITS OWN CONTEXT, under the swarm's: esc, a
//     stop, or the master's cancel ends it, and ending the swarm ends them all.
//     Its own recover turns a panic into that child failing, not the daemon
//     (a fatal runtime error cannot be recovered; see SWARM_DESIGN "When
//     things go wrong").
//   - A LEASE says it is still making progress. Every model call, streamed
//     token and tool call renews it. Time spent WAITING -- for a lane, a
//     provider's backoff, a question to the person -- does not count against
//     it: waiting(kind) freezes the lease until its done func is called. A
//     lease that runs out (swarmLeaseTTL without progress, not waiting) stops
//     the child as stuck, and the master is told.
//   - RECLAIM HAPPENS EXACTLY ONCE, whatever ends the child: the functions
//     registered with onReclaim (its copy, its process group, its port, its
//     TMPDIR, its budget grant) run in reverse order under a sync.Once. The
//     leak check in the tests holds every test to "nothing left".
//   - WHAT HAPPENS GOES TO THE MASTER as bounded events (swarmEvent), never
//     raw tool output: at most swarmEventMaxBytes each, at most
//     swarmEventQueueMax waiting, the oldest progress events dropped first and
//     counted.

// swarmChildKind is what a child is.
type swarmChildKind string

const (
	childMaster     swarmChildKind = "master"
	childReader     swarmChildKind = "reader"
	childWriter     swarmChildKind = "writer"
	childIntegrator swarmChildKind = "integrator"
)

// swarmChildState is where a child is in its life.
type swarmChildState string

const (
	stateSpawned   swarmChildState = "spawned"
	stateRunning   swarmChildState = "running"
	stateDone      swarmChildState = "done"
	stateFailed    swarmChildState = "failed"
	stateCancelled swarmChildState = "cancelled"
	stateStuck     swarmChildState = "stuck"
)

// terminal reports whether a child in s has ended.
func (s swarmChildState) terminal() bool {
	switch s {
	case stateDone, stateFailed, stateCancelled, stateStuck:
		return true
	}
	return false
}

const (
	// swarmLeaseTTL is how long a child may go without progress, not waiting.
	swarmLeaseTTL = 3 * time.Minute
	// swarmEventMaxBytes bounds one event's detail.
	swarmEventMaxBytes = 1024
	// swarmEventQueueMax bounds the events waiting for the master.
	swarmEventQueueMax = 256
)

// Why a child ended, when the supervisor ended it.
var (
	errSwarmStuck     = errors.New("no progress within the lease")
	errSwarmCancelled = errors.New("cancelled")
)

// swarmEvent is one thing the master is told.
type swarmEvent struct {
	Kind   string // spawned, done, failed, cancelled, stuck, finding, budget, lane, refused
	Child  string
	Detail string
	At     time.Time
}

// progress reports whether an event only says something is still going on,
// and so may be dropped first when the queue is full.
func (e swarmEvent) progress() bool { return e.Kind == "finding" || e.Kind == "lane" }

// swarmChild is one child, as the supervisor keeps it.
type swarmChild struct {
	id      string
	kind    swarmChildKind
	state   swarmChildState
	err     error
	started time.Time
	ended   time.Time

	cancel context.CancelCauseFunc
	// reclaimed is set when its reclaim BEGINS, beside its state rather than
	// in place of it: a child keeps how it ended (done, failed, stuck,
	// cancelled) for the board, and a resource registered from then on is
	// released at once instead of joining a list that has already run.
	reclaimed bool
	lease     time.Time // last progress
	waits     int       // waits open: while > 0 the lease is frozen
	reclaim   []func()
	once      sync.Once
	exited    chan struct{}
}

// swarmSupervisor owns a swarm's children.
type swarmSupervisor struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	now    func() time.Time // a clock the tests can move
	ttl    time.Duration

	mu       sync.Mutex
	children map[string]*swarmChild
	order    []string
	events   []swarmEvent
	dropped  int
	notify   chan struct{} // a signal that events arrived; never blocks
	wg       sync.WaitGroup

	// onEvent, when set, sees every event as it is emitted, before the master
	// does: the run keeps its units' status by it (swarmRun.observe), so the
	// status is right whether or not anyone is waiting.
	onEvent func(swarmEvent)
}

// newSwarmSupervisor starts a supervisor whose children live under parent.
func newSwarmSupervisor(parent context.Context) *swarmSupervisor {
	ctx, cancel := context.WithCancelCause(parent)
	return &swarmSupervisor{ctx: ctx, cancel: cancel, now: time.Now, ttl: swarmLeaseTTL,
		children: map[string]*swarmChild{}, notify: make(chan struct{}, 1)}
}

// spawn starts run as child id, at its kind's lane priority (kindPriority).
// reclaim functions may be registered before (here, as initial) or while it
// runs (onReclaim); they run once, after run returns, newest first. An id
// already in use is refused.
func (s *swarmSupervisor) spawn(id string, kind swarmChildKind, run func(ctx context.Context) error, initial ...func()) error {
	return s.spawnAt(id, kind, kindPriority(kind), run, initial...)
}

// kindPriority is the lane priority a child of kind waits at
// (swarmlanes.go): the join first, then the master (every child waits on its
// decisions), then writers, then readers' own reviews. A writer on the
// critical path is started at laneCriticalPath instead (swarmRun.spawnWriter),
// and a reader answering a question is raised while it answers.
func kindPriority(kind swarmChildKind) lanePriority {
	switch kind {
	case childIntegrator:
		return laneJoin
	case childMaster:
		return laneCriticalPath
	case childReader:
		return laneReaderReview
	}
	return laneOtherWriters
}

// childWaits is a child's wait observer: a lane, a provider's backoff or a
// question freezes its lease (swarmlanes.go withSwarmWaits).
type childWaits struct {
	s  *swarmSupervisor
	id string
}

func (w childWaits) waiting(string) (done func()) { return w.s.waiting(w.id) }

// spawnAt is spawn at a given lane priority.
func (s *swarmSupervisor) spawnAt(id string, kind swarmChildKind, prio lanePriority, run func(ctx context.Context) error, initial ...func()) error {
	s.mu.Lock()
	if _, ok := s.children[id]; ok {
		s.mu.Unlock()
		return fmt.Errorf("a child named %s already exists", id)
	}
	if err := context.Cause(s.ctx); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("the swarm has ended: %w", err)
	}
	ctx, cancel := context.WithCancelCause(s.ctx)
	// Its waits freeze its lease, and it waits for lanes at its priority.
	ctx = withLanePriority(withSwarmWaits(ctx, childWaits{s, id}), prio)
	// RUNNING FROM THE MOMENT IT IS SPAWNED: a child its goroutine has not
	// reached yet is already under its lease, and counted as live.
	c := &swarmChild{id: id, kind: kind, state: stateRunning, started: s.now(), lease: s.now(), cancel: cancel,
		reclaim: append([]func(){}, initial...), exited: make(chan struct{})}
	s.children[id] = c
	s.order = append(s.order, id)
	s.mu.Unlock()
	s.emit(swarmEvent{Kind: "spawned", Child: id, Detail: string(kind)})

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(c.exited)
		err := s.guard(id, func() error { return run(ctx) })
		s.finish(c, ctx, err)
	}()
	return nil
}

// guard runs f, turning a panic into an error: one child's crash is that
// child's failure, never the swarm's.
func (s *swarmSupervisor) guard(id string, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("child %s crashed: %v\n%s", id, r, truncateForClient(string(debug.Stack()), 2000))
		}
	}()
	return f()
}

// finish records how c ended, reclaims it, and tells the master.
func (s *swarmSupervisor) finish(c *swarmChild, ctx context.Context, err error) {
	state := stateDone
	cause := context.Cause(ctx)
	switch {
	case errors.Is(cause, errSwarmStuck):
		state, err = stateStuck, errSwarmStuck
	case errors.Is(cause, errSwarmDrift) && err != nil:
		// the guard stopped it (swarmguard.go): its reason is what the
		// master hears, even when the writer's own end -- its stuck rule
		// at the same segment boundary -- came back first
		state, err = stateCancelled, cause
	case cause != nil && (err == nil || errors.Is(err, context.Canceled) || errors.Is(err, cause)):
		state, err = stateCancelled, cause
	case err != nil:
		state = stateFailed
	}
	s.setState(c, state, err)
	s.reclaimChild(c)
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	s.emit(swarmEvent{Kind: string(state), Child: c.id, Detail: detail})
}

// reclaimChild runs c's reclaim functions, newest first, exactly once.
func (s *swarmSupervisor) reclaimChild(c *swarmChild) {
	c.once.Do(func() {
		s.mu.Lock()
		fns := c.reclaim
		c.reclaim = nil
		c.reclaimed = true
		s.mu.Unlock()
		for i := len(fns) - 1; i >= 0; i-- {
			func() {
				defer func() { _ = recover() }() // one failing release must not stop the others
				fns[i]()
			}()
		}
		s.mu.Lock()
		c.ended = s.now()
		s.mu.Unlock()
	})
}

// onReclaim registers fn to run when child id is reclaimed. If it already
// was, fn runs now: a resource taken late is never left behind.
func (s *swarmSupervisor) onReclaim(id string, fn func()) {
	s.mu.Lock()
	c, ok := s.children[id]
	if ok && !c.reclaimed {
		c.reclaim = append(c.reclaim, fn)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	fn()
}

func (s *swarmSupervisor) setState(c *swarmChild, st swarmChildState, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.state, c.err = st, err
}

// renew records progress by child id.
func (s *swarmSupervisor) renew(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.children[id]; ok {
		c.lease = s.now()
	}
}

// waiting freezes child id's lease until done is called: a lane, a backoff
// or a question is not a lack of progress. done is safe to call twice.
func (s *swarmSupervisor) waiting(id string) (done func()) {
	s.mu.Lock()
	c, ok := s.children[id]
	if ok {
		c.waits++
	}
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if ok && c.waits > 0 {
				c.waits--
				c.lease = s.now() // the wait is over: the lease starts again from here
			}
		})
	}
}

// checkLeases stops, as stuck, every running child whose lease ran out while
// it was not waiting, and returns their ids. The swarm calls it on a ticker.
func (s *swarmSupervisor) checkLeases() []string {
	now := s.now()
	var stuck []*swarmChild
	s.mu.Lock()
	for _, id := range s.order {
		c := s.children[id]
		if c.state == stateRunning && c.waits == 0 && now.Sub(c.lease) > s.ttl {
			stuck = append(stuck, c)
		}
	}
	s.mu.Unlock()
	ids := make([]string, 0, len(stuck))
	for _, c := range stuck {
		c.cancel(errSwarmStuck)
		ids = append(ids, c.id)
	}
	return ids
}

// stop cancels child id; it is reclaimed when its run returns.
func (s *swarmSupervisor) stop(id string) error { return s.stopWith(id, errSwarmCancelled) }

// stopWith stops child id and records cause as why it ended (its budget is
// spent, say). A child already stopping keeps the first cause.
func (s *swarmSupervisor) stopWith(id string, cause error) error {
	s.mu.Lock()
	c, ok := s.children[id]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("no child named %s", id)
	}
	c.cancel(cause)
	return nil
}

// shutdown ends every child and waits for all of them to be reclaimed.
func (s *swarmSupervisor) shutdown(cause error) {
	if cause == nil {
		cause = errSwarmCancelled
	}
	s.cancel(cause)
	s.wg.Wait()
}

// wait returns once child id has exited and been reclaimed.
func (s *swarmSupervisor) wait(id string) {
	s.mu.Lock()
	c, ok := s.children[id]
	s.mu.Unlock()
	if ok {
		<-c.exited
	}
}

// state is child id's state, and how it ended.
func (s *swarmSupervisor) state(id string) (swarmChildState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.children[id]
	if !ok {
		return "", fmt.Errorf("no child named %s", id)
	}
	return c.state, c.err
}

// live counts the children of kind that have not ended.
func (s *swarmSupervisor) live(kind swarmChildKind) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.children {
		if c.kind == kind && !c.state.terminal() {
			n++
		}
	}
	return n
}

// emit queues an event for the master.
func (s *swarmSupervisor) emit(e swarmEvent) {
	e.Detail = truncateForClient(e.Detail, swarmEventMaxBytes)
	if e.At.IsZero() {
		e.At = s.now()
	}
	if s.onEvent != nil {
		s.onEvent(e)
	}
	s.mu.Lock()
	if len(s.events) >= swarmEventQueueMax {
		drop := 0 // the oldest progress event, else the oldest of all
		for i, old := range s.events {
			if old.progress() {
				drop = i
				break
			}
		}
		s.events = append(s.events[:drop], s.events[drop+1:]...)
		s.dropped++
	}
	s.events = append(s.events, e)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// nextEvents waits until there is at least one event, or ctx ends, and
// returns every event waiting and how many were dropped since the last call.
func (s *swarmSupervisor) nextEvents(ctx context.Context) ([]swarmEvent, int, error) {
	for {
		s.mu.Lock()
		if len(s.events) > 0 {
			evs, dropped := s.events, s.dropped
			s.events, s.dropped = nil, 0
			s.mu.Unlock()
			return evs, dropped, nil
		}
		s.mu.Unlock()
		select {
		case <-s.notify:
		case <-ctx.Done():
			return nil, 0, context.Cause(ctx)
		}
	}
}

// ---------------------------------------------------------------------------
// The units the master asks for, checked before anything runs.
// ---------------------------------------------------------------------------

// swarmMaxUnits is the most units a swarm may have.
const swarmMaxUnits = 12

// swarmUnit is one unit of work, as the master plans it (SWARM_DESIGN §1).
type swarmUnit struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Goal       string   `json:"goal"`
	Kind       string   `json:"kind"` // contract, edit, research, race
	Owns       []string `json:"owns"`
	Reads      []string `json:"reads,omitempty"`
	Deps       []string `json:"deps,omitempty"`
	Check      string   `json:"check,omitempty"`
	Hypotheses []string `json:"hypotheses,omitempty"`
	// Integrator marks the unit the join starts for a conflict, over the
	// integration copy (S5). Never the master's: validateUnits refuses it.
	Integrator bool `json:"integrator,omitempty"`
}

// cleanOwned is p as an owned path: project-relative, slash-separated, with
// no "." or ".." parts; "" when it is not one.
func cleanOwned(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || strings.HasPrefix(p, "/") || (len(p) > 1 && p[1] == ':') {
		return ""
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return ""
	}
	return strings.TrimSuffix(c, "/")
}

// ownsOverlap reports whether owned paths a and b are the same, or one is a
// folder holding the other.
func ownsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(b, a+"/") || strings.HasPrefix(a, b+"/")
}

// Bounds on one unit's text. A unit goes to its writer, onto the master's
// board and into the swarm's ledger, so what the master writes into it cannot
// grow any of them without limit.
const (
	swarmUnitIDRunes    = 32
	swarmUnitTitleRunes = 200
	swarmUnitGoalRunes  = 4000
	swarmUnitCheckRunes = 500
	swarmUnitPathRunes  = 300
	swarmUnitMaxPaths   = 50
	swarmUnitMaxHyps    = 5
	swarmUnitHypRunes   = 500
)

// unitTooLarge says how u is over a bound, or "".
func unitTooLarge(u swarmUnit) string {
	runes := func(s string) int { return utf8.RuneCountInString(s) }
	switch {
	case runes(u.ID) > swarmUnitIDRunes:
		return fmt.Sprintf("has an id longer than %d characters", swarmUnitIDRunes)
	case runes(u.Title) > swarmUnitTitleRunes:
		return fmt.Sprintf("has a title longer than %d characters", swarmUnitTitleRunes)
	case runes(u.Goal) > swarmUnitGoalRunes:
		return fmt.Sprintf("has a goal longer than %d characters", swarmUnitGoalRunes)
	case runes(u.Check) > swarmUnitCheckRunes:
		return fmt.Sprintf("has a check longer than %d characters", swarmUnitCheckRunes)
	case len(u.Owns) > swarmUnitMaxPaths || len(u.Reads) > swarmUnitMaxPaths:
		return fmt.Sprintf("names more than %d paths to own or read", swarmUnitMaxPaths)
	case len(u.Deps) > swarmMaxUnits:
		return fmt.Sprintf("has more than %d dependencies", swarmMaxUnits)
	case len(u.Hypotheses) > swarmUnitMaxHyps:
		return fmt.Sprintf("has more than %d hypotheses", swarmUnitMaxHyps)
	}
	for _, p := range append(append([]string{}, u.Owns...), u.Reads...) {
		if runes(p) > swarmUnitPathRunes {
			return fmt.Sprintf("names a path longer than %d characters", swarmUnitPathRunes)
		}
	}
	for _, h := range u.Hypotheses {
		if runes(h) > swarmUnitHypRunes {
			return fmt.Sprintf("has a hypothesis longer than %d characters", swarmUnitHypRunes)
		}
	}
	return ""
}

// validateUnits checks adding units to the plan already accepted: every
// reason it may not, at once, so the master can fix them in one go.
func validateUnits(accepted, adding []swarmUnit) error {
	var why []string
	ids := map[string]bool{}
	for _, u := range accepted {
		ids[u.ID] = true
	}
	if len(accepted)+len(adding) > swarmMaxUnits {
		why = append(why, fmt.Sprintf("a swarm has at most %d units; this would make %d", swarmMaxUnits, len(accepted)+len(adding)))
	}
	type owner struct{ unit, path string }
	var owned []owner
	for _, u := range accepted {
		for _, p := range u.Owns {
			owned = append(owned, owner{u.ID, cleanOwned(p)})
		}
	}
	for _, u := range adding {
		switch {
		case strings.TrimSpace(u.ID) == "":
			why = append(why, "a unit has no id")
			continue
		case ids[u.ID]:
			why = append(why, fmt.Sprintf("unit id %s is used twice", u.ID))
		}
		ids[u.ID] = true
		if u.Integrator {
			why = append(why, fmt.Sprintf("unit %s is marked integrator; the join starts the integrator, not a plan", u.ID))
		}
		if big := unitTooLarge(u); big != "" {
			why = append(why, fmt.Sprintf("unit %s %s", truncateRunes(u.ID, swarmUnitIDRunes), big))
		}
		switch u.Kind {
		case "contract", "edit", "race":
			if strings.TrimSpace(u.Check) == "" {
				why = append(why, fmt.Sprintf("unit %s changes files and has no check", u.ID))
			}
			if len(u.Owns) == 0 {
				why = append(why, fmt.Sprintf("unit %s changes files and owns none", u.ID))
			}
		case "research":
			if len(u.Owns) > 0 {
				why = append(why, fmt.Sprintf("unit %s is research and may own no files", u.ID))
			}
		default:
			why = append(why, fmt.Sprintf("unit %s has kind %q; it must be contract, edit, research or race", u.ID, u.Kind))
		}
		if n := distinctCount(u.Hypotheses); u.Kind == "race" && n < 2 {
			why = append(why, fmt.Sprintf("race unit %s needs at least two different hypotheses", u.ID))
		} else if u.Kind == "race" && n > swarmRaceMaxAttempts {
			why = append(why, fmt.Sprintf("race unit %s has %d hypotheses; a race runs at most %d attempts", u.ID, n, swarmRaceMaxAttempts))
		}
		for _, p := range u.Owns {
			c := cleanOwned(p)
			if c == "" {
				why = append(why, fmt.Sprintf("unit %s owns %q, which is not a path inside the project", u.ID, p))
				continue
			}
			for _, o := range owned {
				if o.path != "" && ownsOverlap(o.path, c) {
					who := "unit " + o.unit
					if o.unit == u.ID {
						who = "itself"
					}
					why = append(why, fmt.Sprintf("unit %s owns %s, which overlaps %s owned by %s", u.ID, c, o.path, who))
				}
			}
			owned = append(owned, owner{u.ID, c})
		}
	}
	all := append(append([]swarmUnit{}, accepted...), adding...)
	for _, u := range adding {
		for _, d := range u.Deps {
			if !ids[d] {
				why = append(why, fmt.Sprintf("unit %s depends on %s, which does not exist", u.ID, d))
			}
		}
	}
	if cycle := depCycle(all); cycle != "" {
		why = append(why, "the dependencies form a cycle: "+cycle)
	}
	if len(why) == 0 {
		return nil
	}
	return errors.New(strings.Join(why, "; "))
}

// distinctCount counts the different non-empty strings in xs, case and
// spacing aside.
func distinctCount(xs []string) int {
	seen := map[string]bool{}
	for _, x := range xs {
		if k := strings.Join(strings.Fields(strings.ToLower(x)), " "); k != "" {
			seen[k] = true
		}
	}
	return len(seen)
}

// depCycle is one dependency cycle among units, as "a → b → a", or "".
func depCycle(units []swarmUnit) string {
	deps := map[string][]string{}
	var ids []string
	for _, u := range units {
		deps[u.ID] = u.Deps
		ids = append(ids, u.ID)
	}
	sort.Strings(ids)
	const white, grey, black = 0, 1, 2
	color := map[string]int{}
	var stack []string
	var found string
	var visit func(string) bool
	visit = func(id string) bool {
		color[id] = grey
		stack = append(stack, id)
		for _, d := range deps[id] {
			if _, known := deps[d]; !known {
				continue
			}
			switch color[d] {
			case grey:
				i := len(stack) - 1
				for i > 0 && stack[i] != d {
					i--
				}
				found = strings.Join(append(append([]string{}, stack[i:]...), d), " → ")
				return true
			case white:
				if visit(d) {
					return true
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = black
		return false
	}
	for _, id := range ids {
		if color[id] == white && visit(id) {
			return found
		}
	}
	return ""
}

// criticalPath is how many units, at most, stand in a chain that ends at
// each unit not yet done, counting the unit itself: the lanes serve the
// longest chains first. Units in done are counted as finished (length 0).
func criticalPath(units []swarmUnit, done map[string]bool) map[string]int {
	deps := map[string][]string{}
	for _, u := range units {
		deps[u.ID] = u.Deps
	}
	// dependents: how long the chain is that waits on each unit.
	dependents := map[string][]string{}
	for _, u := range units {
		for _, d := range u.Deps {
			dependents[d] = append(dependents[d], u.ID)
		}
	}
	memo := map[string]int{}
	var depth func(string, map[string]bool) int
	depth = func(id string, onPath map[string]bool) int {
		if v, ok := memo[id]; ok {
			return v
		}
		if onPath[id] { // a cycle: validateUnits refuses these, so only guard
			return 0
		}
		onPath[id] = true
		best := 0
		for _, next := range dependents[id] {
			best = max(best, depth(next, onPath))
		}
		delete(onPath, id)
		v := best
		if !done[id] {
			v++
		}
		memo[id] = v
		return v
	}
	out := map[string]int{}
	for _, u := range units {
		if !done[u.ID] {
			out[u.ID] = depth(u.ID, map[string]bool{})
		}
	}
	return out
}
