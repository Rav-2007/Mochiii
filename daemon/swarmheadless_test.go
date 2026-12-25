package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// A HEADLESS SWARM, OVER THE REAL SOCKET: an unattended client is shown no
// plan card -- every plan is taken -- and the swarm grant answers the calls it
// covers, but never what a headless run's --allow decides: every command still
// comes to the client, named for its worker. The client refuses one (a writer
// reading .env), and only that call is told no: both units finish and reach
// the review.
func TestAHeadlessSwarmAsksNothingTheGrantCovers(t *testing.T) {
	requireWorkingSandbox(t) // the units' checks run in sandbox_exec, for real
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed; the units' checks need it")
	}
	units := []swarmUnit{
		{ID: "a1", Title: "one", Kind: "edit", Owns: []string{"one.txt"}, Check: "make -s one"},
		{ID: "b1", Title: "two", Kind: "edit", Owns: []string{"two.txt"}, Check: "make -s two"},
	}
	m := newSwarmModel(t, units)
	m.script["a1"] = func(n int, _ []byte) []string {
		switch n {
		case 0:
			return toolCallSSE("s", "builtin__sandbox_exec", `{"command":"cat .env"}`)
		case 1:
			return workSteps("one.txt", `one\n`, "")(0)
		case 2:
			return textSSE("HANDOFF: edited; check next.") // a segment is two calls (steerServerWith)
		}
		return confinedSteps("", "", "make -s one")(n - 2)
	}
	m.script["b1"] = func(n int, _ []byte) []string { return confinedSteps("two.txt", `two\n`, "make -s two")(n) }
	addr, srv := steerServerWith(t, m, nil)
	// The units' checks are ones sandbox_exec runs: an unattended swarm's
	// plan may name no other (unattendedCheckRefusal).
	if err := os.WriteFile(filepath.Join(srv.workspace, "Makefile"),
		[]byte("one:\n\tgrep -q one one.txt\ntwo:\n\tgrep -q two two.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	caps := append([]string{protocol.CapUnattended}, swarmCaps...)
	enc, dec, conn := swarmRequestClient(t, addr, swarmGoal("write both files"), caps)
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	var asked []protocol.ToolApprovalRequest
	var done protocol.TokenResponse
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("reading the turn: %v", err)
		}
		if q := msg.ToolApproval; q != nil {
			// As `mochiii --swarm --allow run` answers: a confined command
			// yes; here, the .env read no.
			asked = append(asked, *q)
			yes := q.Tool == "sandbox_exec" && q.Confined && !strings.Contains(q.Arguments, ".env")
			decision := protocol.ApprovalDeny
			if yes {
				decision = protocol.ApprovalApprove
			}
			_ = enc.Encode(protocol.ToolApprovalResponse{ProtocolVersion: protocol.ProtocolVersion, Approval: yes,
				CallID: q.CallID, ArgumentsSHA256: q.ArgumentsSHA256, Decision: decision})
		}
		if msg.Done {
			done = msg
			break
		}
	}
	if done.Error != "" {
		t.Fatalf("the turn failed: %s", done.Error)
	}
	for _, q := range asked {
		if q.SwarmPlan != nil {
			t.Errorf("an unattended swarm was shown a plan card: %+v", q.SwarmPlan)
		}
	}
	// Only what --allow decides reaches the client -- every command, each
	// named for its worker -- and nothing the grant covers (edits, finishing).
	env := 0
	for _, q := range asked {
		if q.Tool != "sandbox_exec" || q.Agent == "" {
			t.Errorf("the client was asked about %s (worker %q): the grant covers it, or --allow should decide it", q.Tool, q.Agent)
		}
		if strings.Contains(q.Arguments, ".env") {
			env++
		}
	}
	if env != 1 || len(asked) != 3 {
		t.Fatalf("the client was asked %d question(s), %d about .env; want the .env read and the two checks", len(asked), env)
	}
	got := proposedPaths(done)
	if !strings.Contains(got["one.txt"], "one") || !strings.Contains(got["two.txt"], "two") {
		t.Errorf("a refused question stopped more than that call: %v", got)
	}
}

// confinedSteps is workSteps for an unattended writer, which is never offered
// run_command (headless.go): its check runs in the sandbox.
func confinedSteps(path, content, check string) func(int) []string {
	return func(n int) []string {
		if n == 1 {
			return toolCallSSE("c", "builtin__sandbox_exec", `{"command":"`+check+`"}`)
		}
		return workSteps(path, content, check)(n)
	}
}

