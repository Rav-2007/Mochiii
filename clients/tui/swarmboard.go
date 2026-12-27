package tui

import (
	"fmt"
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"mochiii/protocol"
)

// THE BOARD: a running swarm under the chat, one row per agent, as a tree --
// the master, then its readers, then its writers and integrators -- each with
// its state, its unit and its latest step. Above the rows: the phase, the
// time, the spend against the budget, and the questions waiting, with whose
// they are. Like the work panel (agentpanel.go) it is drawn once per change,
// not once per streamed token.

// swarmTail is the board with the blank line before it, "" when no swarm runs.
func (m *chatModel) swarmTail() string {
	if board := m.swarmBoard(); board != "" {
		return "\n\n" + board
	}
	return ""
}

// swarmBoard is the board of the swarm in flight, "" when none runs.
func (m *chatModel) swarmBoard() string {
	st := m.swarm.status
	if !m.turnInFlight() || !m.swarm.active || m.swarm.stream != m.streamCh || st == nil || swarmEnded(st.Phase) {
		return ""
	}
	key := swarmBoardKey{status: st, rev: m.swarm.rev, width: m.viewport.Width, secs: m.elapsed.secs,
		frame: m.thinkingFrame % len(workingFrames), profile: lipgloss.ColorProfile()}
	swarmBoardCache.Lock()
	defer swarmBoardCache.Unlock()
	if swarmBoardCache.out == "" || swarmBoardCache.key != key {
		swarmBoardCache.key, swarmBoardCache.out = key, drawSwarmBoard(*st, m.swarm.steps, key)
	}
	return swarmBoardCache.out
}

// swarmBoardKey is what the board is drawn from.
type swarmBoardKey struct {
	status      *protocol.SwarmStatus // replaced, never changed, when a status comes
	rev         int
	width, secs int
	frame       int
	profile     termenv.Profile
}

var swarmBoardCache struct {
	sync.Mutex
	key swarmBoardKey
	out string
}

// drawSwarmBoard draws the board.
func drawSwarmBoard(st protocol.SwarmStatus, steps map[string][]activityView, k swarmBoardKey) string {
	boxed := k.width >= cardMinWidth
	inner := k.width
	if boxed {
		inner -= promptBoxSides
	}
	merged, done := 0, 0
	for _, u := range st.Units {
		switch u.Status {
		case protocol.SwarmUnitMerged:
			merged++
			done++
		case protocol.SwarmUnitDone:
			done++
		}
	}
	said := "Swarm · " + swarmPhaseWords(st.Phase)
	if len(st.Units) > 0 {
		said += fmt.Sprintf(" · %d of %d units done", done, len(st.Units))
	}
	rows := []string{panelHeader(said, k.secs, inner)}
	meta := swarmAmountText(st.Spent) + " of " + swarmAmountText(st.Budget)
	if n := len(st.Waiting); n > 0 {
		meta += fmt.Sprintf(" · %d question%s waiting (%s)", n, plural(n), sanitizeText(strings.Join(st.Waiting, ", ")))
	}
	rows = append(rows, statusLineStyle.Render(meta))
	if st.Autopilot != "" {
		rows = append(rows, inkNoteStyle.Render("autopilot: "+oneLine(sanitizeText(st.Autopilot))))
	}
	waiting := map[string]bool{}
	for _, w := range st.Waiting {
		waiting[w] = true
	}
	units := map[string]protocol.SwarmUnit{}
	for _, u := range st.Units {
		units[u.ID] = u
	}
	children := orderedSwarmChildren(st.Children)
	for i, c := range children {
		branch := "├ "
		switch {
		case c.Kind == protocol.SwarmKindMaster:
			branch = ""
		case i == len(children)-1:
			branch = "└ "
		}
		rows = append(rows, swarmChildRow(c, branch, units[c.Unit], steps[c.ID], waiting[c.ID], k.frame))
	}
	if d := st.Diff; d != nil && d.Files > 0 {
		rows = append(rows, statusLineStyle.Render(fmt.Sprintf("merged so far: %d file%s, +%d −%d · /swarm diff after it ends",
			d.Files, plural(d.Files), d.Added, d.Removed)))
	}
	for i, r := range rows {
		if inner > 0 && ansi.StringWidth(r) > inner {
			rows[i] = ansi.Truncate(r, inner, "…")
		}
	}
	if !boxed {
		return strings.Join(rows, "\n")
	}
	return boxRows(rows, k.width, false)
}

