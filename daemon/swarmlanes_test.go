package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// THE LANES A SWARM'S WORKERS SHARE (swarmlanes.go).

// laneClock is a clock a test moves by hand.
type laneClock struct {
	mu sync.Mutex
	at time.Time
}

func newLaneClock() *laneClock {
	return &laneClock{at: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
}

func (c *laneClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *laneClock) advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// laneEvents keeps what a lane says about itself.
type laneEvents struct {
	mu  sync.Mutex
	got []laneEvent
}

func (e *laneEvents) add(ev laneEvent) {
	e.mu.Lock()
	e.got = append(e.got, ev)
	e.mu.Unlock()
}

func (e *laneEvents) said() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.got {
		out = append(out, fmt.Sprintf("%s %d→%d: %s", ev.Kind, ev.From, ev.To, ev.Reason))
	}
	return out
}

// laneFor gives lanes a provider lane of width most for base, as provider()
// makes one: the test's provider is on this machine, which would get one.
func laneFor(lanes *swarmLanes, base string, most int) *providerLane {
	p := newProviderLane(most, time.Now)
	p.emit = func(ev laneEvent) { lanes.event(base, ev) }
	lanes.providers[base] = p
	return p
}

// A rate limit halves the lane once per storm, never below one, and the lane
// grows back by one a minute once the provider is quiet, never past its
// width; each change is told, with its widths and its reason.
func TestProviderLaneHalvesOnARateLimitAndGrowsBackWhenQuiet(t *testing.T) {
	clock := newLaneClock()
	p := newProviderLane(8, clock.now)
	var events laneEvents
	p.emit = events.add
	if got := p.limitNow(); got != 8 {
		t.Fatalf("a new lane allows %d calls, want its width, 8", got)
	}
	p.rateLimited()
	if got := p.limitNow(); got != 4 {
		t.Fatalf("after a rate limit the lane allows %d, want 4", got)
	}
	// The calls already in flight come back refused too: the same storm.
	for _, d := range []time.Duration{time.Second, 9 * time.Second, 19 * time.Second} {
		clock.advance(d)
		p.rateLimited()
		if got := p.limitNow(); got != 4 {
			t.Fatalf("a rate limit %s into the storm cut the lane again, to %d", d, got)
		}
	}
	clock.advance(laneCutSpacing) // a storm that goes on is cut again
	p.rateLimited()
	if got := p.limitNow(); got != 2 {
		t.Fatalf("a rate limit after laneCutSpacing left the lane at %d, want 2", got)
	}
	clock.advance(laneQuietToRaise - time.Second)
	if got := p.limitNow(); got != 2 {
		t.Fatalf("the lane grew to %d before a quiet minute had passed", got)
	}
	clock.advance(time.Second)
	if got := p.limitNow(); got != 3 {
		t.Fatalf("after a quiet minute the lane allows %d, want 3: one more", got)
	}
	if got := p.limitNow(); got != 3 {
		t.Fatalf("the lane grew twice in one minute, to %d", got)
	}
	for want := 4; want <= 8; want++ {
		clock.advance(laneQuietToRaise)
		if got := p.limitNow(); got != want {
			t.Fatalf("after another quiet minute the lane allows %d, want %d", got, want)
		}
	}
	clock.advance(10 * laneQuietToRaise)
	if got := p.limitNow(); got != 8 {
		t.Fatalf("the lane grew past its width, to %d", got)
	}
	want := []string{"cut 8→4: rate limited", "cut 4→2: rate limited", "raise 2→3: a quiet minute",
		"raise 3→4: a quiet minute", "raise 4→5: a quiet minute", "raise 5→6: a quiet minute",
		"raise 6→7: a quiet minute", "raise 7→8: a quiet minute"}
	if got := events.said(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the lane said:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Never below one, and a lane of one says nothing of a cut it cannot make.
	one := newProviderLane(2, clock.now)
	var quiet laneEvents
	one.emit = quiet.add
	one.rateLimited()
	clock.advance(laneCutSpacing)
	one.rateLimited()
	if got := one.limitNow(); got != 1 || len(quiet.said()) != 1 {
		t.Fatalf("a lane of 2 after two storms: %d, events %q; want 1 and one cut", got, quiet.said())
	}
}

// THE BREAKER: three calls that give up on the provider within two minutes
// trip the lane to one, and it grows back by the quiet-minute rule. Failures
// further apart do not trip it.
func TestTheProviderBreakerTripsOnThreeFailuresInTwoMinutes(t *testing.T) {
	clock := newLaneClock()
	p := newProviderLane(4, clock.now)
	var events laneEvents
	p.emit = events.add
	p.failed()
	clock.advance(50 * time.Second)
	p.failed()
	if got := p.limitNow(); got != 4 {
		t.Fatalf("two failures tripped the lane to %d", got)
	}
	clock.advance(60 * time.Second)
	p.failed()
	if got := p.limitNow(); got != 1 {
		t.Fatalf("three failures in 110s left the lane at %d, want 1", got)
	}
	if got := events.said(); len(got) != 1 || got[0] != "trip 4→1: 3 failures in 2 min" {
		t.Fatalf("the trip said %q, want [trip 4→1: 3 failures in 2 min]", got)
	}
	clock.advance(laneQuietToRaise)
	if got := p.limitNow(); got != 2 {
		t.Errorf("a quiet minute after the trip the lane allows %d, want 2", got)
	}

	spread := newProviderLane(4, clock.now)
	for range 5 {
		spread.failed()
		clock.advance(laneTripWindow/2 + time.Second) // never three inside the window
	}
	if got := spread.limitNow(); got != 4 {
		t.Errorf("failures more than %s apart tripped the lane to %d", laneTripWindow/2, got)
	}
}

// A model on this machine gets one call at a time; a provider elsewhere gets
// as many as the swarm has model callers.
func TestALocalModelGetsOneCallAtATime(t *testing.T) {
	l := newSwarmLanes(4, nil, nil)
	for base, want := range map[string]int{
		"http://127.0.0.1:11434/v1":           1,
		"http://localhost:1234/v1":            1,
		"https://integrate.api.nvidia.com/v1": 4,
		"https://openrouter.ai/api/v1":        4,
	} {
		if got := l.provider(base).limitNow(); got != want {
			t.Errorf("the lane for %s allows %d calls at once, want %d", base, got, want)
		}
	}
	first, again := l.provider("https://openrouter.ai/api/v1"), l.provider("https://openrouter.ai/api/v1")
	if first != again {
		t.Error("one provider has two lanes")
	}
}

// inFlight counts what is running at once and the most there ever was.
type inFlight struct {
	now, most atomic.Int32
}

func (f *inFlight) enter() {
	n := f.now.Add(1)
	for {
		m := f.most.Load()
		if n <= m || f.most.CompareAndSwap(m, n) {
			return
		}
	}
}

func (f *inFlight) leave() { f.now.Add(-1) }

// A lane lets no more than its limit through at once, and every caller
// through in the end.
func TestProviderLaneHoldsCallsToItsLimit(t *testing.T) {
	p := newProviderLane(2, time.Now)
	var flight inFlight
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			release, err := p.acquire(context.Background())
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			flight.enter()
			time.Sleep(40 * time.Millisecond)
			flight.leave()
			release()
		})
	}
	wg.Wait()
	if most := flight.most.Load(); most != 2 {
		t.Errorf("%d calls ran at once through a lane of 2, want exactly 2", most)
	}
}

