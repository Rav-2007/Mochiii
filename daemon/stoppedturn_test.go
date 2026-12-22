package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"mochiii/protocol"
)

// THE FRIEND'S "THIS IS THE FIRST MESSAGE" (2026-12-22): a task stopped with esc
// was not kept, and the terminal, which replaces its copy of the chat with the
// daemon's after a stop, then sent the next question with no history at all.
// A stopped agent turn is kept: the question, what was said before the stop,
// and the note that the user stopped it.
//
// Neuter check: drop persistStopped from agentturn.go's interrupt path and the
// chat is empty after the stop.
func TestAStoppedAgentTurnIsKeptInTheChat(t *testing.T) {
	response := []string{
		`data: {"choices":[{"delta":{"content":"Building the login page now"}}]}`,
		ssePause,
		`data: {"choices":[{"delta":{"content":" and then the styles"}}]}`,
		ssePause,
		`data: {"choices":[{"delta":{"content":" done"},"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	}
	base, _, _ := agentUpstream(t, response)
	mem, _ := openTestMemoryStore(t)
	var mu sync.Mutex
	var lines []string
	sockAddr, _, srv := agentSocketServerConfigured(t, base, MCPConfig{Enabled: true}, capturingLogger(&mu, &lines), "",
		func(s *Server) { s.memory = mem })
	_, dec, conn := agentClient(t, sockAddr, "make a login page for an ecommerce site in trpio", []string{protocol.CapToolApproval})
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("the turn never streamed a token: %v", err)
		}
		if msg.Done {
			t.Fatalf("the turn finished before streaming a token: %+v", msg)
		}
		if msg.Token != "" {
			break
		}
	}
	if err := conn.Close(); err != nil { // esc
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		stopped := strings.Contains(strings.Join(lines, ""), "went away mid-turn")
		mu.Unlock()
		if stopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon never logged the stop")
		}
		time.Sleep(20 * time.Millisecond)
	}

	turns, err := mem.LoadAllTurns(context.Background(), tscope(srv.workspace))
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].Role != "user" || !strings.Contains(turns[0].Content, "login page for an ecommerce site") {
		t.Fatalf("the stopped task is not in the chat: %+v", turns)
	}
	if !strings.Contains(turns[1].Content, "Building the login page now") ||
		!strings.Contains(turns[1].Content, "stopped by the user") {
		t.Errorf("the stopped answer is not kept, or not marked as stopped: %q", turns[1].Content)
	}
}

// A turn stopped before it said anything still keeps its question.
func TestAStoppedTurnWithNoAnswerKeepsItsQuestion(t *testing.T) {
	mem, _ := openTestMemoryStore(t)
	srv := &Server{workspace: "/ws", memory: mem, logger: discardLogger()}
	srv.persistStopped(context.Background(), "build the site", "", nil)
	turns, err := mem.LoadAllTurns(context.Background(), tscope("/ws"))
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].Content != "build the site" || !strings.HasPrefix(turns[1].Content, stoppedBeforeAnswering) {
		t.Fatalf("a turn stopped before any answer: %+v", turns)
	}
}