// AN UNATTENDED PLAN NAMES CHECKS THE SANDBOX RUNS: its writers are never
// offered run_command, so a unit whose check sandbox_exec would refuse could
// never be done. The master is told so before it plans, a plan naming such a
// check is refused with why, and nothing starts.
func TestAnUnattendedPlanNeedsChecksTheSandboxRuns(t *testing.T) {
	units := []swarmUnit{{ID: "a1", Title: "one", Kind: "edit", Owns: []string{"one.txt"}, Check: "grep -q one one.txt"}}
	m := newSwarmModel(t, units)
	m.master = func(n int, last string) []string {
		if n == 1 {
			return textSSE("Stopping: " + last)
		}
		return nil
	}
	addr := steerServer(t, m)
	caps := append([]string{protocol.CapUnattended}, swarmCaps...)
	enc, dec, conn := swarmRequestClient(t, addr, swarmGoal("write the file"), caps)
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("reading the turn: %v", err)
		}
		if q := msg.ToolApproval; q != nil {
			t.Errorf("an unattended swarm asked about %s", q.Tool)
			_ = enc.Encode(protocol.ToolApprovalResponse{ProtocolVersion: protocol.ProtocolVersion, Approval: false,
				CallID: q.CallID, ArgumentsSHA256: q.ArgumentsSHA256, Decision: protocol.ApprovalDeny})
		}
		if msg.Done {
			break
		}
	}
	text := m.masterText()
	if !strings.Contains(text, "This swarm runs unattended") {
		t.Error("the master was not told an unattended swarm's checks run in the sandbox")
	}
	if !strings.Contains(text, "plan refused: unit a1: its check `grep -q one one.txt` cannot run unattended") {
		t.Errorf("a plan naming a check the sandbox refuses was not refused with why:\n%s", text[max(0, len(text)-2000):])
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.unitOf) != 0 {
		t.Errorf("a writer started on a refused plan: %v", m.unitOf)
	}
}

// The check rule is the sandbox's own, and only for an unattended swarm.
func TestUnattendedCheckRefusalIsTheSandboxsRule(t *testing.T) {
	_, srv := steerServerWith(t, newSwarmModel(t, nil), nil)
	if unattendedCheckRefusal(context.Background(), srv) != nil {
		t.Fatal("a swarm a person watches has a check refusal: its writers may run any check with run_command")
	}
	refuse := unattendedCheckRefusal(context.WithValue(context.Background(), connFlagsKey{}, connFlags{unattended: true}), srv)
	for check, ok := range map[string]bool{
		"go test ./...": true, "make -s one": true, `npm test -- --grep "a b"`: true,
		"grep -q one one.txt": false, "make && make test": false, "": false, "cd sub": false,
	} {
		if why := refuse(check); (why == "") != ok {
			t.Errorf("check %q: refusal %q, want refused=%v", check, why, !ok)
		}
	}
	for _, none := range []string{"", "  "} {
		if why := refuse(none); !strings.Contains(why, "it has no check") {
			t.Errorf("a unit with no check %q is refused as %q, not for having none", none, why)
		}
	}
}

// AN UNATTENDED GRANT LEAVES --allow ITS CALLS: a command, the network and a
// third-party server go to the client even where auto-approve would ask
// nothing; a person's grant answers them, and both answer an edit.
func TestAnUnattendedGrantLeavesTheFlagsTheirCalls(t *testing.T) {
	quiet := &protocol.AutoVerdict{}
	calls := map[string]protocol.ToolApprovalRequest{
		"a command":           {Tool: "sandbox_exec", Lane: protocol.LaneFirstParty, ExecutesCode: true, Confined: true},
		"a program it starts": {Tool: "lsp", Lane: protocol.LaneFirstParty, LaunchesSubprocess: true},
		"the network":         {Tool: "web_fetch", Lane: protocol.LaneFirstParty, ReachesNetwork: true},
		"a third party":       {Tool: "create_issue", Server: "github", Lane: protocol.LaneThirdParty},
	}
	person, unattended := &swarmGrant{swarm: "s"}, &swarmGrant{swarm: "s", unattended: true}
	for what, req := range calls {
		req.Auto = quiet
		if !person.covers(req) {
			t.Errorf("%s: a person's grant does not answer it", what)
		}
		if unattended.covers(req) {
			t.Errorf("%s: an unattended grant answers it, so --allow does not decide it", what)
		}
	}
	edit := protocol.ToolApprovalRequest{Tool: "propose_edit", Lane: protocol.LaneFirstParty, ApprovalExtras: protocol.ApprovalExtras{Auto: quiet}}
	if !unattended.covers(edit) || !person.covers(edit) {
		t.Error("a grant does not answer an edit proposal")
	}
}

// The daemon says it runs an unattended swarm, so `mochiii --swarm` sends one.
func TestTheDaemonSaysItRunsAnUnattendedSwarm(t *testing.T) {
	_, srv := steerServerWith(t, newSwarmModel(t, nil), nil)
	if !slices.Contains(srv.features(), protocol.FeatureSwarmUnattended) {
		t.Errorf("the handshake lacks %s: %v", protocol.FeatureSwarmUnattended, srv.features())
	}
}