// A call that stops while it waits takes no place with it, and a place
// given back twice is given back once.
func TestAStoppedCallLeavesTheProviderLane(t *testing.T) {
	p := newProviderLane(1, time.Now)
	held, err := p.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a call waiting on a full lane when its turn ended: %v, want the deadline", err)
	}
	held()
	held() // again: must not free a second place
	soon, cancelSoon := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelSoon()
	again, err := p.acquire(soon)
	if err != nil {
		t.Fatalf("the place the stopped call waited for was not free: %v", err)
	}
	defer again()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if _, err := p.acquire(ctx2); err == nil {
		t.Fatal("a lane of 1 let two calls through: a release given twice freed two places")
	}
}

// waitersIn waits until n calls are queued on s.
func waitersIn(t *testing.T, s *slotLane, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		queued := len(s.waiting)
		s.mu.Unlock()
		if queued == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%d calls never queued", n)
}

type namedCall = struct {
	name string
	prio lanePriority
}

// servedOrder queues each of calls on a full lane of one place, in order
// (calling between after each), frees the place, and returns the order they
// were served in.
func servedOrder(t *testing.T, s *slotLane, between func(), calls ...namedCall) string {
	t.Helper()
	held, err := s.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	for i, c := range calls {
		wg.Go(func() {
			release, err := s.acquire(withLanePriority(context.Background(), c.prio))
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
				return
			}
			mu.Lock()
			order = append(order, c.name)
			mu.Unlock()
			release()
		})
		waitersIn(t, s, i+1)
		if between != nil {
			between()
		}
	}
	held()
	wg.Wait()
	return strings.Join(order, " ")
}

