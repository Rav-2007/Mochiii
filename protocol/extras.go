package protocol

// WIRE FIELDS GROW HERE, NOT IN protocol.go (2026-11-27).
//
// The retrieval eval indexes this repository in fixed windows of lines, so a
// line added high in protocol.go moves every window under it -- measured twice
// (workspacetag.go has the story). So the messages that keep gaining fields
// each embed ONE struct defined in this file, written into protocol.go in the
// place of a line that was there before. encoding/json promotes an embedded
// struct's fields, so on the wire they are ordinary keys of the same object:
// nothing about the message's shape says where in the Go source a field lives.

// HistoryExtras is embedded in HistoryResponse.
type HistoryExtras struct {
	// Usage, on HistoryCompact's answer, is what writing the summary cost: a
	// model call like any other, so the client's /usage counts it. Additive.
	Usage *TurnUsage `json:"usage,omitempty"`
	// FoldedSaved, on HistorySave's answer, says the saved copy took the
	// earlier messages the client sent (HistoryRequestExtras.Folded) in place of
	// the summary standing in for them. Additive.
	FoldedSaved bool `json:"folded_saved,omitempty"`
	// Rewind is HistoryRewind's answer (rewind.go). Additive.
	Rewind *RewindResult `json:"rewind,omitempty"`
	// Session is HistoryCutOff's answer (sessionoffer.go). Additive.
	Session *SessionOffer `json:"session,omitempty"`
	// Unreviewed, on HistoryCurrent's answer to a request that asked for them, is
	// the edits of cut-off turns that nobody has reviewed yet, for the ordinary
	// review; UnreviewedLost says there were more, too large to keep. Additive.
	Unreviewed     []EditBlockWire `json:"unreviewed,omitempty"`
	UnreviewedLost bool            `json:"unreviewed_lost,omitempty"`
}

// TokenExtras is embedded in TokenResponse.
type TokenExtras struct {
	// Fold, on a message of its own ahead of the answer, says the daemon
	// summarised the oldest part of the conversation instead of dropping it
	// (fold.go). Sent only to a client that declared CapFold. Additive.
	Fold *FoldInfo `json:"fold,omitempty"`
	// SkillDraft, on the Done of a TaskActionSkill request, is the skill the
	// model drafted from a finished task, for the client to show and write
	// only on the user's yes (skilldraft.go). Additive.
	SkillDraft *SkillFetch `json:"skill_draft,omitempty"`
	// Attached, on a message of its own ahead of the answer, is what the
	// daemon did with each file the question mentioned (attached.go). Sent
	// only when the request carried one. Additive.
	Attached []AttachedFile `json:"attached,omitempty"`
	// SwarmStatus is a swarm's whole state (swarm.go), sent whenever it
	// changes, only to a client that declared CapSwarm. Additive.
	SwarmStatus *SwarmStatus `json:"swarm_status,omitempty"`
}

// HistoryRequestExtras is embedded in HistoryRequest.
type HistoryRequestExtras struct {
	// Folded, on HistorySave, is the conversation's earlier part as the client
	// still shows it: the messages a fold summarised and the daemon no longer
	// keeps. The saved copy then holds them in place of the summary. Used only
	// for a chat that was never saved and begins with a summary; ignored
	// otherwise. Additive.
	Folded []Turn `json:"folded,omitempty"`
	// Rewind is HistoryRewind's request (rewind.go). Additive.
	Rewind *RewindRequest `json:"rewind,omitempty"`
	// Unreviewed, on HistoryCurrent, asks for the edits of cut-off turns too, and
	// says the client has the window's session to itself: a turn still running for
	// a terminal that is gone is stopped. Additive.
	Unreviewed bool `json:"unreviewed,omitempty"`
}

