package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// A SWARM CUT OFF COMES BACK WITH ONE YES (swarmresume.go). That a whole resumed
// swarm asks nothing is held in resumeMergedWork (swarmwriter_test.go), over the
// socket with real writers; here is what the yes does not cover, when there is
// none, and how the swarm is offered.

func stepSaid(acts []protocol.ToolActivity, prefix string) string {
	for _, a := range acts {
		if a.Phase == protocol.ToolPhaseStep && strings.HasPrefix(a.Tool, prefix) {
			return a.Tool
		}
	}
	return ""
}

// cutSwarm saves a swarm in state, last saved at updated: one unit of three done.
func cutSwarm(t *testing.T, root, state string, updated time.Time) *swarmLedger {
	t.Helper()
	l := &swarmLedger{Version: swarmLedgerVersion, ID: newTaskID(updated), Workspace: root, Goal: "add user accounts",
		Total: swarmAmount{Calls: 600, USD: 0.5}, State: state, Created: updated.Add(-time.Hour), Updated: updated,
		Units: []swarmUnit{
			{ID: "m1", Title: "the model", Kind: "edit", Goal: "g", Owns: []string{"model"}, Check: "true"},
			{ID: "a1", Title: "the API", Kind: "edit", Goal: "g", Owns: []string{"api"}, Check: "true"},
			{ID: "t1", Title: "the tests", Kind: "edit", Goal: "g", Owns: []string{"tests"}, Check: "true"},
		},
		Status: map[string]unitStatus{"m1": unitDone, "a1": unitRunning, "t1": unitPlanned},
		Spent:  map[string]swarmAmount{"writers": {Calls: 10, USD: 0.19}}}
	saveSwarm(t, l)
	return l
}

func saveSwarm(t *testing.T, l *swarmLedger) {
	t.Helper()
	rec := recorderFor(l)
	c := *l
	c.seq = 1
	if err := rec.writeLedger(&c); err != nil {
		t.Fatal(err)
	}
}

// resumedOn resumes l as runSwarmTurn does, over rig, for a connection's ctx.
func resumedOn(t *testing.T, rig *swarmRig, ctx context.Context, l *swarmLedger) {
	t.Helper()
	sup := newSwarmSupervisor(ctx)
	t.Cleanup(func() { sup.shutdown(nil) })
	r, _, err := resumeSwarm(l, sup, newFakeHooks())
	if err != nil {
		t.Fatal(err)
	}
	(&swarmTurn{q: rig.q}).resumeGranted(ctx, r)
}

// THE RESUME'S YES IS THE PLAN CARD'S YES AND NO WIDER: an ordinary call is
// answered by it; a credential, a delete or an account still asks, and so does a
// plan the master makes after it. What it covers is said first.
func TestAResumeGrantsWhatThePlanCardDidAndNoMore(t *testing.T) {
	stateIn(t)
	l := cutSwarm(t, t.TempDir(), swarmStateRunning, time.Now())
	rig := newSwarmRig(t, 2*time.Second, nil)
	client := startSwarmClient(rig.client, fixed(0), answerYes)
	resumedOn(t, rig, rig.ctx, l)

	ask := func(auto *protocol.AutoVerdict, plan *protocol.SwarmPlan) bool {
		req := approvalRequest("call_0", `{"command":"go test ./..."}`)
		req.Auto, req.SwarmPlan = auto, plan
		d := rig.q.forWorker("w1").Ask(rig.ctx, req)
		if !d.approved() {
			t.Fatalf("not approved: %+v", d)
		}
		return !d.SwarmGrant
	}
	for name, c := range map[string]struct {
		asked, want bool
	}{
		"an ordinary command": {ask(&protocol.AutoVerdict{}, nil), false},
		"a key":               {ask(&protocol.AutoVerdict{Asks: autoAsksKey}, nil), true},
		"a delete":            {ask(&protocol.AutoVerdict{Asks: autoAsksDestroys}, nil), true},
		"no verdict":          {ask(nil, nil), true},
		"a new plan":          {ask(&protocol.AutoVerdict{}, &protocol.SwarmPlan{}), true},
	} {
		if c.asked != c.want {
			t.Errorf("%s: the person was asked %v, want %v", name, c.asked, c.want)
		}
	}
	msgs := client.messages()
	if len(msgs) == 0 || msgs[0].ToolActivity == nil || msgs[0].ToolActivity.Tool !=
		"resuming: 1 done (kept) · 2 to do: the API, the tests · $0.31 of $0.50 left. "+protocol.SwarmGrantLine {
		t.Errorf("first said: %+v", msgs)
	}
}

