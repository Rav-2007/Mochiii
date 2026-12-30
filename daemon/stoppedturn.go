package main

import (
	"context"
	"strings"

	"mochiii/protocol"
)

// A STOPPED AGENT TURN IS KEPT IN THE CHAT, MARKED AS STOPPED (owner,
// 2026-12-22, a friend's run: a long task stopped with esc, then "develop the
// past task" and "continue the task" were both answered "this is the first
// message").
//
// The two sides disagreed. The terminal, on a stop, forgets where the chat
// stands and fetches it whole before the next question (chat.go
// interruptTurn: "The daemon saves an interrupted exchange anyway"), replacing
// its own copy with the daemon's. The plain chat path does save a stopped
// exchange; the agent path did not ("a turn the user stopped is not a turn they
// asked to remember"). So the fetched chat lacked the task, the terminal's copy
// was replaced by it, and the next question went to the model with no history at
// all -- the task, and everything said about it, gone.
//
// Saved the way the plain path saves one: the question, what was said to the
// user before the stop, and incompleteHistoryNote's IncompleteUserCancelled
// note, which tells the model the turn was stopped and not to resume it unless
// asked. The fear in the old comment -- the model reading a half-finished turn
// as finished -- is what that note exists for.

// stoppedBeforeAnswering stands for an answer the turn had not begun when it was
// stopped: persistTurn keeps no exchange with an empty answer, and the question
// is the part worth keeping.
const stoppedBeforeAnswering = "(Stopped before any answer was written.)"

// persistStopped saves a turn the user stopped: its question and what had been
// streamed of its answer, marked as stopped.
func (s *Server) persistStopped(ctx context.Context, prompt, said string, tools []string) {
	answer := said + summariseToolActivity(tools)
	if strings.TrimSpace(answer) == "" {
		answer = stoppedBeforeAnswering
	}
	reason := protocol.IncompleteUserCancelled
	if journalFrom(ctx).cutOff() { // its terminal died: nobody stopped it (exchangejournal.go)
		reason = protocol.IncompleteInterrupted
	}
	s.persistTurnIn(ctx, s.scope(ctx), prompt, answer, &protocol.IncompleteInfo{Reason: reason})
}

// persistCutOff is persistStopped for the plain path, which keeps only a turn that
// its user did not stop.
func (s *Server) persistCutOff(ctx context.Context, prompt, said string) {
	if journalFrom(ctx).cutOff() {
		s.persistStopped(ctx, prompt, said, nil)
	}
}
