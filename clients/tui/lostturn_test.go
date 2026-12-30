package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"mochiii/protocol"
)

// WHAT WAS CUT OFF IN THE MIDDLE OF AN ANSWER (sessionresume.go; the daemon's half
// is daemon/exchangejournal.go).

// AN ANSWER THAT ENDS WITH NO DONE WAS CUT OFF. It used to stand as a whole one.
//
// Neuter check: deliver streamDoneMsg at io.EOF again.
func TestAConnectionThatEndsWithoutADoneIsNotAnAnswer(t *testing.T) {
	fakeDaemonReplying(t, protocol.TokenResponse{Token: "half an ans"})
	msgs := collect(t)
	last, ok := msgs[len(msgs)-1].(streamErrMsg)
	if !ok || !last.lost || !last.sent || !strings.Contains(last.err.Error(), "background service stopped") {
		t.Fatalf("the stream ended with %#v", msgs[len(msgs)-1])
	}
}

// lostModel is a chat whose daemon died half way through an answer, and the
// command that asks what it kept.
func lostModel(t *testing.T) (chatModel, tea.Cmd) {
	t.Helper()
	m := newTestModelWithRoot(realTempDir(t))
	m.chatSync, m.chatRev = true, "r1"
	m.state, m.streamCh = stateStreaming, make(chan tea.Msg, 1)
	m.appendTurn(turn{role: roleUser, text: "greet the world"})
	m.appendTurn(turn{role: roleAssistant, text: "Half an answer"})
	m.streamAssistant = len(m.turns) - 1
	next, cmd := m.Update(streamErrMsg{err: errDaemonStopped, sent: true, lost: true})
	return next.(chatModel), cmd
}

var keptEdits = protocol.HistoryExtras{Unreviewed: []protocol.EditBlockWire{{FilePath: "a.txt", Search: "", Replace: "hello\n"}}}

// THE EDITS IT HAD MADE COME BACK FOR REVIEW, the exchange stays as it is on
// screen, marked as interrupted for the model, and the daemon hears when the
// review is over.
//
// Neuter check: drop recoverLostTurn's m.lostTurn, or reportReviewed.
func TestALostTurnsEditsComeBackForReview(t *testing.T) {
	var sent []protocol.HistoryRequest
	orig := reviewedSender
	reviewedSender = func(_ string, req protocol.HistoryRequest) (protocol.HistoryResponse, error) {
		sent = append(sent, req)
		return protocol.HistoryResponse{}, nil
	}
	t.Cleanup(func() { reviewedSender = orig })

	m, cmd := lostModel(t)
	if cmd == nil || !m.lostTurn || m.turns[1].incomplete != protocol.IncompleteInterrupted {
		t.Fatalf("lost %v, turns %+v", m.lostTurn, m.turns)
	}
	next, _ := m.Update(chatCaughtUpMsg{lost: true, now: true, resp: protocol.HistoryResponse{ChatRevision: "r2", HistoryExtras: keptEdits}})
	m = next.(chatModel)
	if m.state != stateEditReview || len(m.reviewBlocks) != 1 || m.chatRev != "r2" || m.lostTurn {
		t.Fatalf("state %v, %d block(s), revision %q, lost %v", m.state, len(m.reviewBlocks), m.chatRev, m.lostTurn)
	}
	if m.turns[0].text != "greet the world" || m.turns[1].text != "Half an answer" || !strings.Contains(noteSaid(m), "1 edit it had made") {
		t.Errorf("the screen now holds %+v", m.turns)
	}
	if len(sent) != 0 {
		t.Error("reported before the review was over")
	}
	next, cmd = m.applyCurrentReviewEdit()
	if data, err := os.ReadFile(filepath.Join(m.workspaceRoot, "a.txt")); err != nil || string(data) != "hello\n" {
		t.Errorf("the edit was not applied: %q %v", data, err)
	}
	runBatch(cmd)
	if next.(chatModel).state != stateIdle || len(sent) != 1 || sent[0].Action != protocol.HistoryReviewed {
		t.Errorf("after the review the daemon was sent %+v", sent)
	}
}

