package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"mochiii/protocol"
)

// /SWARM IN THE TERMINAL (docs/SWARM_DESIGN.md, milestone S6). One goal is
// split into units that agents work at the same time; the daemon directs them
// and streams a SwarmStatus whenever something changes. Here:
//
//   - /swarm <goal> starts one; /swarm alone shows where the latest stands;
//     resume, review, diff and log <child> act on it; budget sets the next
//     one's budget, as /task budget does.
//   - the plan card is an approval question (ApprovalExtras.SwarmPlan): enter
//     starts the swarm and is its grant, e asks for a new plan, esc drops it
//     (swarmplanedit.go). Auto-approve never answers it. The plan is also
//     written into the chat when the swarm starts, as its record.
//   - the board (swarmboard.go) is drawn under the chat while the swarm runs:
//     one row per agent, as a tree, each with its latest step.
//   - a swarm child's steps go to the board, not into the chat: four agents
//     writing steps into one list would be unreadable. /swarm log shows them.
//   - the end card sums the swarm up when it ends.
//
// chat.go, stream.go, slash.go and inline.go are files the retrieval eval
// reads, so they keep their lines: the hooks into them replace lines in place.

// swarmUsage is the reply to a bare /swarm with nothing to show.
const swarmUsage = "usage: /swarm <goal>  — split a goal into units worked at once, each in its own copy\n" +
	"       /swarm  shows the latest swarm · resume [id] · review [id] · diff · log <w1|r1|master> · budget [<n>m] [$<x>] [<n> calls]\n" +
	"       while one runs: tell <worker> <text> · stop <worker|all> · restart <worker>\n" +
	"       /swarm race <goal>  — competing attempts at one fault, each from a different hypothesis"

func init() {
	// Appended here, not listed in slash.go's catalog, so slash.go keeps its
	// lines. A local command: it reaches handleExtraSlash (rules.go).
	slashCatalog = append(slashCatalog, slashDef{Name: "swarm", Kind: slashLocal,
		Summary: "split a goal into units agents work at once, then join them (/swarm <goal>) · resume · review · diff · log · budget"})
}

// swarmStatusMsg carries a swarm's status (protocol.SwarmStatus).
type swarmStatusMsg struct {
	status protocol.SwarmStatus
	steer  *swarmSteerReply // instead, the answer to /swarm tell, stop or restart (swarmsteer.go)
}

// swarmFields are a swarm request's fields (protocol.PromptExtras).
type swarmFields struct {
	goal, action, id, child string
	race                    bool // /swarm race <goal> (swarmrace.go)
}

// promptExtras is the request's PromptExtras: the skill run for it, and a
// swarm's fields.
func (t taskFields) promptExtras(clientPID int) protocol.PromptExtras {
	// ClientPID: what the question starts to keep running stops when this app quits (daemon/bgprocess.go).
	return protocol.PromptExtras{Skill: t.skill, ClientPID: clientPID, Swarm: t.swarm.goal != "", SwarmAction: t.swarm.action,
		SwarmID: t.swarm.id, SwarmChild: t.swarm.child, SwarmRace: t.swarm.race}
}

// withSwarmCap adds CapSwarm to the capabilities a question is asked with.
func withSwarmCap(caps []string) []string {
	return append(append([]string(nil), caps...), protocol.CapSwarm)
}

// swarmState is what the terminal keeps of swarms.
type swarmState struct {
	// active says the turn in flight is a swarm's: its children's steps go to
	// the board.
	active bool
	// status is the latest SwarmStatus; it outlives the turn, for /swarm.
	status *protocol.SwarmStatus
	// steps are each child's steps this turn, newest last, at most
	// swarmStepsKept each: the board shows the newest, /swarm log the rest
	// when the daemon has no log to give.
	steps map[string][]activityView
	// rev counts changes to steps, so the board is redrawn only when one came.
	rev int
	// planShown and endShown name the swarm whose plan and end card are in
	// the chat already.
	planShown, endShown string
	// edit is the change being written to the plan card (swarmplanedit.go).
	edit swarmPlanEdit
	// stream is the stream of the turn the swarm's statuses came on: the board
	// is drawn only while that turn is in flight, so a swarm stopped with esc
	// is not drawn again under the next, ordinary turn.
	stream chan tea.Msg
	// budget is the next swarm's budget, from /swarm budget.
	budget *protocol.TaskBudget
}

const swarmStepsKept = 40

