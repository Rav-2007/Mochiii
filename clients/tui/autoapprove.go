package tui

import (
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"mochiii/editapply"
	"mochiii/protocol"
)

// AUTO-APPROVE (owner, 2026-11-21, showing Cline's "Auto-approve all": "when a
// user clicks ctrl+space then the automation turn-on").
//
// ctrl+space -- or /auto, where the terminal or the system takes that key (a
// Mac switches keyboard language with it) -- turns it on and off. While it is
// on, a tool call that would stop and ask is answered yes, as pressing y would
// answer it, without the question being drawn; an edit offered for review is
// applied, as y would apply it, backups and all. What it decides is recorded:
// the call's own line in the chat says it ran (no "✓ auto-approved …" line
// besides -- the owner's word, 2026-11-21), the edits' summary lists every file,
// and the daemon's audit log says auto_approve, not user_approve
// (protocol.ToolApprovalResponse.Auto).
//
// IT ANSWERS ONLY WHAT WOULD BE ASKED. A call the daemon refuses -- a read of
// this machine's keys, a tool the configuration denies -- is refused whatever
// this says; nothing here reaches past the question.
//
// WHAT IT STILL ASKS (owner, 2026-12-19: "pure automation without human
// intervention, until it comes to the credentials, api, sensitive data"): the
// daemon's one rule decides, for this client and VS Code (daemon/autorule.go).
// Commands, files outside the project and other programs' tools run; what
// touches a credential, uses an account of the person's or deletes
// something is asked, and the row under the prompt says which.
//
// OFF AT EVERY START (the owner's choice): it is never saved, so a session that
// starts asks until it is told not to. The rows under the prompt say which it
// is; so does the line above it in the full-screen chat (autoHeaderBadge).

const (
	// autoApproveKey is what ctrl+space arrives as: the terminal sends NUL for
	// it, and Bubble Tea names NUL ctrl+@.
	autoApproveKey = "ctrl+@"
	// autoApproveDecision is what auto-approve puts on the answer channel: y's
	// decision, marked, so the stream says Auto on the answer (stream.go).
	autoDecisionPrefix  = "auto:"
	autoApproveDecision = autoDecisionPrefix + protocol.ApprovalApprove
	autoMarkOn          = "▸▸"
	autoOffText         = "auto-approve off (ctrl+space)"
)

var (
	autoOnStyle  = lipgloss.NewStyle().Foreground(colorGreen).Bold(true)
	autoOffStyle = lipgloss.NewStyle().Foreground(colorDim)
)

// autoSkips is why auto-approve leaves this question to the person, "" when it
// answers it. THE DAEMON DECIDES (daemon/autorule.go), and every question
// carries its answer: one rule for the terminal and VS Code, so they never
// answer the same call differently. A question without one is left to the
// person -- and the daemon refuses an auto yes the rule did not give.
func autoSkips(req protocol.ToolApprovalRequest) string {
	if req.SwarmPlan != nil {
		return "a swarm's plan is yours to start: its yes is the grant every worker runs under" // swarmplanedit.go
	}
	if req.Auto == nil {
		return "the Mochiii service asking predates the shared auto-approve rule: update it, or restart it after updating"
	}
	return oneCleanLine(req.Auto.Asks) // it can name what the model wrote
}

// toggleAutoApprove is ctrl+space. Turned on while a question it covers is
// waiting, it answers that question at once, as it would have been answered
// had it been on when the question came.
func (m chatModel) toggleAutoApprove() (tea.Model, tea.Cmd) {
	return m.setAutoApprove(!m.autoApprove)
}

// An edit waiting for review is applied by autoApplyEdits, which Update runs
// after every message.
func (m chatModel) setAutoApprove(on bool) (tea.Model, tea.Cmd) {
	m.autoApprove = on
	if on && m.state == stateToolApproval && m.pendingApproval != nil && autoSkips(*m.pendingApproval) == "" {
		return m.answerAuto()
	}
	return m, nil
}

