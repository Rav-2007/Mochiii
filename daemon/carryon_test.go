package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"mochiii/protocol"
)

// A turn that runs out of steps while working says a new turn can carry it
// on, end to end through the loop: what the terminal reads to carry on by
// itself (clients/tui/carryon.go). Neuter carryable's mark and this fails.
func TestAStepLimitStopIsContinuable(t *testing.T) {
	steps := make([][]string, 0, 10)
	for i := range 10 {
		steps = append(steps, toolCallSSE(fmt.Sprint("c", i), "builtin__read_file", fmt.Sprintf(`{"path":"f%d.txt"}`, i)))
	}
	base, _, _ := agentUpstream(t, steps...)
	s := loopServer(t, base, MCPConfig{
		Enabled: true,
		Builtin: MCPBuiltinConfig{Tools: map[string]string{"read_file": PolicyAllow}},
		Budget:  MCPBudgetConfig{MaxIterations: 3},
	})
	for i := range 10 {
		if err := os.WriteFile(fmt.Sprintf("%s/f%d.txt", s.workspace, i), []byte(fmt.Sprint("file ", i)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	res, _, err := runLoop(t, s)
	if err != nil {
		t.Fatalf("a budget stop must not be an error: %v", err)
	}
	if res.Incomplete == nil || res.Incomplete.Reason != protocol.IncompleteAgentBudget {
		t.Fatalf("Incomplete = %+v, want an agent-budget stop", res.Incomplete)
	}
	if !res.Incomplete.Continuable {
		t.Errorf("a working turn stopped at its step limit was not marked continuable: %+v", res.Incomplete)
	}
}

// Only a size limit in an ordinary turn that has done work is marked. Each
// case here would go wrong carried on: the same circle again, a limit that is
// the person's to lift, a mode the next turn would not keep.
func TestCarryableMarksOnlySizeStopsOfOrdinaryTurns(t *testing.T) {
	s := &Server{logger: quietLogger()}
	working := func() *agentTurn { return &agentTurn{calls: 4, mode: "auto"} }
	budgetStop := func() *protocol.IncompleteInfo {
		return &protocol.IncompleteInfo{Reason: protocol.IncompleteAgentBudget, Detail: "ran out of time"}
	}
	cases := []struct {
		name string
		turn *agentTurn
		bud  budget
		stop *protocol.IncompleteInfo
		want bool
	}{
		{"an ordinary turn", working(), budget{}, budgetStop(), true},
		{"no mode at all", &agentTurn{calls: 4}, budget{}, budgetStop(), true},
		{"VS Code's manual mode", &agentTurn{calls: 4, mode: "manual"}, budget{}, budgetStop(), true},
		{"plan mode", &agentTurn{calls: 4, mode: "plan"}, budget{}, budgetStop(), false},
		{"a spec build", &agentTurn{calls: 4, mode: "build"}, budget{}, budgetStop(), false},
		{"a long task's mode", &agentTurn{calls: 4, mode: "fix"}, budget{}, budgetStop(), false},
		{"no step taken", &agentTurn{mode: "auto"}, budget{}, budgetStop(), false},
		{"going in circles", &agentTurn{calls: 4, mode: "auto", repeats: maxIdenticalRepeats}, budget{}, budgetStop(), false},
		{"finding nothing new", &agentTurn{calls: 4, mode: "auto", stall: stallStopAt}, budget{}, budgetStop(), false},
		{"a long task's segment", working(), budget{segment: true}, budgetStop(), false},
		{"a pipeline phase's share", working(), budget{deadlineIsPhaseShare: true}, budgetStop(), false},
		{"a spending limit reached", working(), budget{spend: func() *spendStop { return &spendStop{which: "day"} }}, budgetStop(), false},
		{"a stop the user made", working(), budget{}, &protocol.IncompleteInfo{Reason: protocol.IncompleteUserCancelled}, false},
		{"a provider failure", working(), budget{}, &protocol.IncompleteInfo{Reason: protocol.IncompleteProviderError}, false},
	}
	for _, c := range cases {
		got := s.carryable(c.turn, c.bud, c.stop)
		if got.Continuable != c.want {
			t.Errorf("%s: Continuable = %v, want %v", c.name, got.Continuable, c.want)
		}
	}
	if s.carryable(working(), budget{}, nil) != nil {
		t.Error("no stop became a stop")
	}
}

// Time spent waiting out a rate limit is given back to the turn, as an
// approval's is: the turn whose deadline it would have passed carries on,
// and the notice the user sees still fires. Neuter stopCheck's give-back and
// this fails.
func TestARateLimitWaitIsGivenBackToTheTurn(t *testing.T) {
	s := &Server{logger: quietLogger()}
	var shown time.Duration
	ctx := withWaitCredit(withRetryNotice(context.Background(), func(w time.Duration) { shown += w }))
	notice := ctx.Value(retryNoticeKey{}).(func(time.Duration)) // what streamWithRetry calls
	notice(90 * time.Second)
	if shown != 90*time.Second {
		t.Errorf("the user's countdown notice was not passed on: %s", shown)
	}

	before := time.Now().Add(10 * time.Second)
	bud := resolveBudget(MCPBudgetConfig{}, time.Now())
	bud.deadline = before.Add(-20 * time.Second) // already past
	if stop := s.stopCheck(ctx, &agentTurn{iteration: 1, calls: 1}, &bud); stop != nil {
		t.Fatalf("a turn given back its 90 s of waiting stopped anyway: %+v", stop)
	}
	if !bud.deadline.After(before.Add(50 * time.Second)) {
		t.Errorf("deadline moved to %s, want about 90 s later", time.Until(bud.deadline).Round(time.Second))
	}
	// Taken once: the next check does not give the same wait back again.
	moved := bud.deadline
	_ = s.stopCheck(ctx, &agentTurn{iteration: 2, calls: 2}, &bud)
	if !bud.deadline.Equal(moved) {
		t.Error("the same wait was given back twice")
	}

	// A long task's segment runs on its run's deadline, which this leaves alone.
	notice(time.Minute)
	seg := budget{segment: true, maxIterations: 10, deadline: time.Now().Add(time.Hour)}
	was := seg.deadline
	_ = s.stopCheck(ctx, &agentTurn{iteration: 1, calls: 1}, &seg)
	if !seg.deadline.Equal(was) {
		t.Error("a segment's deadline was moved")
	}
}

// A context without the counter -- a test, a path that never set it -- gives
// nothing back and does not fail.
func TestNoWaitCreditIsNothing(t *testing.T) {
	if got := takeWaitCredit(context.Background()); got != 0 {
		t.Errorf("takeWaitCredit = %s on a bare context", got)
	}
}

// A busy provider waited out by patience.go is given back to an ordinary
// turn's time; a long task's segment keeps its run's deadline.
func TestAPatienceWaitIsGivenBackToTheTurn(t *testing.T) {
	prev := providerWaitBase
	providerWaitBase = 20 * time.Millisecond
	t.Cleanup(func() { providerWaitBase = prev })
	s := &Server{cfg: &Config{}, logger: quietLogger()}
	limited := &ModelError{Class: ClassRateLimited}

	bud := &budget{deadline: time.Now().Add(time.Hour)}
	was := bud.deadline
	if !s.waitOutProvider(context.Background(), &agentTurn{calls: 2, toolNames: []string{"builtin__read_file"}}, bud, limited, "", nil) {
		t.Fatal("did not wait")
	}
	if got := bud.deadline.Sub(was); got != providerWaitBase {
		t.Errorf("the turn's deadline moved by %s, want the %s waited", got, providerWaitBase)
	}

	seg := &budget{segment: true, deadline: time.Now().Add(time.Hour)}
	was = seg.deadline
	if !s.waitOutProvider(context.Background(), &agentTurn{calls: 2, toolNames: []string{"builtin__read_file"}}, seg, limited, "", nil) {
		t.Fatal("a segment did not wait")
	}
	if !seg.deadline.Equal(was) {
		t.Error("a segment's run deadline was moved")
	}
}