// swarmCommand handles /swarm.
//
// A GOAL MAY BEGIN WITH A SUBCOMMAND'S WORD, as /task's may (task.go): "/swarm
// review the auth module" is a swarm, not a review. resume, review and diff
// count as subcommands only on their own or with a swarm ID, log (and tell,
// stop and restart, swarmsteer.go) only on their own or with a
// child's name, and budget only when what follows reads as a budget (or was
// plainly meant as one). Anything else is a goal.
func (m chatModel) swarmCommand(args string) (tea.Model, tea.Cmd) {
	args = strings.TrimSpace(args)
	verb, rest, _ := strings.Cut(args, " ")
	rest = strings.TrimSpace(rest)
	if sv, srest, ok := steerCommand("/swarm " + args); ok { // swarmsteer.go: they act on a running swarm, so a turn may be in flight
		return m.swarmSteer(sv, srest)
	}
	if m.turnInFlight() {
		return m.sayLocally("a turn is running: /swarm waits until it ends (esc stops it)")
	}
	idOnly := rest == "" || taskIDShape.MatchString(rest) // swarms are named as tasks are
	switch word := strings.ToLower(verb); {
	case word == "":
		if m.swarm.status == nil {
			return m.sayLocally(swarmUsage)
		}
		return m.sayLocally(swarmSummary(*m.swarm.status))
	case word == "budget" && (rest == "" || looksLikeTaskBudget(rest) || triesTaskBudget(rest)):
		return m.sayLocally(m.setSwarmBudget(rest))
	case (word == protocol.SwarmActionResume || word == protocol.SwarmActionReview || word == protocol.SwarmActionDiff) && idOnly:
		return m.beginSwarmTurn("/swarm "+args, swarmFields{action: word, id: m.swarmIDOr(rest)})
	case word == protocol.SwarmActionLog && rest == "":
		return m.sayLocally("usage: /swarm log <child>  — master, r1…r3, w1…, i1…")
	case word == protocol.SwarmActionLog && validSwarmChild(strings.ToLower(rest)):
		return m.beginSwarmTurn("/swarm "+args, swarmFields{action: word, id: m.swarmIDOr(""), child: strings.ToLower(rest)})
	case word == "race" && rest == "":
		return m.sayLocally("usage: /swarm race <goal>  — two or three attempts at once, each from a different hypothesis; the first to pass wins")
	case word == "race" && isRaceGoal(rest):
		return m.beginSwarmTurn("/swarm "+args, swarmFields{goal: rest, race: true})
	}
	return m.beginSwarmTurn("/swarm "+args, swarmFields{goal: args})
}

// swarmIDOr is the swarm an action names: id when one is given, else this
// session's latest swarm, else the workspace's latest.
func (m chatModel) swarmIDOr(id string) string {
	switch {
	case id != "":
		return id
	case m.swarm.status != nil && m.swarm.status.ID != "":
		return m.swarm.status.ID
	}
	return protocol.SwarmLatest
}

