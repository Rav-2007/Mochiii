package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mochiii/editapply"
	"mochiii/protocol"
)

// THE GOAL REVIEW CAN MAKE WHAT IT FINDS (round18-back Run 1, 2027-01-02): a
// master's plan missed two packages, the goal check found the gaps there, and
// the review could neither edit those files nor have its requests for them
// made. The review now owns what its gaps name, and no request made during the
// join is dropped.

// reviewRecordOf is the decisions of the latest swarm's record in srv's
// project, one a line.
func reviewRecordOf(t *testing.T, srv *Server) string {
	t.Helper()
	root, err := editapply.ResolveRealWorkspaceRoot(srv.workspace)
	if err != nil {
		t.Fatal(err)
	}
	l, err := loadSwarmLedger(root, protocol.TaskLatest)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, d := range l.Decisions {
		said = append(said, d.What)
	}
	return strings.Join(said, "\n")
}

// gapReachHooks are a test's fake hooks that answer gapPaths.
type gapReachHooks struct {
	*fakeHooks
	paths []string
	mu    sync.Mutex
	asked [][]string
}

func (h *gapReachHooks) gapPaths(gaps []string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, slices.Clone(gaps))
	return h.paths
}

// THE GAPS NAME PATHS THE MERGED WORK HOLDS: a file, folders, a file with its
// line, a new file in a folder that is there; never a path outside the
// project, in a hidden or protected folder, through a link or at one, in a
// folder that is not there, or a word that is no path; each once, and at most
// swarmMaxGapPaths.
//
// Neuter checks: drop hiddenOrProtected (.git/config and .github/ci.yml are
// kept); drop the present guard (the link server/ln.go is kept as a new file);
// drop the line suffix's removal (store/orders.go:54 is kept); drop the slash
// or dot a path word needs (worker is kept); drop the cap (30 are kept).
func TestTheGapsNamePathsTheMergedWorkHolds(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"worker/settlement.go": "package worker\n",
		"server/a.go":          "package server\n",
		"store/orders.go":      "package store\n",
		".git/config":          "x\n",
		".github/ci.yml":       "x\n",
	})
	gaps := []string{
		"worker/settlement.go: settlement must include on_hold",
		"server/ and store/: no changes to server or store code",
		"store/orders.go:54: PaidAt is reset",
		"`server/new_test.go`: a test is missing",
		"nowhere/x.go: no such folder",
		"../outside.go: outside the project",
		"/etc/passwd: absolute",
		".git/config: a protected folder",
		".github/ci.yml: a hidden folder",
		"The handler does not check it",
		"Settlement: a word, not a path",
		"worker: a folder named as a word",
		"worker/settlement.go: named twice",
	}
	if os.Symlink(t.TempDir(), filepath.Join(root, "link")) == nil &&
		os.Symlink(filepath.Join(root, "server", "a.go"), filepath.Join(root, "server", "ln.go")) == nil {
		gaps = append(gaps, "link/x.go: through a link", "server/ln.go: a link")
	} else {
		t.Log("no links here: the link cases are not run")
	}
	want := []string{"worker/settlement.go", "server", "store", "store/orders.go", "server/new_test.go"}
	if got := gapPathsIn(root, gaps); !slices.Equal(got, want) {
		t.Errorf("the gaps name %q; want %q", got, want)
	}
	var many []string
	for i := range 30 {
		many = append(many, fmt.Sprintf("f%d.go: missing", i))
	}
	if got := gapPathsIn(root, many); len(got) != swarmMaxGapPaths {
		t.Errorf("%d paths from 30 gaps; want at most %d", len(got), swarmMaxGapPaths)
	}
	if got := gapPathsIn(filepath.Join(root, "absent"), gaps); got != nil {
		t.Errorf("a copy that is gone gave %q", got)
	}
}

// THE GOAL REVIEW OWNS WHAT ITS GAPS NAME, after every file of the plan: a path
// a plan's folder covers already is not added twice, and the review's writer is
// told every file it may edit.
//
// Neuter check: drop the withGapPaths call in goalReviewUnit.
func TestTheGoalReviewOwnsWhatItsGapsName(t *testing.T) {
	r, h := testRun(t)
	r.rec = newSwarmRecorder(t.TempDir(), "make one errcode package and use it in all three places",
		swarmAmount{Calls: 600, USD: 2}, time.Now())
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	reach := &gapReachHooks{fakeHooks: h, paths: []string{"server", "api/a/x.go", "api/types.go", "store/orders.go"}}
	r.hooks = reach
	gaps := []string{"server/: no change there", "store/orders.go: PaidAt is reset"}
	iu, ok := r.goalReviewUnit(gaps, "")
	if !ok {
		t.Fatal("no review")
	}
	if got := strings.Join(iu.Owns, ","); got != "api/types.go,api/a,api/b,api/c,server,store/orders.go" {
		t.Errorf("the review owns %s; want the plan's files, then what the gaps name", got)
	}
	reach.mu.Lock()
	asked := slices.Clone(reach.asked)
	reach.mu.Unlock()
	if len(asked) != 1 || !slices.Equal(asked[0], gaps) {
		t.Errorf("asked for the gaps' paths with %q", asked)
	}
	if g := swarmWriterGoal(iu); !strings.Contains(g, "The files you may edit: api/types.go, api/a, api/b, api/c, server, store/orders.go") {
		t.Errorf("the review's writer is told:\n%s", g)
	}
}

