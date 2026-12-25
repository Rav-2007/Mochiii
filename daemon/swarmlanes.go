package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"
)

// LANES: WHAT A SWARM'S WORKERS SHARE (docs/SWARM_DESIGN.md, "Lanes").
//
// A swarm runs several workers at once, each in its own copy of the project,
// and three things they use are not theirs alone:
//
//   - THE PROVIDER. One key, one rate limit. Four workers each waiting out a
//     429 on their own still send four requests into the same full minute.
//     So the swarm counts the model calls it has in flight, per provider, and
//     cuts that count when the provider says no: halved by a rate limit (at
//     most once in laneCutSpacing, so one storm is one cut), down to one when
//     laneTripFailures calls give up on the provider within laneTripWindow
//     (the breaker), and one added back after laneQuietToRaise without
//     either, as TCP shares a link. A model on this machine gets one call at
//     a time: two calls only share its one GPU.
//   - THE MACHINE. Builds and test runs take cores and memory, and on the
//     owner's laptop (16 threads, 15 GB) eight test shards at once were too
//     many where four were not. So at most machineLaneSize heavy commands run
//     at once, and one more waits while memory is short or the load is high
//     (machineBusy), for up to laneBusyWait: then it runs anyway, because slow
//     is better than stuck.
//   - THE SYSTEM. A command that runs in the real project, not a worker's
//     copy (an installer, git), runs one at a time across the swarm: two
//     installers in one environment, or two gits on one index, break each
//     other.
//
// WHO GOES FIRST. A waiting call is served by its priority (withLanePriority),
// then by arrival: the join before the critical path before the other
// writers before a reader's review. A review that has waited laneAging moves
// up one level, so it cannot wait for ever, but never past the writers. A call
// already in flight is never stopped for a higher one. A call that says
// nothing is "other writers", so every caller written before priorities
// behaves as it did.
//
// WHO IS TOLD. Every wait is reported to the context's observer (withSwarmWaits),
// so the supervisor's lease does not count it as a worker being stuck; every
// change of a provider lane's width is reported to the swarm's onEvent.
//
// The lanes travel in the context (withSwarmLanes). A call outside a swarm,
// which is every ordinary turn and every long task, finds none and is
// unchanged: every method of a nil *swarmLanes lets its call through at once.

// The provider lane's pace.
const (
	laneCutSpacing   = 30 * time.Second // a rate limit halves the lane at most this often
	laneQuietToRaise = time.Minute      // the lane grows by one after this long without trouble
	laneTripFailures = 3                // this many give-ups on the provider...
	laneTripWindow   = 2 * time.Minute  // ...within this long trip the lane to one
	// laneRecheck is how often a call waiting for the provider looks again,
	// so a lane that may grow does not wait for a long call to end first.
	laneRecheck = 5 * time.Second
)

// The machine lane's limits.
const (
	laneMinFreeMemory int64 = 1 << 30 // less available memory than this is busy
	laneBusyLoad            = 1.5     // and so is a 1-minute load above this per CPU
	laneBusyWait            = time.Minute
	laneBusyPoll            = 2 * time.Second
)

// laneAging is how long a waiting call waits before it moves up one level.
const laneAging = time.Minute

// lanePriority orders the calls waiting for a lane; lower goes first.
type lanePriority int

const (
	laneJoin         lanePriority = iota // the join and the integrator
	laneCriticalPath                     // writers on the longest remaining chain of units
	laneOtherWriters                     // every other writer, and any call that says nothing
	laneReaderReview                     // a reader's review of a merged diff
)

type lanePriorityKey struct{}

// withLanePriority returns ctx whose lane waits are served at priority p.
func withLanePriority(ctx context.Context, p lanePriority) context.Context {
	return context.WithValue(ctx, lanePriorityKey{}, p)
}

// lanePriorityFrom is ctx's priority: laneOtherWriters when it sets none.
func lanePriorityFrom(ctx context.Context) lanePriority {
	if p, ok := ctx.Value(lanePriorityKey{}).(lanePriority); ok {
		return p
	}
	return laneOtherWriters
}

