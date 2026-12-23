package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// planCardReq is a plan card as confirmPlan asks it: a question auto-approve
// leaves to the person, carrying the plan.
func planCardReq(callID string) protocol.ToolApprovalRequest {
	req := askingReq(callID, `{"units":2}`)
	req.SwarmPlan = &protocol.SwarmPlan{Goal: "add a webhook", Units: []protocol.SwarmUnit{{ID: "u1"}, {ID: "u2"}}}
	return req
}

// planAnswerRaw is a client's answer to req, as the terminal writes it.
func planAnswerRaw(t *testing.T, req protocol.ToolApprovalRequest, decision, revise string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(protocol.SwarmPlanAnswer{ToolApprovalResponse: protocol.ToolApprovalResponse{
		ProtocolVersion: protocol.ProtocolVersion,
		Approval:        decision == protocol.ApprovalApprove,
		CallID:          req.CallID,
		ArgumentsSHA256: req.ArgumentsSHA256,
		Decision:        decision,
	}, Revise: revise})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// OVER THE WIRE: the person's no to a plan card, carrying what to change,
// reaches confirmPlan as a request to plan again -- one line, cleaned -- and
// not as the plain no that ends the swarm.
func TestAPlanCardsNoCanAskForANewPlan(t *testing.T) {
	appr, client := approvalPipe(t, 2*time.Second)
	req := planCardReq("plan1")
	go func() {
		var msg protocol.TokenResponse
		if json.NewDecoder(client).Decode(&msg) != nil || msg.ToolApproval == nil {
			return
		}
		_ = json.NewEncoder(client).Encode(protocol.SwarmPlanAnswer{ToolApprovalResponse: protocol.ToolApprovalResponse{
			ProtocolVersion: protocol.ProtocolVersion,
			CallID:          msg.ToolApproval.CallID,
			ArgumentsSHA256: msg.ToolApproval.ArgumentsSHA256,
			Decision:        protocol.ApprovalDeny,
		}, Revise: "merge u1\n and u2\u202e,\tkeep   the tests\x07"})
	}()

	d := appr.Ask(context.Background(), req)
	if d.approved() || d.Revise != "merge u1 and u2, keep the tests" {
		t.Fatalf("the change did not arrive, cleaned: %+v", d)
	}
	ok, err := planAnswer(d)
	var change swarmPlanChange
	if ok || !errors.As(err, &change) {
		t.Fatalf("planAnswer = %v, %v; want a request to plan again", ok, err)
	}
	if msg := err.Error(); !strings.Contains(msg, `"merge u1 and u2, keep the tests"`) || !strings.Contains(msg, "call plan") {
		t.Errorf("the master is not told what to change and what to do: %q", msg)
	}
}

// ONLY THE PERSON'S OWN NO TO A PLAN CARD carries a change: a yes, a stop, a
// malformed answer and a no to any other question carry none, whatever they
// say; a change longer than the cap is cut.
func TestOnlyAPlanCardsNoCarriesAChange(t *testing.T) {
	plan := planCardReq("plan1")
	other := askingReq("c1", `{"path":"a.txt"}`)
	long := strings.Repeat("é", protocol.SwarmReviseMax+50)
	for _, tc := range []struct {
		name     string
		req      protocol.ToolApprovalRequest
		decision string
		revise   string
		want     string
	}{
		{"a no with a change", plan, protocol.ApprovalDeny, "split u2", "split u2"},
		{"a yes", plan, protocol.ApprovalApprove, "split u2", ""},
		{"a stop", plan, protocol.ApprovalCancelTurn, "split u2", ""},
		{"an invented decision", plan, "revise", "split u2", ""},
		{"a no to another question", other, protocol.ApprovalDeny, "split u2", ""},
		{"a plain no", plan, protocol.ApprovalDeny, "", ""},
		{"only spaces", plan, protocol.ApprovalDeny, " \n\t ", ""},
		{"too long", plan, protocol.ApprovalDeny, long, strings.Repeat("é", protocol.SwarmReviseMax-1) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := planAnswerRaw(t, tc.req, tc.decision, tc.revise)
			decision, cause := verifyApproval(tc.req, raw)
			if got := planRevision(tc.req, decision, cause, raw); got != tc.want {
				t.Errorf("change = %q, want %q", got, tc.want)
			}
		})
	}
	if ok, err := planAnswer(approvalDecision{Decision: protocol.ApprovalDeny}); ok || err != nil {
		t.Errorf("a plain no is not a plain no: %v, %v", ok, err)
	}
	if ok, err := planAnswer(approvalDecision{Decision: protocol.ApprovalApprove, Revise: "ignored"}); !ok || err != nil {
		t.Errorf("a yes did not start the plan: %v, %v", ok, err)
	}
}

// THE GRANT NEVER ANSWERS A PLAN: a later plan the master makes in a granted
// swarm goes to the person, even with a verdict that asks nothing.
func TestTheSwarmGrantNeverAnswersAPlanCard(t *testing.T) {
	g := &swarmGrant{swarm: "s1"}
	req := approvalRequest("c1", `{}`)
	req.Auto = &protocol.AutoVerdict{}
	if !g.covers(req) {
		t.Fatal("the grant does not cover a call auto-approve answers; the test proves nothing")
	}
	req.SwarmPlan = &protocol.SwarmPlan{Goal: "more"}
	if g.covers(req) {
		t.Error("the grant answered a plan card")
	}
}
