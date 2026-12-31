package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// THE MASTER'S `swarm` TOOL AND THE AUTOPILOT (swarmmaster.go).

// fakeHooks stands in for the writers, readers and asks.
type fakeHooks struct {
	mu       sync.Mutex
	fail     map[string]bool          // unit → its writer fails
	hold     map[string]chan struct{} // unit → its writer waits for this
	started  []string                 // units, in the order their writers started
	given    []swarmUnit              // the units as their writers were given them, in that order
	running  atomic.Int32
	maxAtNow atomic.Int32
	hints    map[string]string
	told     map[string]string
}

func newFakeHooks() *fakeHooks {
	return &fakeHooks{fail: map[string]bool{}, hold: map[string]chan struct{}{}, hints: map[string]string{}, told: map[string]string{}}
}

func (f *fakeHooks) runWriter(ctx context.Context, child string, u swarmUnit, g *swarmShare, hint string) error {
	f.mu.Lock()
	f.started = append(f.started, u.ID)
	f.given = append(f.given, u)
	f.hints[u.ID] = hint
	hold := f.hold[u.ID]
	fail := f.fail[u.ID]
	f.mu.Unlock()
	n := f.running.Add(1)
	defer f.running.Add(-1)
	for {
		old := f.maxAtNow.Load()
		if n <= old || f.maxAtNow.CompareAndSwap(old, n) {
			break
		}
	}
	g.spend(swarmAmount{Calls: 3, USD: 0.01})
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail {
		return errors.New("check failed: 2 tests")
	}
	return nil
}

func (f *fakeHooks) runReader(ctx context.Context, id, area, focus string) error {
	<-ctx.Done()
	return nil
}

func (f *fakeHooks) ask(ctx context.Context, id, q string) (string, error) {
	return "the handler is api/status.go:40", nil
}

func (f *fakeHooks) tell(id, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told[id] = text
	return nil
}

func (f *fakeHooks) startedUnits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.started...)
}

func testRun(t *testing.T) (*swarmRun, *fakeHooks) {
	t.Helper()
	sup := newSwarmSupervisor(context.Background())
	h := newFakeHooks()
	r := newSwarmRun(sup, newSwarmBudget(swarmAmount{Calls: 600, USD: 2}), h)
	t.Cleanup(func() {
		sup.shutdown(nil)
		spent, unspent := r.budget.totals()
		if all := spent.add(unspent); all.Calls != 600 {
			t.Errorf("budget leaked: %+v + %+v", spent, unspent)
		}
		if n := len(r.budget.grants); n != 0 {
			t.Errorf("%d writer grant(s) never released", n)
		}
	})
	return r, h
}

func act(t *testing.T, r *swarmRun, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return r.act(context.Background(), raw)
}

var fourUnits = []swarmUnit{
	{ID: "c1", Title: "types", Kind: "contract", Owns: []string{"api/types.go"}, Check: "go test ./api"},
	{ID: "w-a", Title: "a", Kind: "edit", Owns: []string{"api/a"}, Deps: []string{"c1"}, Check: "go test ./api/a"},
	{ID: "w-b", Title: "b", Kind: "edit", Owns: []string{"api/b"}, Deps: []string{"c1"}, Check: "go test ./api/b"},
	{ID: "w-c", Title: "c", Kind: "edit", Owns: []string{"api/c"}, Deps: []string{"w-a"}, Check: "go test ./api/c"},
}

// A UNIT STARTS ONLY WHEN WHAT IT DEPENDS ON IS DONE, and the master is told why not.
//
// Neuter check: drop the dependency loop in spawnWriter and w-a starts before c1 is done.
func TestAWriterStartsOnlyAfterItsDependencies(t *testing.T) {
	r, h := testRun(t)
	h.hold["c1"] = make(chan struct{})
	if out, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil || !strings.Contains(out, "Ready to start now: c1") {
		t.Fatalf("plan: %q %v", out, err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "w-a"}); err == nil || !strings.Contains(err.Error(), "waits on c1, which is running") {
		t.Errorf("w-a before c1 was done: %v", err)
	}
	close(h.hold["c1"])
	r.sup.wait("w1")
	if r.statusOf("c1") != unitDone {
		t.Fatalf("c1 is %s", r.statusOf("c1"))
	}
	out, err := act(t, r, map[string]any{"action": "wait"})
	if err != nil || !strings.Contains(out, "w1 done") || !strings.Contains(out, "ready to start: w-a, w-b") || !strings.Contains(out, "budget:") {
		t.Errorf("wait: %q %v", out, err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "w-a"}); err != nil {
		t.Errorf("w-a after c1 was done: %v", err)
	}
}