// HOW IT ANSWERS. Update (inline.go) hands a question auto-approve covers to
// autoAnswer instead of the chat's own handler, so it is answered before it is
// drawn; and after every message it lets autoApplyEdits apply what is waiting
// for review. Neither touches chat.go: lines added there re-window the
// retrieval eval's view of the file (scripts/eval-scope.sh).

// autoCovers reports whether auto-approve answers this question now.
func (m chatModel) autoCovers(req protocol.ToolApprovalRequest) bool {
	if p := req.SwarmPlan; p != nil && p.Added != nil {
		// A UNIT A WORKER ADDED DURING THE RUN (the owner's rule, 2026-12-26):
		// with auto-approve off the person reads the whole diff before it is
		// applied, and the review lists the unit, so it is answered here; with
		// it on, nobody reads the diff first, so the person answers the card.
		return !m.autoApprove && m.streamCh != nil
	}
	return m.autoApprove && m.streamCh != nil && autoSkips(req) == ""
}

// autoAnswer answers a question auto-approve covers, before it is drawn, and
// keeps the stream drained, as the chat's own handler does after a key.
func (m chatModel) autoAnswer(msg toolApprovalMsg) (tea.Model, tea.Cmd) {
	msg.reply <- autoApproveDecision // buffered, one send: cannot block (answerApproval)
	return m, waitForNext(m.streamCh)
}

// answerAuto is answerApproval for auto-approve's yes, to a question already
// on screen: the same answer, and no "✓ approved" line (owner, 2026-11-21:
// "remove the background stuffs like this ✓ auto-approved builtin__…") -- the
// call's own line says it ran, and the audit log says auto-approve answered.
func (m chatModel) answerAuto() (tea.Model, tea.Cmd) {
	if m.approvalReply == nil {
		return m, nil
	}
	m.approvalReply <- autoApproveDecision
	m.pendingApproval, m.approvalReply = nil, nil
	m.state = stateStreaming
	m.refreshViewport()
	return m, nil
}

// autoApplyEdits applies, while auto-approve is on, every edit waiting for
// review, as y would apply each -- backups and all -- until the review is
// done. It reports whether it applied any (Update hands back a model it did
// not change as it was, inline.go).
func (m *chatModel) autoApplyEdits(cmd *tea.Cmd) bool {
	applied := false
	// An edit to MOCHIII.md, or to the user's own settings, stops it: it waits
	// for the user's y, as in VS Code (daemon/autorule.go has the rule).
	for m.autoApprove && m.state == stateEditReview && m.reviewPrepared != nil &&
		!editsInstructions(m.workspaceRoot, m.reviewPrepared) && !editsSettings(m.workspaceRoot, m.reviewPrepared) {
		m.recordAutoEdit(m.reviewPrepared) // its lines in the chat, before the summary applying the last one writes (autoedits.go)
		next, c := m.applyCurrentReviewEdit()
		*m, *cmd, applied = next.(chatModel), tea.Batch(*cmd, c), true
	}
	return applied
}