// agedPriority is a waiter's priority after waiting waited: one level up once
// it has waited laneAging, but never past laneOtherWriters.
func agedPriority(p lanePriority, waited time.Duration) lanePriority {
	if waited >= laneAging && p > laneOtherWriters {
		return p - 1
	}
	return p
}

// What a call waits for, as the observer is told.
const (
	waitLaneProvider    = "lane-provider"
	waitLaneMachine     = "lane-machine"
	waitLaneSystem      = "lane-system"
	waitProviderBackoff = "provider-backoff"
)

// swarmWaits is told when a call starts waiting for something shared -- a
// lane, or a provider's backoff -- and, through done, when it stops.
type swarmWaits interface {
	waiting(kind string) (done func())
}

type swarmWaitsKey struct{}

// withSwarmWaits returns ctx whose waits are reported to w.
func withSwarmWaits(ctx context.Context, w swarmWaits) context.Context {
	return context.WithValue(ctx, swarmWaitsKey{}, w)
}

// waitingFor reports a wait of kind to ctx's observer, when it has one.
func waitingFor(ctx context.Context, kind string) (done func()) {
	if w, ok := ctx.Value(swarmWaitsKey{}).(swarmWaits); ok && w != nil {
		if done := w.waiting(kind); done != nil {
			return done
		}
	}
	return func() {}
}

// A change of a provider lane's width.
const (
	laneCut   = "cut"   // halved by a rate limit
	laneRaise = "raise" // grown by one after a quiet minute
	laneTrip  = "trip"  // down to one after laneTripFailures give-ups
)

// laneEvent is one change of a provider lane's width, for the supervisor:
// "provider lane 4→1: 3 failures in 2 min". APIBase is for the daemon only; a
// line a client shows names no provider (Gate 7).
type laneEvent struct {
	Kind     string
	APIBase  string
	From, To int
	Reason   string
}

// swarmLanes are one swarm's lanes.
type swarmLanes struct {
	mu        sync.Mutex
	providers map[string]*providerLane // by api_base
	width     int                      // a remote provider's widest lane: the most model callers at once
	machine   *slotLane
	busy      func() string // why the machine is too busy for one more heavy command
	busyWait  time.Duration
	busyPoll  time.Duration
	system    *slotLane
	logger    *log.Logger
	onEvent   func(laneEvent) // may be nil
}

// newSwarmLanes returns the lanes of a swarm whose model callers -- master,
// readers, writers and integrator -- number at most width at once. onEvent,
// when set, hears every change of a provider lane's width.
func newSwarmLanes(width int, logger *log.Logger, onEvent func(laneEvent)) *swarmLanes {
	return &swarmLanes{
		providers: map[string]*providerLane{},
		width:     max(width, 1),
		machine:   newSlotLane(machineLaneSize(runtime.NumCPU()), waitLaneMachine),
		busy:      machineBusy,
		busyWait:  laneBusyWait,
		busyPoll:  laneBusyPoll,
		system:    newSlotLane(1, waitLaneSystem),
		logger:    logger,
		onEvent:   onEvent,
	}
}

type swarmLanesKey struct{}

// withSwarmLanes returns ctx carrying a swarm's lanes, for every model call
// and command made under it.
func withSwarmLanes(ctx context.Context, l *swarmLanes) context.Context {
	return context.WithValue(ctx, swarmLanesKey{}, l)
}

// swarmLanesFrom is the swarm's lanes, nil outside a swarm.
func swarmLanesFrom(ctx context.Context) *swarmLanes {
	l, _ := ctx.Value(swarmLanesKey{}).(*swarmLanes)
	return l
}

// provider is the lane for one api_base, made on first use: as wide as the
// swarm, or one call at a time for a model on this machine.
func (l *swarmLanes) provider(apiBase string) *providerLane {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.providers[apiBase]
	if p == nil {
		most := l.width
		if providerLaneOnThisMachine(apiBase) { // swarmwriter.go: a model on this computer serves one call at a time
			most = 1
		}
		p = newProviderLane(most, time.Now)
		p.emit = func(ev laneEvent) { l.event(apiBase, ev) }
		l.providers[apiBase] = p
	}
	return p
}

