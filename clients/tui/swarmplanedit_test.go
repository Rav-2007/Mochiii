package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// planCard is a swarm's plan asked as a question, as the daemon asks it.
func planCard() protocol.ToolApprovalRequest {
	return protocol.ToolApprovalRequest{CallID: "plan.1:p", Server: "builtin", Tool: "swarm", ArgumentsSHA256: "ab",
		ApprovalExtras: protocol.ApprovalExtras{
			Auto: &protocol.AutoVerdict{}, // a verdict that asks nothing: auto-approve must still leave it
			SwarmPlan: &protocol.SwarmPlan{Goal: "add a webhook", Budget: protocol.SwarmAmount{USD: 2, Calls: 600},
				Units: []protocol.SwarmUnit{{ID: "u1", Title: "status"}, {ID: "u2", Title: "hook", Deps: []string{"u1"}}}},
		}}
}

func planKey(t *testing.T, m chatModel, msg tea.KeyMsg) chatModel {
	t.Helper()
	next, _ := m.handleApprovalKey(msg)
	return next.(chatModel)
}

func planReplied(reply chan string) (string, bool) {
	select {
	case got := <-reply:
		return got, true
	default:
		return "", false
	}
}

func planChatLine(m chatModel) string { return m.turns[len(m.turns)-1].text }

// ENTER STARTS THE SWARM, AND ONLY ENTER: the card shows its own keys; y, a
// and s, the keys of every other question, answer nothing here; enter answers
// yes and writes what was started into the chat.
func TestThePlanCardsEnterStartsTheSwarm(t *testing.T) {
	m, reply := pausedOn(settled(newTestModel()), planCard())
	if view := ansi.Strip(m.View()); !strings.Contains(view, swarmPlanKeys) || strings.Contains(view, "a yes for this turn") {
		t.Fatalf("the card does not show its own keys:\n%s", view)
	}
	for _, k := range []string{"y", "a", "s"} {
		m = planKey(t, m, runeKey(k))
		if got, ok := planReplied(reply); ok {
			t.Fatalf("%s answered the plan card: %q", k, got)
		}
	}
	m = planKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if got, _ := planReplied(reply); got != protocol.ApprovalApprove {
		t.Fatalf("enter answered %q, want a yes", got)
	}
	if m.state != stateStreaming || m.pendingApproval != nil || planChatLine(m) != "✓ started the swarm: 2 units" {
		t.Errorf("after enter: state %v, pending %v, chat %q", m.state, m.pendingApproval, planChatLine(m))
	}
}

// ENTER IS HELD TO A GRANT'S CARE: it starts every worker, so it must not be
// the end of a line typed into what the person took for the prompt. Not
// before the card has been up for grantSettle, and not just after typing.
func TestEnterOnThePlanCardWaitsUntilTheCardWasSeen(t *testing.T) {
	clock := newFakeClock()
	m, reply := pausedOn(newTestModel(), planCard())
	m.clock = clock.now
	m.questionShownAt, m.prevTypedAt = clock.now(), time.Time{}

	clock.advance(answerSettle + 100*time.Millisecond) // long enough for n, not for enter
	m = planKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if got, ok := planReplied(reply); ok {
		t.Fatalf("enter answered %q before the card was up for grantSettle", got)
	}
	clock.advance(grantSettle)
	m.prevTypedAt = clock.now() // still typing
	m = planKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if got, ok := planReplied(reply); ok {
		t.Fatalf("enter answered %q right after typing", got)
	}
	clock.advance(grantQuiet + time.Millisecond)
	planKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if got, _ := planReplied(reply); got != protocol.ApprovalApprove {
		t.Fatalf("a settled enter answered %q", got)
	}
}