// WHO GOES FIRST: the join, then the critical path, then the other writers,
// then a reader's review; among equals, the first to come.
func TestWaitingCallsAreServedByPriorityThenArrival(t *testing.T) {
	s := newSlotLane(1, waitLaneSystem)
	got := servedOrder(t, s, nil,
		namedCall{"review", laneReaderReview}, namedCall{"writer1", laneOtherWriters},
		namedCall{"critical", laneCriticalPath}, namedCall{"writer2", laneOtherWriters}, namedCall{"join", laneJoin})
	if want := "join critical writer1 writer2 review"; got != want {
		t.Errorf("served %q, want %q", got, want)
	}
	if p := lanePriorityFrom(context.Background()); p != laneOtherWriters {
		t.Errorf("a call that says nothing has priority %d, want laneOtherWriters", p)
	}
}

// AGING: a review that has waited a minute moves up to the writers, and is
// served before a writer that came after it; never before the critical path
// or the join. Nothing else ages: a writer that waited long is still behind the
// critical path, and the critical path behind the join.
func TestAWaitingReviewMovesUpButNeverPastTheWriters(t *testing.T) {
	for _, tc := range []struct {
		waited time.Duration
		calls  []namedCall
		want   string
	}{
		{30 * time.Second, []namedCall{{"review", laneReaderReview}, {"writer", laneOtherWriters},
			{"critical", laneCriticalPath}, {"join", laneJoin}}, "join critical writer review"},
		{laneAging + time.Second, []namedCall{{"review", laneReaderReview}, {"writer", laneOtherWriters},
			{"critical", laneCriticalPath}, {"join", laneJoin}}, "join critical review writer"},
		{10 * laneAging, []namedCall{{"review", laneReaderReview}, {"writer", laneOtherWriters},
			{"critical", laneCriticalPath}, {"join", laneJoin}}, "join critical review writer"},
		{10 * laneAging, []namedCall{{"writer", laneOtherWriters}, {"critical", laneCriticalPath}}, "critical writer"},
		{10 * laneAging, []namedCall{{"critical", laneCriticalPath}, {"join", laneJoin}}, "join critical"},
	} {
		clock := newLaneClock()
		s := newSlotLane(1, waitLaneSystem)
		s.now = clock.now
		first := true
		got := servedOrder(t, s, func() {
			if first {
				clock.advance(tc.waited) // the first call has waited this long when the others come
				first = false
			}
		}, tc.calls...)
		if got != tc.want {
			t.Errorf("%s waited %s: served %q, want %q", tc.calls[0].name, tc.waited, got, tc.want)
		}
	}
}