// THROUGH THE JOIN: the goal check names a file no unit owned, and the goal
// review's edit of it is taken and offered.
//
// Neuter checks: drop the withGapPaths call in goalReviewUnit, or return nil
// from swarmWorkers.gapPaths (the edit is refused; b.txt stays "b").
func TestTheGoalReviewEditsAFileItsGapsName(t *testing.T) {
	units := []swarmUnit{{ID: "a", Title: "the a file", Kind: "edit", Owns: []string{"a.txt"}, Check: "grep -q a a.txt"}}
	m := newSwarmModel(t, units)
	m.script["a"] = editCheckFinish("a.txt", "a\n", "grep -q a a.txt")
	var goals []string
	var mu sync.Mutex
	review := integratorScript("b.txt", "b", "b reviewed", "grep -q a a.txt")
	m.script[swarmReviewID] = writerOrIntegrator(t, review, review, &goals, &mu)
	m.goalCheck = func([]byte) []string { return textSSE("GAPS\n- b.txt: b must say reviewed") }
	addr, srv, stages := swarmWriterServer(t, m.serve(t))
	writeTree(t, srv.workspace, map[string]string{"b.txt": "b\n"})

	res := runSwarmClient(t, addr, swarmGoal("write a.txt, and b.txt must say reviewed"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s (text %q)", res.done.Error, res.text)
	}
	if b := proposedPaths(res.done)["b.txt"]; b != "b reviewed\n" {
		t.Errorf("b.txt is offered as %q; want the review's change", b)
	}
	mu.Lock()
	got := slices.Clone(goals)
	mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], "b.txt") {
		t.Errorf("the review was told %q", got)
	}
	if left := copiesLeft(t, stages); len(left) != 0 {
		t.Errorf("left behind after the turn: %v", left)
	}
}

// THROUGH THE JOIN: the goal review asks for a change to a file its gaps do not
// name; once the review ends, an integrator makes it with the plan's check, and
// the record says so. What that integrator asks for in turn has no step left
// to make it, and the record names it.
//
// Neuter checks: drop the runLateRequests call after the goal review in
// joinAtEnd (c.txt stays "c"); drop the deferred noteRequestsLeft (the record
// does not name d.txt).
func TestTheGoalReviewsRequestIsMade(t *testing.T) {
	units := []swarmUnit{{ID: "a", Title: "the a file", Kind: "edit", Owns: []string{"a.txt"}, Check: "grep -q a a.txt"}}
	m := newSwarmModel(t, units)
	m.script["a"] = editCheckFinish("a.txt", "a\n", "grep -q a a.txt")
	blocked := toolCallSSE("x", "builtin__finish_task", `{"status":"blocked","summary":"stuck"}`)
	review := func(n int, _ []byte) []string {
		switch n {
		case 0:
			return swarmCall(t, "q", map[string]any{"action": "request_change", "path": "c.txt", "change": "c must say asked"})
		case 1:
			return toolCallSSE("c", "builtin__run_command", `{"command":"grep -q a a.txt"}`)
		case 2:
			return toolCallSSE("f", "builtin__finish_task", `{"status":"done","summary":"asked for c.txt"}`)
		}
		return blocked
	}
	m.script[swarmReviewID] = writerOrIntegrator(t, review, review, nil, nil)
	var goals []string
	var mu sync.Mutex
	requests := func(n int, _ []byte) []string {
		switch n {
		case 0:
			return swarmCall(t, "q2", map[string]any{"action": "request_change", "path": "d.txt", "change": "d as well"})
		case 1:
			return toolCallSSE("e", "builtin__propose_edit", `{"path":"c.txt","search":"c","replace":"c asked"}`)
		case 2:
			return toolCallSSE("c", "builtin__run_command", `{"command":"grep -q a a.txt"}`)
		case 3:
			return toolCallSSE("f", "builtin__finish_task", `{"status":"done","summary":"made c.txt"}`)
		}
		return blocked
	}
	m.script["requests"] = writerOrIntegrator(t, nil, requests, &goals, &mu)
	m.goalCheck = func([]byte) []string { return textSSE("GAPS\n- the c part: c must say asked") }
	addr, srv, _ := swarmWriterServer(t, m.serve(t))
	writeTree(t, srv.workspace, map[string]string{"c.txt": "c\n"})

	res := runSwarmClient(t, addr, swarmGoal("write a.txt, and c.txt must say asked"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s (text %q)", res.done.Error, res.text)
	}
	if c := proposedPaths(res.done)["c.txt"]; c != "c asked\n" {
		t.Errorf("c.txt is offered as %q; want the request made", c)
	}
	mu.Lock()
	got := slices.Clone(goals)
	mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], "c.txt (asked by i1") || !strings.Contains(got[0], "c must say asked") {
		t.Errorf("the requests' integrator was told %q", got)
	}
	record := reviewRecordOf(t, srv)
	for _, want := range []string{"the goal review asked for 1 change(s) in files it did not own",
		"1 request(s) were not made: d.txt"} {
		if !strings.Contains(record, want) {
			t.Errorf("the record does not say %q:\n%s", want, record)
		}
	}
}