// event logs a provider lane's change and passes it on.
func (l *swarmLanes) event(apiBase string, ev laneEvent) {
	ev.APIBase = apiBase
	if l.logger != nil {
		l.logger.Printf("swarm: provider lane %d→%d (%s): %s", ev.From, ev.To, ev.Kind, ev.Reason)
	}
	if l.onEvent != nil {
		l.onEvent(ev)
	}
}

// providerCall waits for a free place in apiBase's lane: one model request
// holds it from sending to its last byte, and release gives it back. An error
// is ctx's, when it ended first. Outside a swarm it returns at once.
func (l *swarmLanes) providerCall(ctx context.Context, apiBase string) (release func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	return l.provider(apiBase).acquire(ctx)
}

// providerRateLimited tells apiBase's lane that a call came back rate
// limited. Outside a swarm it does nothing.
func (l *swarmLanes) providerRateLimited(apiBase string) {
	if l != nil {
		l.provider(apiBase).rateLimited()
	}
}

// providerFailed tells apiBase's lane that a call gave up on the provider
// itself: a server error, a stall or a run-out, after its retries. Never a
// refusal of the request (a 4xx), which says nothing of the provider's
// health. Outside a swarm it does nothing.
func (l *swarmLanes) providerFailed(apiBase string) {
	if l != nil {
		l.provider(apiBase).failed()
	}
}

// machineCall waits for a place in the machine lane, for one heavy command
// (what, for the log), and then while the machine is busy -- unless it is the
// join's, which waits for a place but never on a busy machine. Outside a swarm
// it returns at once.
func (l *swarmLanes) machineCall(ctx context.Context, what string) (release func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	start := time.Now()
	release, err = l.machine.acquire(ctx)
	if err != nil || lanePriorityFrom(ctx) == laneJoin {
		return release, err
	}
	busy := l.busy()
	if busy == "" {
		return release, nil
	}
	done := waitingFor(ctx, waitLaneMachine)
	defer done()
	for busy != "" && time.Since(start) < l.busyWait {
		select {
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		case <-time.After(l.busyPoll):
		}
		busy = l.busy()
	}
	if l.logger != nil {
		l.logger.Printf("swarm: %s waited %s for a busy machine (%s)", truncateForClient(what, 80),
			time.Since(start).Round(time.Second), firstReason(busy, "no longer busy"))
	}
	return release, nil
}

// systemCall waits until no other command of the swarm is running in the real
// project. Outside a swarm it returns at once.
func (l *swarmLanes) systemCall(ctx context.Context) (release func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	return l.system.acquire(ctx)
}

// ---------------------------------------------------------------------------
// The places of a lane, and the queue for them.
// ---------------------------------------------------------------------------

// laneWaiter is one call waiting for a place.
type laneWaiter struct {
	prio    lanePriority
	since   time.Time
	seq     uint64
	ready   chan struct{} // closed when it is given a place
	granted bool
}

// slotLane is a number of places, given to waiting calls by priority, then by
// arrival. grow, when set, may widen it before each decision (the provider
// lane's raise), and then a waiter looks again every recheck.
type slotLane struct {
	mu      sync.Mutex
	size    int
	inUse   int
	waiting []*laneWaiter
	seq     uint64
	kind    string // what a waiter tells the observer it waits for
	now     func() time.Time
	grow    func(now time.Time) *laneEvent // called with mu held
	emit    func(laneEvent)
	recheck time.Duration
}

func newSlotLane(size int, kind string) *slotLane {
	return &slotLane{size: max(size, 1), kind: kind, now: time.Now}
}