// waitLog is an observer that counts the waits it is told of, by kind.
type waitLog struct {
	mu             sync.Mutex
	started, ended map[string]int
}

func newWaitLog() *waitLog { return &waitLog{started: map[string]int{}, ended: map[string]int{}} }

func (w *waitLog) waiting(kind string) func() {
	w.mu.Lock()
	w.started[kind]++
	w.mu.Unlock()
	return sync.OnceFunc(func() {
		w.mu.Lock()
		w.ended[kind]++
		w.mu.Unlock()
	})
}

func (w *waitLog) count(kind string) (started, ended int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.started[kind], w.ended[kind]
}

// EVERY WAIT IS TOLD, AND ITS END: a full lane, a busy machine and a
// provider's backoff, so a lease does not take a waiting worker for a stuck
// one. A place that is free at once is no wait.
func TestWaitsAreToldSoALeaseDoesNotCountThem(t *testing.T) {
	log := newWaitLog()
	ctx := withSwarmWaits(context.Background(), log)

	lanes := newSwarmLanes(2, discardLogger(), nil)
	release, err := lanes.systemCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if started, _ := log.count(waitLaneSystem); started != 0 {
		t.Fatal("a free place was told as a wait")
	}
	go func() { time.Sleep(50 * time.Millisecond); release() }()
	second, err := lanes.systemCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second()
	if started, ended := log.count(waitLaneSystem); started != 1 || ended != 1 {
		t.Errorf("a wait for the system lane was told %d times and ended %d, want 1 and 1", started, ended)
	}

	var busy atomic.Bool
	busy.Store(true)
	lanes.busy = func() string {
		if busy.Load() {
			return "0.5 GiB of memory available"
		}
		return ""
	}
	lanes.busyPoll = 10 * time.Millisecond
	time.AfterFunc(50*time.Millisecond, func() { busy.Store(false) })
	release, err = lanes.machineCall(ctx, "make test")
	if err != nil {
		t.Fatal(err)
	}
	release()
	if started, ended := log.count(waitLaneMachine); started != 1 || ended != 1 {
		t.Errorf("a wait on a busy machine was told %d times and ended %d, want 1 and 1", started, ended)
	}

	withFastRateLimits(t)
	srv, _ := flakyUpstream(t, 2, http.StatusTooManyRequests, tooManyRequests)
	var tokens []string
	if _, err := streamWithRetry(ctx, srv.URL, "k", "m", buildChatMessages("sys", nil, "hello"), nil,
		ZDRConfig{}.resolvedProviderRouting(), collectTokens(&tokens), nil, nil, nil, discardLogger()); err != nil {
		t.Fatal(err)
	}
	if started, ended := log.count(waitProviderBackoff); started != 2 || ended != 2 {
		t.Errorf("two backoffs were told %d times and ended %d, want 2 and 2", started, ended)
	}
}

// slowUpstream answers every model request after hold, counting how many are
// in flight at once; the first refuse of them are refused as rate limited.
func slowUpstream(t *testing.T, hold time.Duration, refuse int32) (*httptest.Server, *inFlight, *atomic.Int32) {
	t.Helper()
	var flight inFlight
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) <= refuse {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(tooManyRequests))
			return
		}
		flight.enter()
		defer flight.leave()
		time.Sleep(hold)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, &flight, &requests
}

// callModel makes n model calls at once under ctx; wantErr says whether each
// should fail.
func callModel(t *testing.T, ctx context.Context, base string, n int, wantErr bool) {
	t.Helper()
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			var tokens []string
			_, err := streamWithRetry(ctx, base, "k", "m", buildChatMessages("sys", nil, "hello"), nil,
				ZDRConfig{}.resolvedProviderRouting(), collectTokens(&tokens), nil, nil, nil, discardLogger())
			if (err != nil) != wantErr {
				t.Errorf("a model call: %v (want an error: %v)", err, wantErr)
			}
		})
	}
	wg.Wait()
}