// HandshakeExtras is embedded in HandshakeResponse.
type HandshakeExtras struct {
	// Instructions is this project's MOCHIII.md as the daemon sees it
	// (instructions.go), sent only to a client that declared CapInstructions,
	// and only when there is a file or an answer to report. Additive.
	Instructions *InstructionsState `json:"instructions,omitempty"`
	// TaskOffer is the workspace's latest long task when it was cut off and has
	// not been offered since (taskoffer.go), sent only to a client that
	// declared CapTaskOffer. Additive.
	TaskOffer *TaskOffer `json:"task_offer,omitempty"`
	// SwarmOffer is the workspace's latest swarm when it was cut off and has not
	// been offered since (swarmoffer.go), sent only to a client that declared
	// CapSwarmOffer. Additive.
	SwarmOffer *SwarmOffer `json:"swarm_offer,omitempty"`
	// SessionOffer is this project's newest terminal session when it was cut off
	// and has not been told about since (sessionoffer.go), sent only to a client
	// that declared CapSessionOffer. Additive.
	SessionOffer *SessionOffer `json:"session_offer,omitempty"`
}

// PromptExtras is embedded in PromptRequest.
type PromptExtras struct {
	// Skill names a skill the user ran for this question (`/skills <name> ...`,
	// `--skill`; instructions.go): the daemon puts it beside the question and,
	// when its allowed-tools names tools, gives the turn only those. Additive.
	Skill string `json:"skill,omitempty"`
	// TaskReview is how the review of Task's changes ended, sent with
	// TaskActionReviewed (taskreview.go). Additive.
	TaskReview *TaskReview `json:"task_review,omitempty"`
	// Swarm says the prompt is the goal of a swarm to start (swarm.go). The
	// goal goes only as the prompt, so the daemon scrubs it like any question
	// before anything keeps it. Sent only by a client that declared CapSwarm.
	// Additive.
	Swarm bool `json:"swarm,omitempty"`
	// SwarmAction is one of the SwarmAction* values; "" starts Swarm.
	SwarmAction string `json:"swarm_action,omitempty"`
	// SwarmID names the swarm an action is about: an ID from a SwarmStatus,
	// or SwarmLatest. Additive.
	SwarmID string `json:"swarm_id,omitempty"`
	// SwarmChild names the child SwarmActionLog is about (w2, r1, master).
	SwarmChild string `json:"swarm_child,omitempty"`
	// SwarmText is what SwarmActionTell gives the worker. Additive.
	SwarmText string `json:"swarm_text,omitempty"`
	// SwarmRace asks, with a new swarm's goal, for competing attempts at it
	// (/swarm race <goal>): the master must plan a race unit. Additive.
	SwarmRace bool `json:"swarm_race,omitempty"`
	// ClientPID is the asking app's process id. What a question starts to keep
	// running (run_command keep_running, daemon/bgprocess.go) stops when that
	// process is gone: the daemon outlives the app. 0 when unknown. Additive.
	ClientPID int `json:"client_pid,omitempty"`
}

// ApprovalExtras is embedded in ToolApprovalRequest.
type ApprovalExtras struct {
	// Auto is the daemon's answer for a client whose auto-approve is on: ONE
	// RULE FOR EVERY CLIENT (daemon/autorule.go), so the terminal and VS Code
	// never answer the same call differently. nil from a daemon that predates
	// it: auto-approve then answers nothing, and the person is asked. Additive.
	Auto *AutoVerdict `json:"auto,omitempty"`
	// Agent names the worker of a swarm that asks (docs/SWARM_DESIGN.md):
	// several workers share one connection, and their questions reach the
	// person one at a time, so each says whose it is. "" for every other turn.
	// Additive.
	Agent string `json:"agent,omitempty"`
	// SwarmPlan, when set, makes this question the plan card (swarm.go): yes
	// starts the swarm and is its grant; no ends it. Additive.
	SwarmPlan *SwarmPlan `json:"swarm_plan,omitempty"`
}

// AutoVerdict is whether auto-approve may answer one call.
type AutoVerdict struct {
	// Asks is why auto-approve leaves this call to the person, in words for
	// them ("it uses an account or key of yours (gh)"); "" means
	// it may answer yes.
	Asks string `json:"asks,omitempty"`
}