// A SWARM CUT OFF BEFORE ITS PLAN WAS APPROVED IS NOT GRANTED: nobody ever said
// yes to its work, so its plan card comes as in a new swarm.
func TestAResumeWithNoApprovedPlanGrantsNothing(t *testing.T) {
	stateIn(t)
	l := cutSwarm(t, t.TempDir(), swarmStateStopped, time.Now())
	l.Units, l.Status = nil, nil
	rig := newSwarmRig(t, 2*time.Second, nil)
	resumedOn(t, rig, rig.ctx, l)
	if g := rig.q.grant.Load(); g != nil {
		t.Errorf("a swarm with no plan was granted: %+v", *g)
	}
}

// AN UNATTENDED RESUME LEAVES TO ITS FLAGS what an unattended swarm does.
func TestAnUnattendedResumeStillLeavesCommandsToItsFlags(t *testing.T) {
	stateIn(t)
	l := cutSwarm(t, t.TempDir(), swarmStateRunning, time.Now())
	rig := newSwarmRig(t, 2*time.Second, nil)
	startSwarmClient(rig.client, fixed(0), answerYes)
	resumedOn(t, rig, withConnFlags(rig.ctx, protocol.HandshakeRequest{Capabilities: []string{protocol.CapUnattended}}), l)
	command := approvalRequest("call_0", `{"command":"go test ./..."}`)
	command.Auto, command.ExecutesCode = &protocol.AutoVerdict{}, true
	if rig.q.grant.Load().covers(command) {
		t.Error("the grant answered a command that --allow decides")
	}
	command.ExecutesCode, command.Lane = false, protocol.LaneFirstParty
	if !rig.q.grant.Load().covers(command) {
		t.Error("the grant did not answer a call that --allow says nothing of")
	}
}

// ONE RUN OF A SWARM AT A TIME: a resume of one that is running is refused before
// any model is called, a resume of one that is stopping waits for it, and another
// swarm's run is no reason to refuse.
func TestASwarmThatIsRunningIsNotResumedAgain(t *testing.T) {
	_, srv, root := offerServer(t)
	l := cutSwarm(t, root, swarmStateRunning, time.Now())
	wait := swarmStoppingWait
	swarmStoppingWait = 100 * time.Millisecond
	t.Cleanup(func() { swarmStoppingWait = wait })

	sup := newSwarmSupervisor(context.Background())
	run := newSwarmRun(sup, newSwarmBudget(l.Total), newFakeHooks())
	run.rec = recorderFor(l)
	unregister := registerRunningSwarm(root, run, nil)
	t.Cleanup(unregister)

	if err := swarmFree(context.Background(), root, newTaskID(time.Now())); err != nil {
		t.Errorf("another swarm's run refused it: %v", err)
	}
	withSwarmHooks(t, newFakeHooks())
	req := protocol.PromptRequest{Prompt: "/swarm resume"}
	req.SwarmAction, req.SwarmID = protocol.SwarmActionResume, protocol.SwarmLatest
	var out strings.Builder
	hs := protocol.HandshakeRequest{Capabilities: swarmCaps}
	if !srv.serveSwarmAction(context.Background(), json.NewEncoder(&out), req, hs) || !strings.Contains(out.String(), "is running now, in another terminal") {
		t.Errorf("a second resume was answered %q", out.String())
	}
	if o := srv.swarmOffer(askingSwarm, time.Now()); o != nil {
		t.Errorf("a running swarm was offered: %+v", o)
	}

	sup.shutdown(nil) // its terminal went away
	if err := swarmFree(context.Background(), root, l.ID); err == nil || !strings.Contains(err.Error(), "still stopping") {
		t.Errorf("one that never ends: %v", err)
	}
	swarmStoppingWait = 10 * time.Second
	time.AfterFunc(100*time.Millisecond, unregister)
	if err := swarmFree(context.Background(), root, l.ID); err != nil {
		t.Errorf("one that ended while the resume waited: %v", err)
	}
}

var askingSwarm = protocol.HandshakeRequest{Capabilities: []string{protocol.CapSwarmOffer}}