// orderedSwarmChildren puts the master first, then readers, then writers and
// integrators, each kind in the order the daemon gave.
func orderedSwarmChildren(children []protocol.SwarmChild) []protocol.SwarmChild {
	rank := func(kind string) int {
		switch kind {
		case protocol.SwarmKindMaster:
			return 0
		case protocol.SwarmKindReader:
			return 1
		}
		return 2
	}
	out := make([]protocol.SwarmChild, 0, len(children))
	for r := 0; r <= 2; r++ {
		for _, c := range children {
			if rank(c.Kind) == r {
				out = append(out, c)
			}
		}
	}
	return out
}

// swarmChildRow is one agent's row.
func swarmChildRow(c protocol.SwarmChild, branch string, u protocol.SwarmUnit, steps []activityView, asking bool, frame int) string {
	glyph, glyphStyle := swarmChildGlyph(c.State)
	if c.State == protocol.SwarmChildRunning {
		glyph = workingFrames[frame]
	}
	if asking {
		glyph, glyphStyle = "?", inkNoteStyle
	}
	id := sanitizeText(c.ID)
	label := id
	switch {
	case u.Title != "":
		label += " " + sanitizeText(u.Title)
	case c.Unit != "":
		label += " " + sanitizeText(c.Unit)
	case c.Kind == protocol.SwarmKindMaster:
		label += " directing"
	}
	row := statusLineStyle.Render(branch) + glyphStyle.Render(glyph) + " " + assistantStyle.Render(label)
	var parts []string
	switch {
	case asking:
		parts = append(parts, "waiting for your answer")
	case c.State == protocol.SwarmChildRunning || c.State == protocol.SwarmChildSpawned:
		if n := len(steps); n > 0 {
			parts = append(parts, strings.TrimSpace(steps[n-1].verb+" "+steps[n-1].target))
		} else if c.Doing != "" {
			parts = append(parts, oneLine(sanitizeText(c.Doing)))
		}
	case c.Detail != "":
		parts = append(parts, oneLine(sanitizeText(c.Detail)))
	}
	if c.Seconds > 0 {
		parts = append(parts, elapsedText(c.Seconds))
	}
	if c.Calls > 0 {
		parts = append(parts, fmt.Sprintf("%d call%s", c.Calls, plural(c.Calls)))
	}
	switch c.Check {
	case "passed":
		parts = append(parts, "check passed")
	case "failed":
		parts = append(parts, "check failed")
	}
	if c.Idle >= 60 && c.State == protocol.SwarmChildRunning && !asking {
		parts = append(parts, "no progress for "+elapsedText(c.Idle))
	}
	switch c.Drift { // the daemon's guard (daemon/swarmguard.go)
	case "warn":
		parts = append(parts, "⚠ may be drifting from its unit")
	case "stopped":
		parts = append(parts, "⚠ stopped for drifting")
	}
	if len(parts) > 0 {
		row += "  " + statusLineStyle.Render(strings.Join(parts, " · "))
	}
	return row
}

// swarmChildGlyph marks an agent's state.
func swarmChildGlyph(state string) (string, lipgloss.Style) {
	switch state {
	case protocol.SwarmChildDone:
		return "✓", lipgloss.NewStyle().Foreground(colorGreen)
	case protocol.SwarmChildFailed:
		return "✗", diffRemovedStyle
	case protocol.SwarmChildStuck:
		return "!", diffRemovedStyle
	case protocol.SwarmChildCancelled:
		return "–", statusLineStyle
	case protocol.SwarmChildSpawned:
		return "○", statusLineStyle
	}
	return "●", activityTargetStyle
}

// swarmTimelineWidth is how many columns the end card's timeline spans.
const swarmTimelineWidth = 40