// editsSettings reports an edit to one of the user's own settings or start-up
// files (~/.bashrc). Outside the project those are refused before any review
// (editapply.OutsideWriteRefusal); this is one reached as a project file, in a
// project that is the home folder or holds it.
func editsSettings(root string, p *editapply.PreparedEdit) bool {
	home, err := editapply.RealHomeDir()
	if err != nil || root == "" || p.OutsideRoot != "" {
		return false
	}
	inside := func(root, path string) (string, bool) {
		rel, err := filepath.Rel(root, path)
		return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if _, holdsHome := inside(root, home); !holdsHome {
		return false
	}
	rel, inHome := inside(home, p.TargetPath)
	return inHome && editapply.OutsideWriteRefusal(rel) != ""
}

// autoCommand is /auto: on, off, or on its own the other one.
func (m chatModel) autoCommand(args string) (tea.Model, tea.Cmd) {
	on := !m.autoApprove
	switch strings.ToLower(args) {
	case "":
	case "on":
		on = true
	case "off":
		on = false
	default:
		return m.sayLocally("usage: /auto [on|off] — or ctrl+space")
	}
	next, cmd := m.setAutoApprove(on)
	nm := next.(chatModel)
	if on {
		next, _ = nm.sayLocally(autoMarkOn + " auto-approve is on: reading, editing and commands run without asking. It still stops for " +
			"credentials and secret files, your accounts (ssh, gh, npm publish), deleting anything, " +
			"and MOCHIII.md. ctrl+space or /auto turns it off.")
	} else {
		next, _ = nm.sayLocally("auto-approve is off: every tool call and edit asks again.")
	}
	return next, cmd
}

// autoAppliedLines lists, for the edits' summary, what auto-approve applied:
// no one read those diffs, so the files are named.
func (m chatModel) autoAppliedLines() []string {
	if !m.autoApprove {
		return nil
	}
	lines := make([]string, 0, len(m.reviewAppliedPaths))
	for _, p := range m.reviewAppliedPaths {
		lines = append(lines, "  "+autoMarkOn+" auto-applied: "+sanitizeText(p))
	}
	return lines
}

// autoHeaderBadge is what the full-screen chat's top line carries while it is on.
func (m chatModel) autoHeaderBadge() string {
	if !m.autoApprove {
		return ""
	}
	return "  " + autoOnStyle.Render(autoMarkOn+" auto")
}

// autoRow is the auto-approve row under the prompt: on or off, and the key.
func (m chatModel) autoRow() string {
	var row string
	switch {
	case !m.autoApprove:
		row = autoOffStyle.Render(autoOffText)
	case m.state == stateToolApproval && m.pendingApproval != nil && autoSkips(*m.pendingApproval) != "":
		row = autoOnStyle.Render(autoMarkOn+" auto-approve on") + autoOffStyle.Render(" · this one asks: "+autoSkips(*m.pendingApproval))
	default:
		row = autoOnStyle.Render(autoMarkOn+" auto-approve on") + autoOffStyle.Render(" · tools run without asking (ctrl+space)")
	}
	return ansi.Truncate(row, max(m.width, 1), "…")
}

// repoLabel is the project for the bottom right corner: its folder's name, and
// nothing else -- no git branch (owner, 2026-11-21: "it should not show any
// github branches in the tui"). Made one clean line before it is drawn: a
// folder's name is whatever its creator chose.
func (m chatModel) repoLabel() string {
	return repoNameStyle.Render(oneCleanLine(filepath.Base(m.workspaceRoot)))
}

var repoNameStyle = lipgloss.NewStyle().Foreground(colorGray)

// contextGauge is how full the model's context was at the last call: a bar
// and the count against the model's limit, amber from three quarters and red
// from nine tenths -- or the count alone when the limit is not known. "" before
// any turn has said.
func (m chatModel) contextGauge() string {
	u := m.lastUsage
	if u == nil || u.ContextTokens <= 0 {
		return ""
	}
	if u.ContextWindow <= 0 {
		return statusLineStyle.Render(compactTokens(u.ContextTokens) + " context")
	}
	const cells = 8
	frac := float64(u.ContextTokens) / float64(u.ContextWindow)
	filled := min(cells, int(frac*cells+0.5))
	if filled == 0 {
		filled = 1 // something is in it
	}
	return gaugeFill(frac).Render(strings.Repeat("█", filled)) + gaugeTrackStyle.Render(strings.Repeat("█", cells-filled)) +
		statusLineStyle.Render(" "+compactTokens(u.ContextTokens)+"/"+compactTokens(u.ContextWindow))
}

// gaugeFill is the bar's colour for a context this full.
func gaugeFill(frac float64) lipgloss.Style {
	switch {
	case frac >= 0.9:
		return gaugeFullStyle
	case frac >= 0.75:
		return gaugeHighStyle
	}
	return gaugeStyle
}

var (
	gaugeStyle      = lipgloss.NewStyle().Foreground(colorGray)
	gaugeHighStyle  = lipgloss.NewStyle().Foreground(colorAmber)
	gaugeFullStyle  = lipgloss.NewStyle().Foreground(colorRed)
	gaugeTrackStyle = lipgloss.NewStyle().Foreground(colorChip)
)