// THE SWARM'S MODEL CALLS SHARE ONE LANE, through the one place every model
// call passes (streamWithRetryOn). Outside a swarm nothing changes.
func TestASwarmsModelCallsShareTheProviderLane(t *testing.T) {
	srv, flight, _ := slowUpstream(t, 150*time.Millisecond, 0)
	callModel(t, context.Background(), srv.URL, 6, false)
	if most := flight.most.Load(); most < 3 {
		t.Fatalf("outside a swarm only %d of 6 calls ran at once; the test cannot see a lane", most)
	}

	srv, flight, _ = slowUpstream(t, 150*time.Millisecond, 0)
	lanes := newSwarmLanes(4, nil, nil)
	laneFor(lanes, srv.URL, 2)
	callModel(t, withSwarmLanes(context.Background(), lanes), srv.URL, 6, false)
	if most := flight.most.Load(); most != 2 {
		t.Errorf("%d of a swarm's calls reached the provider at once through a lane of 2", most)
	}
}

// A CALL THAT PANICS GIVES ITS PLACE BACK. A worker that dies mid-stream is
// contained by its own recover; the place it held must not die with it, or a
// lane of one would hold every other worker's next call for good, in a wait
// no lease counts as stuck.
func TestACallThatPanicsGivesItsPlaceBack(t *testing.T) {
	srv, _, _ := slowUpstream(t, 0, 0)
	lanes := newSwarmLanes(1, nil, nil)
	p := laneFor(lanes, srv.URL, 1)
	ctx := withSwarmLanes(context.Background(), lanes)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the call did not panic; the test cannot see the place")
			}
		}()
		_, _ = streamWithRetry(ctx, srv.URL, "k", "m", buildChatMessages("sys", nil, "hello"), nil,
			ZDRConfig{}.resolvedProviderRouting(), func(string) error { panic("a worker's bug") }, nil, nil, nil, discardLogger())
	}()
	p.mu.Lock()
	held := p.inUse
	p.mu.Unlock()
	if held != 0 {
		t.Fatalf("a call that panicked still holds %d place(s) in the lane", held)
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	callModel(t, bounded, srv.URL, 1, false) // the next call gets the place
}

// A RATE LIMIT NARROWS THE LANE FOR EVERY WORKER: four calls refused at once
// are one storm, one cut, and the retries go through two at a time.
func TestARateLimitNarrowsTheLaneForEveryWorker(t *testing.T) {
	withFastRateLimits(t)
	srv, flight, requests := slowUpstream(t, 150*time.Millisecond, 4)
	var events laneEvents
	lanes := newSwarmLanes(4, discardLogger(), events.add)
	lane := laneFor(lanes, srv.URL, 4)
	callModel(t, withSwarmLanes(context.Background(), lanes), srv.URL, 4, false)
	if got := lane.limitNow(); got != 2 {
		t.Errorf("after one storm of 4 refusals the lane allows %d calls, want 2: halved once", got)
	}
	if most := flight.most.Load(); most > 2 {
		t.Errorf("%d retries reached the provider at once after it refused, want at most 2", most)
	}
	if got := requests.Load(); got != 8 {
		t.Errorf("%d requests, want 8: four refused, four answered", got)
	}
	if got := events.said(); len(got) != 1 || got[0] != "cut 4→2: rate limited" {
		t.Errorf("the swarm was told %q, want [cut 4→2: rate limited]", got)
	}
}

