package tui

import (
	"strings"
	"testing"

	"mochiii/protocol"
)

// What is a steering command, and what is a goal that begins with a steering
// word.
func TestSteeringCommandsAreToldFromGoals(t *testing.T) {
	for _, c := range []struct {
		raw, verb, rest string
		ok              bool
	}{
		{"/swarm tell w2 use int32 for the status", "tell", "w2 use int32 for the status", true},
		{"/swarm stop W2", "stop", "W2", true},
		{"/swarm stop all", "stop", "all", true},
		{"/swarm restart r1", "restart", "r1", true},
		{"/swarm tell", "tell", "", true},              // its usage is said
		{"/swarm stop master", "stop", "master", true}, // refused by name, not run as a goal
		{"/swarm stop the flaky tests", "", "", false},
		{"/swarm tell the docs about retries", "", "", false},
		{"/swarm restart all", "", "", false}, // only stop takes all
		{"/swarm add retries", "", "", false},
		{"/task tell w2 hi", "", "", false},
	} {
		verb, rest, ok := steerCommand(c.raw)
		if ok != c.ok || (ok && (verb != c.verb || rest != c.rest)) {
			t.Errorf("%q = %q %q %v; want %q %q %v", c.raw, verb, rest, ok, c.verb, c.rest, c.ok)
		}
	}
}

// A steering command written wrong is answered here, sending nothing; one
// written right is not taken as a goal.
func TestSteeringCommandsAnsweredHere(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{"/swarm tell", "usage: /swarm tell <worker> <text>"},
		{"/swarm tell w2", "usage: /swarm tell <worker> <text>"},
		{"/swarm stop", "usage: /swarm stop <worker>"},
		{"/swarm stop master", "a writer or reader"},
		{"/swarm restart w2 now please", "nothing after the worker's name"},
	} {
		t.Run(c.raw, func(t *testing.T) {
			m, cmd := pressEnter(typeText(newTestModel(), c.raw))
			if cmd != nil {
				t.Fatalf("%q sent something", c.raw)
			}
			if m.turnInFlight() {
				t.Fatalf("%q started a turn", c.raw)
			}
			if last := m.turns[len(m.turns)-1]; !strings.Contains(last.text, c.want) {
				t.Errorf("%q answered %q, want it to contain %q", c.raw, last.text, c.want)
			}
		})
	}
	// A goal that begins with a steering word is a goal.
	if _, req := typedRequest(t, newTestModel(), "/swarm stop the flaky tests"); !req.Swarm || req.SwarmAction != "" ||
		req.Prompt != "stop the flaky tests" {
		t.Errorf("a goal beginning with stop went as %+v", req)
	}
}

// WHILE A SWARM RUNS, a steering command goes at once, on a connection of its
// own -- it is not queued behind the swarm's turn -- carries the worker and the
// words, and what the daemon said is shown in the chat.
func TestASteeringCommandGoesAtOnceWhileASwarmRuns(t *testing.T) {
	got := fakeDaemonForBudget(t, nil, protocol.TokenResponse{Done: true, Token: "w2 reads this at its next segment."})
	m := swarmTurn()
	m, cmd := pressEnter(typeText(m, "/swarm tell W2 use int32 for the status"))
	if len(m.queue.items) != 0 {
		t.Fatalf("the steering command was queued behind the swarm: %d waiting", len(m.queue.items))
	}
	if cmd == nil {
		t.Fatal("nothing was sent")
	}
	msg := cmd()
	req := <-got
	if req.SwarmAction != protocol.SwarmActionTell || req.SwarmChild != "w2" || req.SwarmText != "use int32 for the status" ||
		req.Swarm || req.Mode != "" {
		t.Errorf("the request was %+v", req)
	}
	next, _ := m.Update(msg)
	m = next.(chatModel)
	if last := m.turns[len(m.turns)-1].text; !strings.Contains(last, "/swarm tell W2 use int32 for the status — w2 reads this") {
		t.Errorf("the answer was shown as %q", last)
	}
	if !m.swarm.active || !m.turnInFlight() {
		t.Error("the steering answer ended the swarm's turn")
	}
}

// A refusal is shown as not done, with the daemon's reason.
func TestARefusedSteeringCommandSaysWhy(t *testing.T) {
	fakeDaemonForBudget(t, nil, protocol.TokenResponse{Done: true, Error: "swarm: no swarm is running in this workspace"})
	m, cmd := pressEnter(typeText(newTestModel(), "/swarm stop all"))
	if cmd == nil {
		t.Fatal("nothing was sent")
	}
	next, _ := m.Update(cmd())
	m = next.(chatModel)
	if last := m.turns[len(m.turns)-1].text; !strings.Contains(last, "/swarm stop all — not done: no swarm is running in this workspace") {
		t.Errorf("the refusal was shown as %q", last)
	}
}

// /swarm race <goal> asks for a race; "race condition" begins a goal.
func TestTheRaceCommandReachesTheWire(t *testing.T) {
	for _, c := range []struct {
		raw, prompt string
		race        bool
	}{
		{"/swarm race the total is wrong after a refund", "the total is wrong after a refund", true},
		{"/swarm race condition in the cache", "race condition in the cache", false},
		{"/swarm race conditions when two writers save", "race conditions when two writers save", false},
	} {
		_, req := typedRequest(t, newTestModel(), c.raw)
		if !req.Swarm || req.SwarmRace != c.race || req.Prompt != c.prompt || req.SwarmAction != "" {
			t.Errorf("%q went as swarm %v, race %v, prompt %q, action %q", c.raw, req.Swarm, req.SwarmRace, req.Prompt, req.SwarmAction)
		}
	}
	m, cmd := pressEnter(typeText(newTestModel(), "/swarm race"))
	if cmd != nil || !strings.Contains(m.turns[len(m.turns)-1].text, "usage: /swarm race <goal>") {
		t.Errorf("/swarm race alone answered %q", m.turns[len(m.turns)-1].text)
	}
}