// validSwarmChild says whether s names a child: master, or a letter of
// r, w or i followed by a number.
func validSwarmChild(s string) bool {
	if s == protocol.SwarmKindMaster {
		return true
	}
	if len(s) < 2 || len(s) > 4 || !strings.ContainsRune("rwi", rune(s[0])) {
		return false
	}
	for _, c := range s[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s[1] != '0'
}

// beginSwarmTurn sends a swarm request as a turn.
func (m chatModel) beginSwarmTurn(shown string, f swarmFields) (tea.Model, tea.Cmd) {
	m.swarm.active = f.action == "" || f.action == protocol.SwarmActionResume
	m.swarm.stream = nil // the first status of the turn says which stream is the swarm's
	m.swarm.steps = map[string][]activityView{}
	m.swarm.rev++
	prompt := f.goal
	if prompt == "" {
		prompt = shown
	}
	var budget *protocol.TaskBudget
	if m.swarm.active {
		budget = m.swarm.budget
	}
	return m.beginTaskTurn(shown, prompt, "", taskFields{budget: budget, swarm: f})
}

// swarmDefaultBudgetText is the daemon's default budget for a swarm, as
// daemon/swarmturn.go sets it (swarmDefaultUSD, swarmDefaultCalls).
const swarmDefaultBudgetText = "$2.00 and 600 model calls"

// setSwarmBudget sets the next swarm's budget; "" says what it is.
func (m *chatModel) setSwarmBudget(args string) string {
	if args == "" {
		if m.swarm.budget == nil {
			return "swarm budget: the daemon's default, " + swarmDefaultBudgetText
		}
		return "swarm budget: " + describeTaskBudget(m.swarm.budget)
	}
	if strings.EqualFold(args, "default") || strings.EqualFold(args, "reset") {
		m.swarm.budget = nil
		return "swarm budget: back to the daemon's default"
	}
	b, err := parseTaskBudget(args) // task.go: the same words as /task budget
	if err != nil {
		return "swarm budget: " + err.Error()
	}
	if b.Minutes > 0 {
		// Taken and dropped would be worse than refused: the person would
		// think the swarm stops at that time.
		return "swarm budget: a swarm's budget is dollars and model calls; it has no time limit (/swarm budget $3 900 calls)"
	}
	m.swarm.budget = b
	return "swarm budget for the next swarm: " + describeTaskBudget(b)
}

// handleStatus takes a long task's status or a swarm's (chat.go routes both here).
func (m chatModel) handleStatus(msg tea.Msg) (tea.Model, tea.Cmd) {
	if st, ok := msg.(swarmStatusMsg); ok && st.steer != nil {
		return m.handleSwarmSteer(st.steer) // swarmsteer.go
	}
	if st, ok := msg.(swarmStatusMsg); ok {
		return m.handleSwarmStatus(st)
	}
	return m.handleTaskStatus(msg.(taskStatusMsg))
}

// handleSwarmStatus keeps the latest status, and adds the plan to the chat once
// the swarm is under way, and the end card once it is over (swarmboard.go).
func (m chatModel) handleSwarmStatus(msg swarmStatusMsg) (tea.Model, tea.Cmd) {
	if m.streamCh == nil {
		return m, nil // a stray message from an already-abandoned stream
	}
	st := msg.status
	m.swarm.status = &st
	if m.swarm.active && m.swarm.stream == nil {
		m.swarm.stream = m.streamCh
	}
	if st.ID != "" && len(st.Units) > 0 && m.swarm.planShown != st.ID && swarmUnderway(st) {
		m.swarm.planShown = st.ID
		m.appendTurn(turn{role: roleSystem, text: swarmPlanRecord(st)})
	}
	if swarmOver(st) && st.ID != "" && m.swarm.endShown != st.ID && m.swarm.active {
		m.swarm.endShown = st.ID
		m.appendTurn(turn{role: roleAssistant, text: renderSwarmEnd(st), verbatim: true, local: true})
	}
	m.refreshViewport()
	return m, waitForNext(m.streamCh)
}

// handleActivity sends a swarm child's step to the board, and every other
// step to the chat (handleToolActivity).
func (m chatModel) handleActivity(msg toolActivityMsg) (tea.Model, tea.Cmd) {
	a := msg.activity
	if a.Agent == "" || !m.swarm.active || m.streamCh == nil {
		return m.handleToolActivity(msg)
	}
	if v, ok := activityFor(a); ok {
		if m.swarm.steps == nil {
			m.swarm.steps = map[string][]activityView{}
		}
		id := sanitizeText(a.Agent)
		steps := m.swarm.steps[id]
		// One row per call: a call's later phase replaces its earlier one.
		if n := len(steps); n > 0 && steps[n-1].verb == v.verb && steps[n-1].target == v.target &&
			steps[n-1].state == activityRunning {
			steps[n-1] = v
		} else {
			steps = append(steps, v)
		}
		if len(steps) > swarmStepsKept {
			steps = steps[len(steps)-swarmStepsKept:]
		}
		m.swarm.steps[id] = steps
		m.swarm.rev++
	}
	m.refreshViewport()
	return m, waitForNext(m.streamCh)
}

// swarmApproval is how a question is asked in words: the plan card for a
// swarm's plan, a worker's question with its name, and every other question
// as editApproval (diffview.go) asks it.
func swarmApproval(req protocol.ToolApprovalRequest, width int) (question, code string) {
	if p := req.SwarmPlan; p != nil {
		return swarmPlanQuestion(*p), "\n" + swarmPlanBody(*p)
	}
	question, code = editApproval(req, width)
	if agent := sanitizeText(req.Agent); agent != "" {
		question = agent + " asks: " + question
	}
	return question, code
}

// swarmPlanQuestion is the plan card's question.
func swarmPlanQuestion(p protocol.SwarmPlan) string {
	if a := p.Added; a != nil {
		return fmt.Sprintf("Add a unit to the running swarm? %s proposes it; auto-approve is on, so this is your only "+
			"look before its work is applied", sanitizeText(a.By))
	}
	return fmt.Sprintf("Start this swarm? %d unit%s, %s", len(p.Units), plural(len(p.Units)), swarmAmountText(p.Budget))
}

// swarmPlanBody lists the plan: each unit with its files, what it waits for
// and its check, and the grant's line.
func swarmPlanBody(p protocol.SwarmPlan) string {
	var b strings.Builder
	for _, u := range p.Units {
		b.WriteString(swarmUnitLine(u) + "\n")
	}
	if a := p.Added; a != nil && a.Why != "" {
		b.WriteString("  why: " + oneLine(sanitizeText(a.Why)) + "\n")
	}
	grant := p.Grant
	if grant == "" {
		grant = protocol.SwarmGrantLine
	}
	b.WriteString(inkNoteStyle.Render(sanitizeText(grant)))
	return b.String()
}

// swarmUnitLine is one unit of a plan in one line.
func swarmUnitLine(u protocol.SwarmUnit) string {
	line := "  " + sanitizeText(u.ID)
	if u.Title != "" {
		line += " · " + sanitizeText(u.Title)
	}
	if len(u.Owns) > 0 {
		line += "  owns " + sanitizeText(strings.Join(u.Owns, ", "))
	}
	if len(u.Deps) > 0 {
		line += "  after " + sanitizeText(strings.Join(u.Deps, ", "))
	}
	if u.Check != "" {
		line += "  check: " + sanitizeText(u.Check)
	}
	return line
}

// swarmPlanRecord is the plan as it is written into the chat when the swarm
// starts: on screen whoever answered the card, the person or auto-approve.
func swarmPlanRecord(st protocol.SwarmStatus) string {
	lines := []string{fmt.Sprintf("swarm %s: %d unit%s", sanitizeText(st.ID), len(st.Units), plural(len(st.Units)))}
	for _, u := range st.Units {
		lines = append(lines, swarmUnitLine(u))
	}
	return strings.Join(lines, "\n")
}

// swarmAmountText is a budget or a spend in words.
func swarmAmountText(a protocol.SwarmAmount) string {
	var parts []string
	if a.USD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f", a.USD))
	}
	if a.Calls > 0 {
		parts = append(parts, fmt.Sprintf("%d calls", a.Calls))
	}
	if a.Minutes > 0 {
		parts = append(parts, fmt.Sprintf("%d min", a.Minutes))
	}
	if a.Tokens > 0 && a.USD == 0 {
		parts = append(parts, fmt.Sprintf("%d tokens", a.Tokens))
	}
	if len(parts) == 0 {
		return "no budget set"
	}
	return strings.Join(parts, " · ")
}