// THE BREAKER, THROUGH THE REAL CALL PATH: three calls that give up on a
// failing provider trip its lane to one; three refusals of the request (a
// 400) say nothing of the provider and trip nothing.
func TestCallsThatGiveUpOnTheProviderTripItsLane(t *testing.T) {
	srv, _ := flakyUpstream(t, 1000, http.StatusBadGateway, "down")
	var events laneEvents
	lanes := newSwarmLanes(4, discardLogger(), events.add)
	lane := laneFor(lanes, srv.URL, 4)
	callModel(t, withSwarmLanes(context.Background(), lanes), srv.URL, 3, true)
	if got := lane.limitNow(); got != 1 {
		t.Errorf("after three calls gave up on a failing provider its lane allows %d, want 1", got)
	}
	if got := events.said(); len(got) != 1 || got[0] != "trip 4→1: 3 failures in 2 min" {
		t.Errorf("the swarm was told %q, want [trip 4→1: 3 failures in 2 min]", got)
	}

	bad, _ := flakyUpstream(t, 1000, http.StatusBadRequest, `{"error":{"message":"unknown field"}}`)
	refusedLane := laneFor(lanes, bad.URL, 4)
	callModel(t, withSwarmLanes(context.Background(), lanes), bad.URL, 3, true)
	if got := refusedLane.limitNow(); got != 4 {
		t.Errorf("three refused requests tripped the provider's lane to %d", got)
	}

	// Calls that run out of rate-limit tries narrow the lane by the rate
	// limit's own rule (one cut per storm), never by the breaker's.
	withFastRateLimits(t)
	limited, _ := flakyUpstream(t, 1000, http.StatusTooManyRequests, tooManyRequests)
	limitedLane := laneFor(lanes, limited.URL, 4)
	callModel(t, withSwarmLanes(context.Background(), lanes), limited.URL, 3, true)
	if got := limitedLane.limitNow(); got != 2 {
		t.Errorf("three calls that ran out of rate-limit tries left the lane at %d, want 2 (one cut, no trip)", got)
	}
}

// The machine lane holds heavy commands to its size.
func TestTheMachineLaneHoldsHeavyCommandsToItsSize(t *testing.T) {
	for cpus, want := range map[int]int{1: 1, 2: 1, 4: 2, 6: 3, 8: 4, 16: 4, 64: 4} {
		if got := machineLaneSize(cpus); got != want {
			t.Errorf("machineLaneSize(%d) = %d, want %d", cpus, got, want)
		}
	}
	lanes := newSwarmLanes(4, nil, nil)
	lanes.machine = newSlotLane(2, waitLaneMachine)
	lanes.busy = func() string { return "" }
	var flight inFlight
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			release, err := lanes.machineCall(context.Background(), "make test")
			if err != nil {
				t.Errorf("machineCall: %v", err)
				return
			}
			flight.enter()
			time.Sleep(30 * time.Millisecond)
			flight.leave()
			release()
		})
	}
	wg.Wait()
	if most := flight.most.Load(); most != 2 {
		t.Errorf("%d heavy commands ran at once through a lane of 2, want exactly 2", most)
	}
}