// acquire waits for a place; release gives it back, and calling it again does
// nothing. An error is ctx's, when it ended first.
func (s *slotLane) acquire(ctx context.Context) (release func(), err error) {
	s.mu.Lock()
	grown := s.growLocked()
	if s.inUse < s.size && len(s.waiting) == 0 {
		s.inUse++
		s.mu.Unlock()
		s.send(grown)
		return sync.OnceFunc(s.release), nil
	}
	s.seq++
	w := &laneWaiter{prio: lanePriorityFrom(ctx), since: s.now(), seq: s.seq, ready: make(chan struct{})}
	s.waiting = append(s.waiting, w)
	s.grantLocked()
	s.mu.Unlock()
	s.send(grown)

	done := waitingFor(ctx, s.kind)
	defer done()
	var tick <-chan time.Time
	if s.recheck > 0 {
		ticker := time.NewTicker(s.recheck)
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		select {
		case <-w.ready:
			return sync.OnceFunc(s.release), nil
		case <-ctx.Done():
			s.mu.Lock()
			if w.granted { // given a place as it gave up: give it back
				s.inUse--
				s.grantLocked()
			} else {
				s.waiting = slices.DeleteFunc(s.waiting, func(x *laneWaiter) bool { return x == w })
			}
			s.mu.Unlock()
			return nil, ctx.Err()
		case <-tick:
			s.mu.Lock()
			grown := s.growLocked()
			s.grantLocked()
			s.mu.Unlock()
			s.send(grown)
		}
	}
}

func (s *slotLane) release() {
	s.mu.Lock()
	s.inUse--
	s.grantLocked()
	s.mu.Unlock()
}

// growLocked lets the lane widen, if it can. Called with mu held.
func (s *slotLane) growLocked() *laneEvent {
	if s.grow == nil {
		return nil
	}
	return s.grow(s.now())
}

// grantLocked gives every free place to the waiter first in line: the lowest
// priority (after aging), then the earliest. Called with mu held.
func (s *slotLane) grantLocked() {
	now := s.now()
	for s.inUse < s.size && len(s.waiting) > 0 {
		best := 0
		for i, w := range s.waiting[1:] {
			if s.before(w, s.waiting[best], now) {
				best = i + 1
			}
		}
		w := s.waiting[best]
		s.waiting = slices.Delete(s.waiting, best, best+1)
		s.inUse++
		w.granted = true
		close(w.ready)
	}
}

func (s *slotLane) before(a, b *laneWaiter, now time.Time) bool {
	pa, pb := agedPriority(a.prio, now.Sub(a.since)), agedPriority(b.prio, now.Sub(b.since))
	if pa != pb {
		return pa < pb
	}
	return a.seq < b.seq
}

func (s *slotLane) send(ev *laneEvent) {
	if ev != nil && s.emit != nil {
		s.emit(*ev)
	}
}

// ---------------------------------------------------------------------------
// The provider lane.
// ---------------------------------------------------------------------------

// providerLane is how many model calls a swarm may have in flight to one
// provider: most at first, halved by a rate limit, down to one when the
// breaker trips, grown back by one at a time while there is no trouble.
type providerLane struct {
	*slotLane           // its size is the limit
	most      int       // never more than this
	cutAt     time.Time // when the limit was last halved
	troubleAt time.Time // when a call was last rate limited, or gave up on the provider
	raisedAt  time.Time // when the limit last grew
	failures  []time.Time
}

func newProviderLane(most int, now func() time.Time) *providerLane {
	most = max(most, 1)
	p := &providerLane{slotLane: newSlotLane(most, waitLaneProvider), most: most}
	p.now = now
	p.recheck = laneRecheck
	p.grow = p.raiseIfQuiet
	return p
}

// rateLimited halves the lane, unless it was halved within laneCutSpacing:
// the calls already in flight when the provider started refusing come back
// refused too, and one storm is one cut.
func (p *providerLane) rateLimited() {
	p.mu.Lock()
	now := p.now()
	p.troubleAt = now
	var ev *laneEvent
	if p.size > 1 && (p.cutAt.IsZero() || now.Sub(p.cutAt) >= laneCutSpacing) {
		ev = &laneEvent{Kind: laneCut, From: p.size, To: max(1, p.size/2), Reason: "rate limited"}
		p.size = ev.To
		p.cutAt = now
	}
	p.mu.Unlock()
	p.send(ev)
}