// E ASKS FOR A NEW PLAN: it opens an editor where the prompt was; what is
// typed or pasted is one line, and q, y or n in it are letters, not answers;
// esc goes back to the card and keeps the text; enter sends a no carrying it,
// and writes it into the chat. An empty change sends nothing.
func TestEOnThePlanCardAsksForANewPlan(t *testing.T) {
	m, reply := pausedOn(settled(newTestModel()), planCard())
	m = planKey(t, m, runeKey("e"))
	if !m.editingPlan() || !strings.Contains(ansi.Strip(m.View()), swarmPlanEditHint) {
		t.Fatalf("e did not open the editor:\n%s", ansi.Strip(m.View()))
	}
	m = planKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if got, ok := planReplied(reply); ok {
		t.Fatalf("an empty change was sent: %q", got)
	}
	for _, k := range []tea.KeyMsg{runeKey("q"), runeKey("y"), runeKey("n"), {Type: tea.KeySpace}, runeKey("u1x"),
		{Type: tea.KeyBackspace}, {Type: tea.KeyRunes, Runes: []rune(" and\nu2\u202e"), Paste: true}} {
		m = planKey(t, m, k)
	}
	if got, ok := planReplied(reply); ok {
		t.Fatalf("typing in the editor answered the card: %q", got)
	}
	if got := string(m.swarm.edit.note); got != "qyn u1 and u2" {
		t.Fatalf("the change reads %q", got)
	}
	m = planKey(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.editingPlan() || m.state != stateToolApproval || !strings.Contains(ansi.Strip(m.View()), swarmPlanKeys) {
		t.Fatalf("esc did not go back to the card")
	}
	if _, ok := planReplied(reply); ok {
		t.Fatal("esc in the editor answered the card")
	}
	m = planKey(t, m, runeKey("e"))
	if got := string(m.swarm.edit.note); got != "qyn u1 and u2" {
		t.Fatalf("going back to the card lost the change: %q", got)
	}
	m = planKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	got, _ := planReplied(reply)
	if got != reviseDecisionPrefix+"qyn u1 and u2" {
		t.Fatalf("enter sent %q", got)
	}
	if m.state != stateStreaming || planChatLine(m) != "✎ asked for a new plan: qyn u1 and u2" || m.swarm.edit.open {
		t.Errorf("after the change: state %v, chat %q, editor open %v", m.state, planChatLine(m), m.swarm.edit.open)
	}

	// A new card starts with an empty editor, even when the last one was left
	// with a change half written: q stops the turn by the answer every
	// question shares, which knows nothing of the editor.
	m, _ = pausedOn(m, planCard())
	m.pendingApproval.CallID = "plan.2:p"
	for _, k := range []tea.KeyMsg{runeKey("e"), runeKey("half"), {Type: tea.KeyEsc}, runeKey("q")} {
		m = planKey(t, m, k)
	}
	m, _ = pausedOn(m, planCard())
	m.pendingApproval.CallID = "plan.3:p"
	m = planKey(t, m, runeKey("e"))
	if len(m.swarm.edit.note) != 0 {
		t.Errorf("a new card's editor holds %q", string(m.swarm.edit.note))
	}
}

// ON THE WIRE the change rides on a no, as protocol.SwarmPlanAnswer; every
// other answer is written exactly as before, with no revise key.
func TestAPlanChangeIsWrittenAsANoWithItsText(t *testing.T) {
	decision, revise := splitRevision(reviseDecisionPrefix + "split u2")
	resp := protocol.ToolApprovalResponse{ProtocolVersion: protocol.ProtocolVersion, CallID: "p", Decision: decision}
	raw, _ := json.Marshal(withRevision(revise, resp))
	var back protocol.SwarmPlanAnswer
	if err := json.Unmarshal(raw, &back); err != nil || back.Decision != protocol.ApprovalDeny || back.Approval || back.Revise != "split u2" {
		t.Fatalf("written %s", raw)
	}
	for _, d := range []string{protocol.ApprovalApprove, protocol.ApprovalDeny, protocol.ApprovalCancelTurn} {
		decision, revise := splitRevision(d)
		raw, _ := json.Marshal(withRevision(revise, protocol.ToolApprovalResponse{Decision: decision}))
		if decision != d || strings.Contains(string(raw), "revise") {
			t.Errorf("%s was written as %s", d, raw)
		}
	}
}

// ESC AND N DROP THE PLAN, a plain no; Q STILL STOPS THE TURN.
func TestThePlanCardsWaysOut(t *testing.T) {
	for key, want := range map[string]string{"esc": protocol.ApprovalDeny, "n": protocol.ApprovalDeny, "q": protocol.ApprovalCancelTurn} {
		m, reply := pausedOn(settled(newTestModel()), planCard())
		msg := runeKey(key)
		if key == "esc" {
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		}
		m = planKey(t, m, msg)
		if got, _ := planReplied(reply); got != want {
			t.Errorf("%s answered %q, want %q", key, got, want)
		}
		if key != "q" && planChatLine(m) != "✗ dropped the swarm's plan; nothing was started" {
			t.Errorf("%s wrote %q", key, planChatLine(m))
		}
	}
}

// AUTO-APPROVE NEVER STARTS A SWARM, even on a verdict that asks nothing:
// the plan's yes is the grant every worker runs under.
func TestAutoApproveLeavesThePlanCard(t *testing.T) {
	m := newTestModel()
	m.autoApprove, m.streamCh = true, make(chan tea.Msg)
	req := planCard()
	if m.autoCovers(req) || autoSkips(req) == "" {
		t.Fatal("auto-approve would answer a plan card")
	}
	req.SwarmPlan = nil
	if !m.autoCovers(req) {
		t.Fatal("the same question without a plan is not covered; the test proves nothing")
	}
}

// A CHANGE STAYS ONE LINE AND WITHIN THE CAP, with nothing that could turn
// the text around on screen.
func TestAPlanChangeIsOneBoundedLine(t *testing.T) {
	note := appendPlanChange(nil, []rune("a\tb\nc\u202ed\x1be"))
	if got := string(note); got != "a b cde" {
		t.Errorf("cleaned to %q", got)
	}
	note = appendPlanChange(nil, []rune(strings.Repeat("x", protocol.SwarmReviseMax+10)))
	if len(note) != protocol.SwarmReviseMax {
		t.Errorf("kept %d runes, want %d", len(note), protocol.SwarmReviseMax)
	}
	if got := cleanPlanChange("  a   b  "); got != "a b" {
		t.Errorf("sent %q", got)
	}
}

// THE WHOLE PLAN IS READ BEFORE ENTER STARTS IT: a plan taller than the
// screen is shown from its top, and enter does nothing until every unit has
// been on screen. Through Update, as the terminal delivers keys.
func TestEnterWaitsUntilTheWholePlanWasRead(t *testing.T) {
	req := planCard()
	req.SwarmPlan.Units = nil
	for i := range 40 {
		req.SwarmPlan.Units = append(req.SwarmPlan.Units, protocol.SwarmUnit{ID: fmt.Sprintf("u%d", i+1), Title: "part"})
	}
	m, reply := sizedApprovalModel(t, 80, 24, req)
	if m.approvalUnread() == 0 {
		t.Fatal("a 40-unit plan fits a 24-row screen; the test proves nothing")
	}
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "PgDn to read on") || !strings.Contains(screen, "esc drop") {
		t.Errorf("the key line does not say how to read on and the way out:\n%s", screen)
	}
	next, _ := settled(m).Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(chatModel)
	if got, ok := planReplied(reply); ok {
		t.Fatalf("enter answered %q with the plan unread", got)
	}
	for i := 0; i < 50 && m.approvalUnread() > 0; i++ {
		m = pressKey(t, m, tea.KeyPgDown)
	}
	_, _ = settled(m).Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got, _ := planReplied(reply); got != protocol.ApprovalApprove {
		t.Fatalf("enter after reading answered %q", got)
	}
}

