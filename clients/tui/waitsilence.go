package tui

import (
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A TURN THAT IS WAITING SAYS WHAT FOR (owner, 2026-12-22, a "create a website"
// question: "it isn't even showing anything, what it is doing, just showing
// thinking").
//
// The panel said "Thinking… / Preparing the response" for as long as nothing
// else came, and two quite different things look like that:
//
//   - THE MODEL IS WRITING A FILE. A file is the arguments of one tool call,
//     and none of it reached this client until the call was whole. The daemon
//     now says, about once a second, which file and how much of it so far
//     (protocol.ToolWriting, daemon/callprogress.go); the latest is shown.
//   - THE PROVIDER IS SAYING NOTHING. In the owner's run NVIDIA sent nothing for
//     a minute; the daemon gave up on that request and asked again, and the
//     panel looked the same throughout. Now, quietAfter into a silence, it says
//     whom it is waiting for and for how long.
//
// Both are said where "Preparing the response" is and kept nowhere, as a
// rate-limit wait is (ratewait.go). A tool that is running is its own line, so
// a silence while one runs is not the provider's and is not said.

// quietAfter is how long a silence lasts before it is said, and writingFresh how
// long the word on a call being written stands when no newer one comes.
const (
	quietAfter   = 10 * time.Second
	writingFresh = 15 * time.Second
)

// noteHeard records that the daemon said something in the turn in flight.
func (m *chatModel) noteHeard(msg tea.Msg) {
	if m.streamCh == nil {
		return
	}
	switch msg.(type) {
	case tokenMsg, reasoningMsg, toolActivityMsg, toolApprovalMsg, providerMsg, degradedMsg, groundingMsg,
		redactionsMsg, historyMsg, editProposalsMsg, editRejectionsMsg, workingCopyMsg, tasksMsg,
		taskStatusMsg, specReportMsg, incompleteMsg, usageMsg:
		m.rateWait.heard = time.Now()
	}
}

// quietText is what the turn waits on when nothing else says so: the call the
// model is writing, or the provider that has said nothing for quietAfter. ""
// when neither.
func (m chatModel) quietText() string {
	if !m.turnInFlight() {
		return ""
	}
	now, began := time.Now(), m.elapsed.began
	if w := m.rateWait; w.writing != "" && w.writingAt.After(began) && now.Sub(w.writingAt) < writingFresh {
		return w.writing
	}
	if slices.ContainsFunc(m.liveSteps, func(v activityView) bool { return v.state == activityRunning }) {
		return "" // a tool is running, and its line says so
	}
	since := began
	if m.rateWait.heard.After(since) {
		since = m.rateWait.heard
	}
	quiet := now.Sub(since)
	if since.IsZero() || quiet < quietAfter {
		return ""
	}
	who := m.conn.providerName()
	if who == "" {
		who = "the model provider"
	}
	return fmt.Sprintf("waiting for %s — nothing received for %s", who, elapsedText(int(quiet/time.Second)))
}