// failed counts a call that gave up on the provider, and trips the lane to one
// at the laneTripFailures-th within laneTripWindow. It grows back as after a
// cut: one place per quiet minute.
func (p *providerLane) failed() {
	p.mu.Lock()
	now := p.now()
	p.troubleAt = now
	p.failures = slices.DeleteFunc(p.failures, func(at time.Time) bool { return now.Sub(at) >= laneTripWindow })
	p.failures = append(p.failures, now)
	var ev *laneEvent
	if len(p.failures) >= laneTripFailures {
		p.failures = nil
		if p.size > 1 {
			ev = &laneEvent{Kind: laneTrip, From: p.size, To: 1,
				Reason: fmt.Sprintf("%d failures in %s", laneTripFailures, humanDuration(laneTripWindow))}
			p.size = 1
			p.cutAt = now
		}
	}
	p.mu.Unlock()
	p.send(ev)
}

// raiseIfQuiet grows the lane by one when no call has been rate limited or
// given up on the provider, and the lane has not grown, for laneQuietToRaise.
// Called with mu held.
func (p *providerLane) raiseIfQuiet(now time.Time) *laneEvent {
	if p.size >= p.most || now.Sub(p.troubleAt) < laneQuietToRaise || now.Sub(p.raisedAt) < laneQuietToRaise {
		return nil
	}
	ev := &laneEvent{Kind: laneRaise, From: p.size, To: p.size + 1, Reason: "a quiet minute"}
	p.size++
	p.raisedAt = now
	return ev
}

// limitNow is how many calls the lane allows in flight now.
func (p *providerLane) limitNow() int {
	p.mu.Lock()
	ev := p.growLocked()
	p.grantLocked()
	size := p.size
	p.mu.Unlock()
	p.send(ev)
	return size
}

// ---------------------------------------------------------------------------
// The machine.
// ---------------------------------------------------------------------------

// machineLaneSize is how many heavy commands a swarm runs at once on a
// machine with cpus logical CPUs: half of them, at least one and at most four.
func machineLaneSize(cpus int) int { return min(4, max(1, cpus/2)) }

// machineBusy is why this machine is too busy to start another heavy command:
// less than laneMinFreeMemory of memory available, or a 1-minute load above
// laneBusyLoad per CPU. "" when it is not, or cannot tell: it reads /proc, so
// where there is none (macOS, Windows) only the lane's size holds commands
// back.
func machineBusy() string {
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		if avail, ok := memAvailable(data); ok && avail < laneMinFreeMemory {
			return fmt.Sprintf("%.1f GiB of memory available", float64(avail)/(1<<30))
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		cpus := runtime.NumCPU()
		if load, ok := loadAverage(data); ok && load > laneBusyLoad*float64(cpus) {
			return fmt.Sprintf("load %.1f on %d CPUs", load, cpus)
		}
	}
	return ""
}

// memAvailable reads MemAvailable, in bytes, from /proc/meminfo's text.
func memAvailable(meminfo []byte) (int64, bool) {
	for line := range bytes.SplitSeq(meminfo, []byte("\n")) {
		rest, ok := bytes.CutPrefix(line, []byte("MemAvailable:"))
		if !ok {
			continue
		}
		fields := bytes.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		kb, err := strconv.ParseInt(string(fields[0]), 10, 64)
		if err != nil || kb < 0 {
			return 0, false
		}
		return kb << 10, true
	}
	return 0, false
}

// loadAverage reads the 1-minute load from /proc/loadavg's text.
func loadAverage(loadavg []byte) (float64, bool) {
	fields := bytes.Fields(loadavg)
	if len(fields) == 0 {
		return 0, false
	}
	load, err := strconv.ParseFloat(string(fields[0]), 64)
	return load, err == nil && load >= 0
}