// WHICH SWARM IS OFFERED, AND WHEN: one interrupted or stopped, once per
// interruption, for seven days, and only to a client that asks. One that ended by
// itself is not.
func TestACutOffSwarmIsOfferedOnce(t *testing.T) {
	_, srv, root := offerServer(t)
	now := time.Now()
	if o := srv.swarmOffer(askingSwarm, now); o != nil {
		t.Fatalf("offered with none saved: %+v", o)
	}
	l := cutSwarm(t, root, swarmStateRunning, now.Add(-2*time.Hour))
	if o := srv.swarmOffer(protocol.HandshakeRequest{}, now); o != nil {
		t.Errorf("offered to a client that did not ask: %+v", o)
	}
	o := srv.handshakeExtras(askingSwarm).SwarmOffer
	if o == nil {
		t.Fatal("an interrupted swarm was not offered")
	}
	want := protocol.SwarmOffer{ID: l.ID, Goal: "add user accounts", Interrupted: true, Done: 1, Units: 3}
	got := *o
	got.Updated = time.Time{}
	if got != want || !o.Updated.Equal(l.Updated) {
		t.Errorf("offer = %+v, want %+v at %v", *o, want, l.Updated)
	}
	if again := srv.swarmOffer(askingSwarm, now); again != nil {
		t.Errorf("offered twice for one interruption: %+v", again)
	}

	for _, c := range []struct {
		name, state, detail  string
		age                  time.Duration
		offered, interrupted bool
	}{
		{"cut off again", swarmStateRunning, "", time.Minute, true, true},
		{"stopped", swarmStateStopped, "context canceled", 50 * time.Second, true, false},
		{"stopped by a shutdown", swarmStateStopped, swarmInterruptedStop, 40 * time.Second, true, true},
		{"finished", swarmStateFinished, "", 30 * time.Second, false, false},
		{"failed", swarmStateFailed, "", 20 * time.Second, false, false},
		{"eight days old", swarmStateRunning, "", 8 * 24 * time.Hour, false, false},
	} {
		l.State, l.Detail, l.Updated = c.state, c.detail, now.Add(-c.age)
		saveSwarm(t, l)
		o := srv.swarmOffer(askingSwarm, now)
		if (o != nil) != c.offered || o != nil && o.Interrupted != c.interrupted {
			t.Errorf("%s: offer %+v, want offered %v, interrupted %v", c.name, o, c.offered, c.interrupted)
		}
	}

	dir, _ := swarmDir(root, l.ID)
	if err := os.WriteFile(dir+"/ledger.json", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o := srv.swarmOffer(askingSwarm, now); o != nil {
		t.Errorf("a damaged ledger was offered: %+v", o)
	}
}

// A SHUTDOWN IS NOT THE PERSON: a swarm it cuts is recorded as interrupted, one
// whose client went away is not. And a review never calls a cut-off swarm running.
func TestAShutdownMidSwarmIsRecordedAsInterrupted(t *testing.T) {
	stateIn(t)
	for _, down := range []bool{true, false} {
		s, _ := swarmServer(t)
		shutdown, begin := context.WithCancel(context.Background())
		defer begin()
		s.shutdownCtx = shutdown
		ctx, leave := context.WithCancel(shutdown)
		defer leave()
		r, _, _ := recordedRun(t)
		if down {
			begin()
		} else {
			leave()
		}
		s.recordOutcome(ctx, r, ctx.Err())
		if l := saved(t, r); l.State != swarmStateStopped || (l.Detail == swarmInterruptedStop) != down {
			t.Errorf("shutdown %v: saved %s (%q)", down, l.State, l.Detail)
		}
	}
	l := cutSwarm(t, t.TempDir(), swarmStateRunning, time.Now())
	if got := swarmStandsAs(l.Workspace, l); got != "interrupted" {
		t.Errorf("a cut-off swarm stands as %q", got)
	}
}

// A UNIT THE STOP CAUGHT BEFORE IT STARTED IS STILL TO DO, not failed: nothing was
// tried, and a resume runs it. FOUND 2026-12-30 by CI on Windows: a stop between
// one unit's end and the next one's start recorded that next unit as failed.
func TestAUnitTheStopKeptFromStartingIsStillToDo(t *testing.T) {
	r, h, stop := recordedRun(t)
	if _, err := act(t, r, map[string]any{"action": "plan", "units": fourUnits}); err != nil {
		t.Fatal(err)
	}
	stop()
	r.startUnits([]string{"c1"})
	if l := saved(t, r); l.Status["c1"] != unitPlanned || l.Attempts["c1"] != 0 {
		t.Errorf("c1 is %s after %d tries, want planned and none: %s", l.Status["c1"], l.Attempts["c1"], lastDecision(l))
	}
	if n := len(h.startedUnits()); n != 0 {
		t.Errorf("%d writer(s) started in a swarm that was stopping", n)
	}
}
