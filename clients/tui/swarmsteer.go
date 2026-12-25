package tui

import (
	"errors"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"mochiii/protocol"
)

// STEERING A RUNNING SWARM (docs/SWARM_DESIGN.md, "Steering"): /swarm tell w2
// <text>, /swarm stop w2 (or all), /swarm restart w2. They act while the swarm
// runs, so they go on a second connection of their own -- the first is busy
// carrying the swarm -- and their answer is said in the chat.

// swarmSteerTimeout bounds one steering request; a restart waits for its worker
// to have stopped, so it is the longest.
const swarmSteerTimeout = 45 * time.Second

// swarmSteerReply is a steering request's answer, carried home on a
// swarmStatusMsg (swarm.go handleStatus).
type swarmSteerReply struct {
	cmd  string // the command, said in front of its answer
	said string
	err  error
}

// isSteerVerb reports whether word is a steering subcommand.
func isSteerVerb(word string) bool {
	switch word {
	case protocol.SwarmActionTell, protocol.SwarmActionStop, protocol.SwarmActionRestart:
		return true
	}
	return false
}

// steerCommand reports whether text is a steering command, and splits it. As
// with /swarm log, a goal that begins with a steering word is a goal: "/swarm
// stop the flaky tests" names no worker. The word alone is a steering command,
// so that its usage is said.
func steerCommand(text string) (verb, rest string, ok bool) {
	cmd, args, _ := strings.Cut(strings.TrimSpace(text), " ")
	if !strings.EqualFold(cmd, "/swarm") {
		return "", "", false
	}
	verb, rest, _ = strings.Cut(strings.TrimSpace(args), " ")
	verb, rest = strings.ToLower(verb), strings.TrimSpace(rest)
	if !isSteerVerb(verb) {
		return "", "", false
	}
	child, _, _ := strings.Cut(rest, " ")
	child = strings.ToLower(child)
	named := child == "" || validSwarmChild(child) || (verb == protocol.SwarmActionStop && child == protocol.SwarmChildAll)
	return verb, rest, named
}

// swarmSteer checks a steering command and sends it, or says how it is
// written.
func (m chatModel) swarmSteer(verb, rest string) (tea.Model, tea.Cmd) {
	child, text, _ := strings.Cut(strings.TrimSpace(rest), " ")
	child, text = strings.ToLower(strings.TrimSpace(child)), strings.TrimSpace(text)
	switch {
	case verb == protocol.SwarmActionTell && (child == "" || text == ""):
		return m.sayLocally("usage: /swarm tell <worker> <text>  — e.g. /swarm tell w2 use int32 for the status")
	case verb != protocol.SwarmActionTell && text != "":
		return m.sayLocally("usage: /swarm " + verb + " <worker>  — nothing after the worker's name")
	case verb == protocol.SwarmActionStop && child == protocol.SwarmChildAll:
	case child == "" || child == protocol.SwarmKindMaster || !validSwarmChild(child):
		usage := "usage: /swarm " + verb + " <worker>  — a writer or reader: w2, r1"
		if verb == protocol.SwarmActionStop {
			usage += " (or all)"
		}
		return m.sayLocally(usage)
	}
	req := protocol.PromptRequest{ProtocolVersion: protocol.ProtocolVersion, Prompt: "/swarm " + verb + " " + strings.TrimSpace(rest),
		Workspace: m.workspace}
	req.SwarmAction, req.SwarmChild, req.SwarmText = verb, child, text
	clientName := m.clientName
	return m, func() tea.Msg {
		said, err := sendSwarmSteer(clientName, req)
		return swarmStatusMsg{steer: &swarmSteerReply{cmd: req.Prompt, said: said, err: err}}
	}
}

// sendSwarmSteer sends one steering request on a connection of its own, and
// returns what the daemon said.
func sendSwarmSteer(clientName string, req protocol.PromptRequest) (string, error) {
	sess, err := connectToDaemon(clientName, withSwarmCap(promptCapabilities())...)
	if err != nil {
		return "", err
	}
	defer func() { _ = sess.Close() }()
	_ = sess.conn.SetDeadline(time.Now().Add(swarmSteerTimeout))
	if err := sess.enc.Encode(req); err != nil {
		return "", err
	}
	var said strings.Builder
	for {
		var tok protocol.TokenResponse
		if err := sess.dec.Decode(&tok); err != nil {
			return "", err
		}
		said.WriteString(tok.Token)
		if tok.Done {
			if tok.Error != "" {
				return "", errors.New(tok.Error)
			}
			return said.String(), nil
		}
	}
}

// handleSwarmSteer says a steering request's answer in the chat.
func (m chatModel) handleSwarmSteer(r *swarmSteerReply) (tea.Model, tea.Cmd) {
	if r.err != nil {
		return m.sayLocally(sanitizeText(r.cmd) + " — not done: " + sanitizeText(strings.TrimPrefix(r.err.Error(), "swarm: ")))
	}
	return m.sayLocally(sanitizeText(r.cmd) + " — " + sanitizeText(r.said))
}

// isRaceGoal reports whether what follows "/swarm race" is a goal to race:
// "/swarm race condition in the cache" is a goal about a race condition.
func isRaceGoal(rest string) bool {
	first, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(rest)), " ")
	return first != "" && first != "condition" && first != "conditions"
}