// E AND N ARE DELIBERATE KEYS, not letters of a sentence typed into what the
// person took for the prompt: right after typing, neither opens the editor nor
// drops the plan.
func TestEAndNOnThePlanCardAreNotLettersOfASentence(t *testing.T) {
	clock := newFakeClock()
	m, reply := pausedOn(newTestModel(), planCard())
	m.clock = clock.now
	m.questionShownAt = clock.now()
	clock.advance(grantSettle * 2)
	m.prevTypedAt = clock.now()
	for _, k := range []string{"e", "n"} {
		m = planKey(t, m, runeKey(k))
	}
	if got, ok := planReplied(reply); ok || m.editingPlan() {
		t.Fatalf("typed letters acted on the card: answered %q, editor open %v", got, m.editingPlan())
	}
}

// THROUGH THE STREAM: the change typed on the card reaches the daemon as a no
// carrying it, echoing the question's id and digest.
func TestAPlanChangeReachesTheDaemon(t *testing.T) {
	clientEnd, daemonEnd := net.Pipe()
	defer clientEnd.Close()
	defer daemonEnd.Close()
	sess := &daemonSession{conn: clientEnd, enc: json.NewEncoder(clientEnd), dec: json.NewDecoder(clientEnd)}
	req := planCard()
	ch := make(chan tea.Msg, 1)
	go func() { _ = askForApproval(context.Background(), sess, req, ch) }()
	(<-ch).(toolApprovalMsg).reply <- reviseDecisionPrefix + "split u2"
	var got protocol.SwarmPlanAnswer
	if err := json.NewDecoder(daemonEnd).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Decision != protocol.ApprovalDeny || got.Approval || got.Revise != "split u2" ||
		got.CallID != req.CallID || got.ArgumentsSHA256 != req.ArgumentsSHA256 {
		t.Errorf("the daemon got %+v", got)
	}
}