// swarmSummary is the reply to a bare /swarm: where the latest swarm stands.
func swarmSummary(st protocol.SwarmStatus) string {
	lines := []string{fmt.Sprintf("swarm %s · %s · %s · %s of %s", sanitizeText(st.ID), swarmPhaseWords(st.Phase),
		elapsedText(st.Seconds), swarmAmountText(st.Spent), swarmAmountText(st.Budget))}
	if st.Goal != "" {
		lines = append(lines, "goal: "+oneLine(sanitizeText(st.Goal)))
	}
	for _, u := range st.Units {
		lines = append(lines, fmt.Sprintf("  %s %s", swarmUnitGlyph(u.Status), strings.TrimSpace(swarmUnitLine(u))))
	}
	if st.Detail != "" {
		lines = append(lines, sanitizeText(st.Detail))
	}
	lines = append(lines, "/swarm resume · review · diff · log <child>")
	return strings.Join(lines, "\n")
}

// swarmPhaseWords says a phase in words.
func swarmPhaseWords(phase string) string {
	switch phase {
	case protocol.SwarmPhasePlanning:
		return "planning"
	case protocol.SwarmPhaseWaiting:
		return "waiting for you to start it"
	case protocol.SwarmPhaseRunning:
		return "running"
	case protocol.SwarmPhaseFinishing:
		return "finishing"
	case protocol.SwarmPhaseJoining:
		return "joining and checking"
	case protocol.SwarmPhaseDone:
		return "done"
	case protocol.SwarmPhaseFailed:
		return "failed"
	case protocol.SwarmPhaseStopped:
		return "stopped"
	}
	return sanitizeText(phase)
}

// swarmUnitGlyph marks a unit's status.
func swarmUnitGlyph(status string) string {
	switch status {
	case protocol.SwarmUnitDone, protocol.SwarmUnitMerged:
		return "✓"
	case protocol.SwarmUnitFailed:
		return "✗"
	case protocol.SwarmUnitRunning:
		return "●"
	}
	return "○"
}