// The supervisor's limits hold whatever the master asks: writers at once,
// readers, units that are not in the plan, a plan that does not pass.
func TestTheMasterCannotGoPastTheLimits(t *testing.T) {
	r, h := testRun(t)
	var units []swarmUnit
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		units = append(units, swarmUnit{ID: id, Kind: "edit", Owns: []string{id + ".go"}, Check: "true"})
		h.hold[id] = make(chan struct{})
	}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": id}); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "e"}); err == nil || !strings.Contains(err.Error(), "4 writers are running") {
		t.Errorf("a fifth writer: %v", err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "zz"}); err == nil {
		t.Error("a writer for a unit not in the plan")
	}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": []swarmUnit{{ID: "x", Kind: "edit", Owns: []string{"a.go"}, Check: "t"}}}); err == nil || !strings.Contains(err.Error(), "overlaps a.go") {
		t.Errorf("a unit owning another's file: %v", err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := act(t, r, map[string]any{"action": "spawn_reader", "area": "api"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_reader", "area": "web"}); err == nil {
		t.Error("a fourth reader")
	}
	if out, err := act(t, r, map[string]any{"action": "ask", "child": "r2", "question": "where is the handler?"}); err != nil || !strings.Contains(out, "r2 answers") {
		t.Errorf("ask: %q %v", out, err)
	}
	if _, err := act(t, r, map[string]any{"action": "ask", "child": "w1", "question": "?"}); err == nil {
		t.Error("asked a writer as a reader")
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		close(h.hold[id])
	}
	if got := h.maxAtNow.Load(); got > swarmMaxWriters {
		t.Errorf("%d writers ran at once", got)
	}
}

// A failed unit is retried with the master's hint, at most three tries in all.
func TestAFailedUnitIsRetriedWithAHint(t *testing.T) {
	r, h := testRun(t)
	h.fail["a"] = true
	_, _ = act(t, r, map[string]any{"action": "plan", "units": []swarmUnit{{ID: "a", Kind: "edit", Owns: []string{"a.go"}, Check: "t"}}})
	if _, err := act(t, r, map[string]any{"action": "retry", "unit": "a"}); err == nil {
		t.Error("retried a unit that had not failed")
	}
	_, _ = act(t, r, map[string]any{"action": "spawn_writer", "unit": "a"})
	for try := 2; try <= 3; try++ {
		r.sup.wait(r.unitChild["a"])
		if r.statusOf("a") != unitFailed {
			t.Fatalf("try %d: a is %s", try, r.statusOf("a"))
		}
		if _, err := act(t, r, map[string]any{"action": "retry", "unit": "a", "hint": "the nil map in init"}); err != nil {
			t.Fatalf("retry %d: %v", try, err)
		}
	}
	r.sup.wait(r.unitChild["a"])
	if _, err := act(t, r, map[string]any{"action": "retry", "unit": "a"}); err == nil || !strings.Contains(err.Error(), "tried 3 times") {
		t.Errorf("a fourth try: %v", err)
	}
	if h.hints["a"] != "the nil map in init" {
		t.Errorf("hint %q", h.hints["a"])
	}
}

// THE MASTER IS NOT A SINGLE POINT OF FAILURE: with it gone, the autopilot
// runs the plan to its end in dependency order, the longest chain first, a
// failed unit is tried once more (swarmrobust.go), and a failed unit's
// dependents never start.
//
// Neuter check: make runAutopilot return before its loop and nothing runs.
func TestTheAutopilotFinishesThePlanWithoutTheMaster(t *testing.T) {
	r, h := testRun(t)
	h.fail["w-b"] = true
	units := append(append([]swarmUnit{}, fourUnits...),
		swarmUnit{ID: "w-d", Kind: "edit", Owns: []string{"api/d"}, Deps: []string{"w-b"}, Check: "t"})
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.runAutopilot(ctx, "its provider gave up"); err != nil {
		t.Fatal(err)
	}
	want := map[string]unitStatus{"c1": unitDone, "w-a": unitDone, "w-b": unitFailed, "w-c": unitDone, "w-d": unitPlanned}
	for id, st := range want {
		if got := r.statusOf(id); got != st {
			t.Errorf("%s is %s, want %s", id, got, st)
		}
	}
	got := h.startedUnits()
	if len(got) != 5 || got[0] != "c1" || slices.Index(got, "w-b") < 0 || strings.Count(strings.Join(got, " "), "w-b") != 2 {
		t.Errorf("started %v; want c1 first, and w-b twice: its try and the autopilot's one retry", got)
	}
	// w-a's chain (w-a → w-c) is longer than w-b's, so it was given its writer
	// first: w2, before w-b's first w3 (its retry is w5).
	if a := r.unitChild["w-a"]; a != "w2" {
		t.Errorf("w-a got %s; the longest chain goes first", a)
	}
	if b := r.unitChild["w-b"]; b == "w3" || b == "" {
		t.Errorf("w-b's last writer is %q; want a later one than its first try's w3: its retry", b)
	}
}

// After finish, nothing new starts.
func TestNothingStartsAfterFinish(t *testing.T) {
	r, _ := testRun(t)
	_, _ = act(t, r, map[string]any{"action": "plan", "units": fourUnits})
	if _, err := act(t, r, map[string]any{"action": "finish"}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r, map[string]any{"action": "spawn_writer", "unit": "c1"}); err == nil {
		t.Error("a writer started after finish")
	}
}

// THE MASTER CANNOT EDIT OR RUN A COMMAND: its role offers and allows only
// the read tools and swarm.
func TestTheMasterMayOnlyReadAndDelegate(t *testing.T) {
	for _, tool := range []string{"propose_edit", "propose_ast_edit", "run_command", "sandbox_exec", "delete_path",
		"move_path", "rename_symbol", "investigate", "web_fetch"} {
		if roleSwarmMaster.allowsBuiltinName(tool) {
			t.Errorf("the master may call %s", tool)
		}
	}
	for _, tool := range []string{"read_file", "grep", "swarm"} {
		if !roleSwarmMaster.allowsBuiltinName(tool) {
			t.Errorf("the master may not call %s", tool)
		}
	}
	if got := newSwarmRun(newSwarmSupervisor(context.Background()), newSwarmBudget(swarmAmount{Calls: 10, USD: 1}), newFakeHooks()).swarmTool().Tool.Name; got != "swarm" {
		t.Errorf("tool name %q", got)
	}
}

// A START THAT IS REFUSED READS THE BOARD UNDER ITS LOCK. The refusal names
// the unit being waited on and where it is, and used to look that up again
// after letting go of the lock, while a writer that had just ended was writing
// its own status: two uses of one map at once, which ends the daemon.
//
// Neuter check: word the refusal from r.status[d] after the unlock and this
// fails under -race every time.
func TestARefusedStartReadsTheStatusUnderTheLock(t *testing.T) {
	sup := newSwarmSupervisor(context.Background())
	defer sup.shutdown(nil)
	r := newSwarmRun(sup, newSwarmBudget(swarmAmount{Calls: 600, USD: 2}), newFakeHooks())
	r.mu.Lock()
	r.units = twoUnits
	r.status["c1"], r.status["w-a"] = unitRunning, unitPlanned
	r.childUnit["w1"], r.unitChild["c1"] = "c1", "w1"
	r.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 200 {
			r.observe(swarmEvent{Kind: string(stateFailed), Child: "w1"})
		}
	}()
	for range 200 {
		_, err := r.spawnWriter("w-a", "")
		if err == nil || !(strings.HasSuffix(err.Error(), "waits on c1, which is running") || strings.HasSuffix(err.Error(), "waits on c1, which is failed")) {
			t.Fatalf("got %v; want the refusal to name c1 and where it is", err)
		}
	}
	wg.Wait()
}