// A busy machine holds back the next heavy command until it is not busy, but
// never past the lane's longest wait: slow is better than stuck. The join
// never waits on a busy machine. A command whose turn ends while it waits
// gives its place back.
func TestABusyMachineHoldsBackTheNextCommandButNotForever(t *testing.T) {
	var busy atomic.Bool
	busy.Store(true)
	lanes := newSwarmLanes(2, discardLogger(), nil)
	lanes.machine = newSlotLane(1, waitLaneMachine)
	lanes.busy = func() string {
		if busy.Load() {
			return "0.5 GiB of memory available"
		}
		return ""
	}
	lanes.busyWait, lanes.busyPoll = 2*time.Second, 10*time.Millisecond
	call := func(ctx context.Context) (time.Duration, error) {
		start := time.Now()
		release, err := lanes.machineCall(ctx, "make test")
		if err == nil {
			release()
		}
		return time.Since(start), err
	}

	time.AfterFunc(150*time.Millisecond, func() { busy.Store(false) })
	if waited, err := call(context.Background()); err != nil || waited < 150*time.Millisecond || waited >= lanes.busyWait {
		t.Errorf("waited %s (%v) for a machine busy for 150ms, want at least that and under %s", waited, err, lanes.busyWait)
	}

	busy.Store(true)
	lanes.busyWait = 200 * time.Millisecond
	bounded, cancelBounded := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelBounded()
	if waited, err := call(bounded); err != nil || waited < lanes.busyWait || waited > lanes.busyWait+time.Second {
		t.Errorf("a machine that stays busy held a command for %s (%v), want about %s and then run it", waited, err, lanes.busyWait)
	}

	lanes.busyWait = time.Minute
	joinCtx, cancelJoin := context.WithTimeout(withLanePriority(context.Background(), laneJoin), 2*time.Second)
	defer cancelJoin()
	if waited, err := call(joinCtx); err != nil || waited > 100*time.Millisecond {
		t.Errorf("the join waited %s (%v) on a busy machine; it waits only for a place", waited, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := call(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a command whose turn ended while it waited: %v, want the deadline", err)
	}
	busy.Store(false)
	quick, cancelQuick := context.WithTimeout(context.Background(), time.Second)
	defer cancelQuick()
	if _, err := call(quick); err != nil {
		t.Fatalf("the place a stopped command held was not given back: %v", err)
	}
}

// What the machine says about itself, read from /proc's text.
func TestMachineBusyReadsMemoryAndLoad(t *testing.T) {
	meminfo := "MemTotal:       15729000 kB\nMemFree:          400000 kB\nMemAvailable:    3145728 kB\nBuffers: 1 kB\n"
	if got, ok := memAvailable([]byte(meminfo)); !ok || got != 3<<30 {
		t.Errorf("memAvailable = %d, %v; want 3 GiB", got, ok)
	}
	for _, bad := range []string{"", "MemTotal: 1 kB\n", "MemAvailable: lots kB\n", "MemAvailable:\n", "MemAvailable: -5 kB\n"} {
		if got, ok := memAvailable([]byte(bad)); ok {
			t.Errorf("memAvailable(%q) = %d, true; want no reading", bad, got)
		}
	}
	if got, ok := loadAverage([]byte("2.48 1.90 1.71 3/1544 1893800\n")); !ok || got != 2.48 {
		t.Errorf("loadAverage = %v, %v; want 2.48", got, ok)
	}
	for _, bad := range []string{"", "high 1 1", "-1 0 0"} {
		if got, ok := loadAverage([]byte(bad)); ok {
			t.Errorf("loadAverage(%q) = %v, true; want no reading", bad, got)
		}
	}
	_ = machineBusy() // reads this machine; whatever it says, it must not fail
}

// Outside a swarm nothing waits, nothing is held, and nothing is told.
func TestOutsideASwarmNothingWaits(t *testing.T) {
	ctx := context.Background()
	l := swarmLanesFrom(ctx)
	if l != nil {
		t.Fatal("a context with no swarm has lanes")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel() // even a call whose turn is over is not refused by a lane it is not in
	for name, call := range map[string]func() (func(), error){
		"provider": func() (func(), error) { return l.providerCall(cancelled, "https://x.example/v1") },
		"machine":  func() (func(), error) { return l.machineCall(cancelled, "make test") },
		"system":   func() (func(), error) { return l.systemCall(cancelled) },
	} {
		release, err := call()
		if err != nil || release == nil {
			t.Errorf("%s lane outside a swarm: %v", name, err)
			continue
		}
		release()
	}
	l.providerRateLimited("https://x.example/v1")
	l.providerFailed("https://x.example/v1")
	waitingFor(ctx, waitLaneProvider)() // no observer: a no-op
}

// heldLane is a turn's context that ends after wait, in a swarm whose machine
// and system lanes are full, as when other workers hold them.
func heldLane(t *testing.T, wait time.Duration) context.Context {
	t.Helper()
	lanes := newSwarmLanes(2, discardLogger(), nil)
	lanes.machine = newSlotLane(1, waitLaneMachine)
	lanes.busy = func() string { return "" }
	if _, err := lanes.machineCall(context.Background(), "held"); err != nil {
		t.Fatal(err)
	}
	if _, err := lanes.systemCall(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(withSwarmLanes(context.Background(), lanes), wait)
	t.Cleanup(cancel)
	return ctx
}

func runCommandUnder(t *testing.T, ctx context.Context, s *Server, sink *proposalSink, command string) (string, bool) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"command": command})
	res, err := s.builtinRunCommandIn(ctx, raw, sink)
	if err != nil {
		t.Fatalf("run_command %q: %v", command, err)
	}
	return res.Content, res.IsError
}

// WHERE EACH COMMAND QUEUES: in the real project, behind the system lane; a
// build or test run in a worker's copy, behind the machine lane; anything else
// in the copy, behind nothing.
func TestAWorkersCommandsQueueInTheirLane(t *testing.T) {
	s, _, sink := posixRunPlace(t, map[string]string{"a.txt": "a\n"})
	if _, err := sink.workingCopy(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		command, waitsFor string
	}{
		{"npm install left-pad", "another worker's command ran in the project"},
		{"git status", "another worker's command ran in the project"},
		{"make test", "other workers' builds"},
	} {
		out, failed := runCommandUnder(t, heldLane(t, 150*time.Millisecond), s, sink, tc.command)
		if !failed || !strings.Contains(out, tc.waitsFor) {
			t.Errorf("%q ran past a full lane, or did not say what it waited for: %q", tc.command, out)
		}
	}
	if out, failed := runCommandUnder(t, heldLane(t, 5*time.Second), s, sink, "cat a.txt"); failed || !strings.Contains(out, "Exit code 0") {
		t.Errorf("a light command in the copy waited for a lane: %q", out)
	}

	// sandbox_exec's programs are builds and test runs: the machine lane.
	raw, _ := json.Marshal(map[string]string{"command": "make --version"})
	res, err := s.builtinSandboxExecStaged(heldLane(t, 150*time.Millisecond), raw, sink)
	if err != nil || !res.IsError || !strings.Contains(res.Content, "other workers' builds") {
		t.Errorf("sandbox_exec ran past a full machine lane: %v %q", err, res.Content)
	}
}

// TWO WORKERS' INSTALLS NEVER RUN AT ONCE: two installers in one environment
// break each other. Through the real run_command, with a stand-in npm.
func TestASwarmsInstallsRunOneAtATime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX shell script stands in for the installer")
	}
	t.Setenv("SHELL", "/bin/sh")
	bin, logs := t.TempDir(), t.TempDir()
	logPath := filepath.Join(logs, "installs.log")
	script := "#!/bin/sh\necho start >> '" + logPath + "'\nsleep 0.4\necho end >> '" + logPath + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	s, _ := stageProject(t, map[string]string{"package.json": "{}\n"})

	installTwice := func(ctx context.Context) string {
		_ = os.Remove(logPath)
		sinks := []*proposalSink{stagedSink(t, s), stagedSink(t, s)}
		var wg sync.WaitGroup
		for _, sink := range sinks {
			wg.Go(func() {
				raw, _ := json.Marshal(map[string]any{"command": "npm install left-pad"})
				if res, err := s.builtinRunCommandIn(ctx, raw, sink); err != nil || res.IsError {
					t.Errorf("npm install: %v %s", err, res.Content)
				}
			})
		}
		wg.Wait()
		data, _ := os.ReadFile(logPath)
		return strings.Join(strings.Fields(string(data)), " ")
	}

	if got := installTwice(context.Background()); got != "start start end end" {
		t.Fatalf("outside a swarm the two installs ran %q, not at once; the test cannot see the lane", got)
	}
	ctx := withSwarmLanes(context.Background(), newSwarmLanes(2, discardLogger(), nil))
	if got := installTwice(ctx); got != "start end start end" {
		t.Errorf("a swarm's two installs ran %q; want one after the other", got)
	}
}
