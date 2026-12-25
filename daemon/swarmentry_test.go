package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"mochiii/protocol"
)

// THE SWARM'S ENTRY, ITS PLAN CARD AND ITS SNAPSHOT (swarmentry.go).

// swarmServer is a server with the scripted model, and the turn runSwarm takes.
func swarmServer(t *testing.T, responses ...[]string) (*Server, swarmMasterTurn) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	base := rawSSEServerFunc(t, func([]byte) []string {
		mu.Lock()
		defer mu.Unlock()
		i := n
		n++
		if i >= len(responses) {
			return textSSE("unscripted")
		}
		return responses[i]
	})
	s := loopServer(t, base, MCPConfig{Enabled: true})
	registry, _ := s.buildRegistry(context.Background(), s.logger, &proposalSink{}, "")
	t.Cleanup(func() { _ = registry.Close() })
	return s, swarmMasterTurn{turnStart: time.Now(), registry: registry, model: "m", mode: "auto", system: "SYSTEM",
		appr: allowAll{}}
}

// A NEW SWARM RUNS FROM ITS ENTRY TO ITS END: the caller is given the run
// before its first change, is told of every change and may snapshot from
// there, sees the plan before it starts, and the last snapshot says done,
// with every child and every pool.
func TestRunSwarmRunsANewSwarmToItsEnd(t *testing.T) {
	stateIn(t)
	s, turn := swarmServer(t,
		billedSSE(swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}), 0.01),
		billedSSE(swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}), 0.01),
		billedSSE(swarmCall(t, "3", map[string]any{"action": "wait"}), 0.01),
		billedSSE(swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}), 0.01),
		billedSSE(swarmCall(t, "5", map[string]any{"action": "finish"}), 0.01),
		billedSSE(textSSE("Both done."), 0.01),
	)
	var (
		mu       sync.Mutex
		run      *swarmRun
		changes  int
		confirms [][]swarmUnit
		phases   []string
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, res, err := s.runSwarm(ctx, swarmStart{Goal: "add the status endpoint", Budget: swarmAmount{Calls: 600, USD: 2},
		Hooks: newFakeHooks(), Turn: turn,
		OnRun: func(r *swarmRun) { run = r },
		OnChange: func() {
			phase := run.snapshot().Phase // a snapshot from inside the hook must not deadlock
			mu.Lock()
			changes++
			phases = append(phases, phase)
			mu.Unlock()
		},
		ConfirmPlan: func(_ context.Context, units []swarmUnit) (bool, error) {
			confirms = append(confirms, units)
			if !run.snapshot().Children[0].Waiting {
				t.Error("the master's lease ran while the person read the plan")
			}
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r != run || !strings.Contains(res.FinalText, "Both done") {
		t.Fatalf("run %p vs %p, final %q", r, run, res.FinalText)
	}
	if len(confirms) != 1 || len(confirms[0]) != 2 {
		t.Errorf("the plan card was shown %d time(s): %v", len(confirms), confirms)
	}
	mu.Lock()
	defer mu.Unlock()
	if changes < 6 || phases[0] != swarmPhasePlanning {
		t.Errorf("%d change(s), phases %v", changes, phases)
	}

	snap := r.snapshot()
	if snap.Phase != swarmPhaseDone || snap.Goal != "add the status endpoint" || snap.ID == "" {
		t.Errorf("phase %s, goal %q, id %q", snap.Phase, snap.Goal, snap.ID)
	}
	if len(snap.Units) != 2 || snap.Units[0].Status != "done" || snap.Units[1].Child != "w2" || snap.Units[1].Tries != 1 {
		t.Errorf("units %+v", snap.Units)
	}
	kinds := map[string]string{}
	for _, c := range snap.Children {
		kinds[c.ID] = c.Kind + "/" + c.State + "/" + c.Unit
		if !c.Reclaimed || c.Ended.Before(c.Started) || c.Ended.IsZero() {
			t.Errorf("%s: reclaimed %v, ran %v to %v", c.ID, c.Reclaimed, c.Started, c.Ended)
		}
	}
	// Each keeps how it ended, so the board can tell a failed writer from a finished one.
	if kinds["master"] != "master/done/" || kinds["w1"] != "writer/done/c1" || kinds["w2"] != "writer/done/w-a" {
		t.Errorf("children %v", kinds)
	}
	if snap.Children[0].ID != "master" || snap.Children[0].Calls != 6 {
		t.Errorf("the master first, with its 6 billed calls: %+v", snap.Children[0])
	}
	if len(snap.Pools) != 4 || snap.Pools[0].Name != "master" || snap.Pools[0].Spent.Calls != 6 || snap.Pools[2].Total.Calls != 330 {
		t.Errorf("pools %+v", snap.Pools)
	}
	if l := saved(t, r); l.State != swarmStateFinished || l.Decisions[0].What != "started: add the status endpoint" {
		t.Errorf("record: %s, first %q", l.State, l.Decisions[0].What)
	}
}

// A DECLINED PLAN STARTS NOTHING: the swarm ends, the master's next start is
// refused, and the record says why.
//
// Neuter check: drop the `if !ok` branch in plan and c1 starts.
func TestADeclinedPlanStartsNothing(t *testing.T) {
	stateIn(t)
	s, turn := swarmServer(t,
		swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "finish"}),
		textSSE("ok"),
	)
	h := newFakeHooks()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, _, err := s.runSwarm(ctx, swarmStart{Goal: "g", Budget: swarmAmount{Calls: 600, USD: 2}, Hooks: h, Turn: turn,
		ConfirmPlan: func(context.Context, []swarmUnit) (bool, error) { return false, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.startedUnits(); len(got) != 0 {
		t.Errorf("a declined plan started %v", got)
	}
	if snap := r.snapshot(); len(snap.Units) != 0 || snap.Phase != swarmPhaseDone {
		t.Errorf("units %v, phase %s", snap.Units, snap.Phase)
	}
	found := false
	for _, d := range saved(t, r).Decisions {
		found = found || strings.HasPrefix(d.What, "plan declined")
	}
	if !found {
		t.Error("the record does not say the plan was declined")
	}
}

// A SAVED SWARM IS RESUMED THROUGH THE ENTRY, and the caller is given the run
// before its readers start again.
func TestRunSwarmResumesTheLatestSwarm(t *testing.T) {
	stateIn(t)
	s, turn := swarmServer(t,
		swarmCall(t, "1", map[string]any{"action": "spawn_writer", "unit": "w-a"}),
		swarmCall(t, "2", map[string]any{"action": "wait"}),
		swarmCall(t, "3", map[string]any{"action": "finish"}),
		textSSE("resumed"),
	)
	realRoot, err := s.realWorkspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	// A record as a stopped first run left it: c1 done, w-a interrupted, one reader.
	rec := newSwarmRecorder(realRoot, "add the status endpoint", swarmAmount{Calls: 600, USD: 2}, time.Now())
	l := rec.base
	l.Units, l.State, l.Writers, l.ReadersN, l.seq = twoUnits, swarmStateRunning, 2, 1, 1
	l.Status = map[string]unitStatus{"c1": unitDone, "w-a": unitRunning}
	l.Attempts = map[string]int{"c1": 1, "w-a": 1}
	l.Readers = []swarmReaderRecord{{ID: "r1", Area: "daemon/"}}
	if err := rec.writeLedger(&l); err != nil {
		t.Fatal(err)
	}

	h := newFakeHooks()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var readersAtRun = -1
	r, res, err := s.runSwarm(ctx, swarmStart{Resume: protocol.TaskLatest, Hooks: h, Turn: turn,
		OnRun: func(r *swarmRun) { readersAtRun = r.sup.live(childReader) }})
	if err != nil {
		t.Fatal(err)
	}
	if readersAtRun != 0 {
		t.Errorf("the run was handed over with %d reader(s) already started", readersAtRun)
	}
	if got := h.startedUnits(); strings.Join(got, ",") != "w-a" || r.statusOf("w-a") != unitDone {
		t.Errorf("started %v, w-a %s", got, r.statusOf("w-a"))
	}
	if snap := r.snapshot(); snap.ID != l.ID || snap.Goal != l.Goal || !strings.Contains(res.FinalText, "resumed") {
		t.Errorf("snapshot %s %q, final %q", snap.ID, snap.Goal, res.FinalText)
	}
}

// RUNSWARM REFUSES WHAT IT CANNOT RUN, before anything starts.
func TestRunSwarmRefusesWhatItCannotRun(t *testing.T) {
	stateIn(t)
	s, turn := swarmServer(t)
	ctx := context.Background()
	for name, st := range map[string]swarmStart{
		"no writers": {Goal: "g", Budget: swarmAmount{Calls: 10, USD: 1}, Turn: turn},
		"no goal":    {Goal: "  ", Budget: swarmAmount{Calls: 10, USD: 1}, Hooks: newFakeHooks(), Turn: turn},
		"no budget":  {Goal: "g", Hooks: newFakeHooks(), Turn: turn},
		"no record":  {Resume: protocol.TaskLatest, Hooks: newFakeHooks(), Turn: turn},
	} {
		if _, _, err := s.runSwarm(ctx, st); err == nil {
			t.Errorf("%s: runSwarm ran", name)
		}
	}
}

// THE PHASE A CLIENT SHOWS follows the run.
func TestTheSwarmsPhase(t *testing.T) {
	r, h := testRun(t)
	if p := r.snapshot().Phase; p != swarmPhasePlanning {
		t.Errorf("before a plan: %s", p)
	}
	h.hold["c1"] = make(chan struct{})
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err != nil {
		t.Fatal(err)
	}
	if p := r.snapshot().Phase; p != swarmPhaseRunning {
		t.Errorf("with a writer running: %s", p)
	}
	if _, err := act(t, r, map[string]any{"action": "finish"}); err != nil {
		t.Fatal(err)
	}
	if p := r.snapshot().Phase; p != swarmPhaseFinishing {
		t.Errorf("finishing with a writer running: %s", p)
	}
	close(h.hold["c1"])
	r.sup.wait("w1")
	r.recordEnd(swarmStateStopped, "esc")
	if p := r.snapshot().Phase; p != swarmPhaseStopped {
		t.Errorf("after a stop: %s", p)
	}
}

// A CHILD KEEPS HOW IT ENDED once it is reclaimed: the board tells a writer
// that failed from one that finished, and says how long each ran.
//
// Neuter check: set c.state to a reclaimed state in reclaimChild again, and
// w1 no longer shows failed.
func TestASnapshotKeepsHowEachChildEnded(t *testing.T) {
	r, h := testRun(t)
	h.fail["c1"] = true
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err != nil {
		t.Fatal(err)
	}
	r.sup.wait("w1")
	snap := r.snapshot()
	if len(snap.Children) != 1 {
		t.Fatalf("children %+v", snap.Children)
	}
	w1 := snap.Children[0]
	if w1.State != string(stateFailed) || !w1.Reclaimed || w1.Ended.IsZero() || w1.Ended.Before(w1.Started) {
		t.Errorf("w1: %+v", w1)
	}
}