// renderSwarmEnd is the end card: how the swarm ended, each unit's result,
// the whole check, the change, the spend, and when each agent worked, with the
// speedup -- the writers' time added up, over the swarm's wall-clock time.
func renderSwarmEnd(st protocol.SwarmStatus) string {
	merged := 0
	for _, u := range st.Units {
		if u.Status == protocol.SwarmUnitMerged || u.Status == protocol.SwarmUnitDone {
			merged++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Swarm %s %s in %s · %s of %s · %d of %d unit%s finished\n", sanitizeText(st.ID),
		swarmPhaseWords(st.Phase), elapsedText(st.Seconds), swarmAmountText(st.Spent), swarmAmountText(st.Budget),
		merged, len(st.Units), plural(len(st.Units)))
	if st.Detail != "" {
		b.WriteString(oneLine(sanitizeText(st.Detail)) + "\n")
	}
	byChild := map[string]protocol.SwarmChild{}
	for _, c := range st.Children {
		byChild[c.ID] = c
	}
	for _, u := range st.Units {
		line := fmt.Sprintf("  %s %s", swarmUnitGlyph(u.Status), sanitizeText(u.ID))
		if u.Title != "" {
			line += " " + sanitizeText(u.Title)
		}
		if c, ok := byChild[u.Child]; ok {
			if c.Seconds > 0 {
				line += " · " + elapsedText(c.Seconds)
			}
			if c.Check != "" {
				line += " · check " + c.Check
			}
			if c.Detail != "" && u.Status == protocol.SwarmUnitFailed {
				line += " · " + oneLine(sanitizeText(c.Detail))
			}
		}
		if u.Attempts > 1 {
			line += fmt.Sprintf(" · %d attempts", u.Attempts)
		}
		b.WriteString(line + "\n")
	}
	if st.Check != "" {
		verdict := "failed"
		if st.CheckPassed {
			verdict = "passed"
		}
		fmt.Fprintf(&b, "whole check: %s — %s\n", sanitizeText(st.Check), verdict)
	}
	if d := st.Diff; d != nil && d.Files > 0 {
		next := "the review follows"
		if st.Phase != protocol.SwarmPhaseDone {
			next = "/swarm review to see it (never applied without your yes)"
		}
		fmt.Fprintf(&b, "changes: %d file%s, +%d −%d — %s\n", d.Files, plural(d.Files), d.Added, d.Removed, next)
	}
	b.WriteString(swarmTimeline(st))
	return strings.TrimRight(b.String(), "\n")
}

// swarmTimeline draws when each writer and integrator worked, against the
// swarm's wall clock, and the speedup. "" when there is nothing to draw.
func swarmTimeline(st protocol.SwarmStatus) string {
	wall := st.Seconds
	var work int
	var rows []string
	for _, c := range st.Children {
		if c.Kind != protocol.SwarmKindWriter && c.Kind != protocol.SwarmKindIntegrator {
			continue
		}
		work += c.Seconds
		if wall <= 0 {
			continue
		}
		from := min(c.StartedAt*swarmTimelineWidth/wall, swarmTimelineWidth-1)
		length := max(c.Seconds*swarmTimelineWidth/wall, 1)
		length = min(length, swarmTimelineWidth-from)
		rows = append(rows, fmt.Sprintf("  %-4s %s%s", sanitizeText(c.ID), strings.Repeat(" ", from), strings.Repeat("▇", length)))
	}
	if len(rows) == 0 || wall <= 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("timeline:\n" + strings.Join(rows, "\n") + "\n")
	fmt.Fprintf(&b, "speedup: %.1f× (the writers' %s in %s)\n", float64(work)/float64(wall), elapsedText(work), elapsedText(wall))
	return b.String()
}

// swarmEnded says whether a swarm in phase has ended.
func swarmEnded(phase string) bool {
	switch phase {
	case protocol.SwarmPhaseDone, protocol.SwarmPhaseFailed, protocol.SwarmPhaseStopped:
		return true
	}
	return false
}

// swarmOver says whether the swarm st describes has ended.
func swarmOver(st protocol.SwarmStatus) bool { return swarmEnded(st.Phase) }

// swarmUnderway says whether st's plan was taken: the swarm is past planning
// and past waiting for the person's yes.
func swarmUnderway(st protocol.SwarmStatus) bool {
	return st.Phase != protocol.SwarmPhasePlanning && st.Phase != protocol.SwarmPhaseWaiting
}