// runBatch runs cmd and, when it is a batch, each of its commands.
func runBatch(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if b, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range b {
			runBatch(c)
		}
	}
}

// IT IS ASKED AGAIN LATER when the daemon could not be started at once, and an
// error that did come from the daemon is not a lost turn.
func TestALostTurnIsNotForgottenWhenTheDaemonStaysAway(t *testing.T) {
	m, _ := lostModel(t)
	next, _ := m.Update(chatCaughtUpMsg{lost: true, now: true, err: errDaemonStopped})
	if m = next.(chatModel); !m.lostTurn {
		t.Fatal("forgotten after one failure")
	}
	next, _ = m.Update(chatCaughtUpMsg{lost: true, resp: protocol.HistoryResponse{ChatRevision: "r9", HistoryExtras: keptEdits,
		Turns: []protocol.Turn{{Role: "user", Content: "greet the world"}, {Role: "assistant", Content: "Half"}}}})
	if m = next.(chatModel); m.lostTurn || m.state != stateEditReview || m.chatRev != "r9" {
		t.Errorf("later: lost %v, state %v, revision %q", m.lostTurn, m.state, m.chatRev)
	}
	refused := newTestModel()
	refused.chatSync, refused.state, refused.streamCh = true, stateStreaming, make(chan tea.Msg, 1)
	next, _ = refused.Update(streamErrMsg{err: errDaemonStopped, sent: true, class: "rate_limited"})
	if next.(chatModel).lostTurn {
		t.Error("a provider's refusal was taken for a daemon that died")
	}
}

// THE SERVICE IS STARTED AGAIN TO ASK IT.
func TestALostTurnStartsTheDaemonAgain(t *testing.T) {
	started := false
	goneDaemon(t, func(lockPath string) error {
		started = true
		answeringDaemon(t, lockPath, true)
		return nil
	})
	m := newTestModel()
	m.chatSync = true
	next, cmd := m.recoverLostTurn(true)
	if !next.(chatModel).lostTurn || cmd == nil {
		t.Fatal("nothing asks")
	}
	var asked *chatCaughtUpMsg
	for _, c := range cmd().(tea.BatchMsg) {
		if c == nil {
			continue
		}
		if msg, ok := c().(chatCaughtUpMsg); ok {
			asked = &msg
		}
	}
	if asked == nil || !asked.lost || !asked.now || !started {
		t.Errorf("started %v, answer %+v", started, asked)
	}
	if next, _ := m.recoverLostTurn(false); next.(chatModel).lostTurn {
		t.Error("nothing was lost, and it asks")
	}
}

// /resume last OPENS THE REVIEW THE CRASH CLOSED, and says the last question was
// not finished.
func TestResumeLastBringsUnreviewedEditsBack(t *testing.T) {
	m, _, _ := cutOffHere(t, false, func(req protocol.HistoryRequest, resp *protocol.HistoryResponse) {
		switch {
		case req.Action == protocol.HistoryCutOff:
			resp.Session.Unfinished, resp.Session.Unreviewed = true, 1
		case req.Action == protocol.HistoryCurrent && req.Unreviewed:
			resp.Unreviewed = keptEdits.Unreviewed
		}
	})
	cm, _ := pressEnter(typeText(m, "/resume last"))
	if cm.state != stateEditReview || len(cm.reviewBlocks) != 1 {
		t.Fatalf("state %v; it said %q", cm.state, noteSaid(cm))
	}
	for _, want := range []string{"(not finished)", "1 edit not reviewed", "type continue", "1 edit it had made"} {
		if !strings.Contains(noteSaid(cm), want) {
			t.Errorf("no %q in %q", want, noteSaid(cm))
		}
	}
	if note := sessionOfferNote(&protocol.SessionOffer{Window: cutWindow, Updated: time.Now(), Questions: 1, Unfinished: true}, time.Now()); !strings.Contains(note, "(not finished)") {
		t.Errorf("the launch line: %q", note)
	}
}