// THROUGH THE JOIN: the whole check fails, and its repair asks for the change
// in a file it does not own instead of making it; an integrator makes the
// request before the check runs again, which then passes after one repair.
//
// Neuter check: drop the runLateRequests call after a repair in joinAtEnd (the
// check fails after two repairs).
func TestAWholeCheckRepairsRequestIsMadeBeforeTheCheckRunsAgain(t *testing.T) {
	// b's writer waits until the master has heard a's merge, which a lean
	// master hears only with its next decision (swarmlean.go).
	swarmLeanRuns = false
	t.Cleanup(func() { swarmLeanRuns = true })
	// b.txt starts as "none" (no "!" in a check: cmd.exe has none).
	const aCheck = "grep -q ok a.txt || grep -q none b.txt"
	const bCheck = "grep -q made b.txt"
	units := []swarmUnit{
		{ID: "a", Title: "the a file", Kind: "edit", Owns: []string{"a.txt"}, Check: aCheck},
		{ID: "b", Title: "the b file", Kind: "edit", Owns: []string{"b.txt"}, Check: bCheck},
	}
	m := newSwarmModel(t, units)
	repair := func(n int, _ []byte) []string {
		if n == 0 {
			return swarmCall(t, "q", map[string]any{"action": "request_change", "path": "b.txt", "change": "b.txt must say none as well as made"})
		}
		return toolCallSSE("x", "builtin__finish_task", `{"status":"blocked","summary":"asked for b.txt"}`)
	}
	m.script["a"] = writerOrIntegrator(t, editCheckFinish("a.txt", "a\n", aCheck), repair, nil, nil)
	b := integratorScript("b.txt", "none", "made", bCheck)
	m.script["b"] = func(n int, body []byte) []string {
		if n == 2 {
			for deadline := time.Now().Add(10 * time.Second); !strings.Contains(m.masterText(), "unit a done"); {
				if time.Now().After(deadline) {
					t.Error("unit a was never merged")
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		return b(n, body)
	}
	var goals []string
	var mu sync.Mutex
	m.script["requests"] = writerOrIntegrator(t, nil, integratorScript("b.txt", "made", "made none", aCheck+" && "+bCheck), &goals, &mu)
	addr, srv, _ := swarmWriterServer(t, m.serve(t))
	if err := os.WriteFile(filepath.Join(srv.workspace, "b.txt"), []byte("none\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := runSwarmClient(t, addr, swarmGoal("a and b"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s (text %q)", res.done.Error, res.text)
	}
	if wc := res.done.WorkingCopy; wc == nil || !wc.Passed {
		t.Errorf("the whole check: %+v; want passed", wc)
	}
	if record := reviewRecordOf(t, srv); !strings.Contains(record, "the whole check passed (1 repair(s))") ||
		!strings.Contains(record, "asked for 1 change(s) in files it did not own") {
		t.Errorf("the record does not say the repair's request was made, then the check passed after one repair:\n%s", record)
	}
	if got := proposedPaths(res.done)["b.txt"]; got != "made none\n" {
		t.Errorf("b.txt is offered as %q; want the repair's request made", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(goals) != 1 || !strings.Contains(goals[0], "b.txt must say none") {
		t.Errorf("the requests' integrator was told %q", goals)
	}
}

// A REQUEST NO STEP MADE IS IN THE RECORD, each path once; none, no word.
func TestARequestNoStepMadeIsInTheRecord(t *testing.T) {
	r, _ := testRun(t)
	r.rec = newSwarmRecorder(t.TempDir(), "goal", swarmAmount{Calls: 600, USD: 2}, time.Now())
	r.noteRequestsLeft()
	if strings.Contains(decisionsOf(r), "were not made") {
		t.Error("a note with no request left")
	}
	r.mu.Lock()
	r.requests = []swarmRequest{{Child: "i2", Path: "b.txt", Change: "x"}, {Child: "i2", Path: "b.txt", Change: "y"},
		{Child: "i3", Path: "c.txt", Change: "z"}}
	r.mu.Unlock()
	r.noteRequestsLeft()
	if !strings.Contains(decisionsOf(r), "3 request(s) were not made: b.txt, c.txt") {
		t.Errorf("the record says:\n%s", decisionsOf(r))
	}
}
