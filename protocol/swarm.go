package protocol

// A SWARM (docs/SWARM_DESIGN.md) as the terminal sees it. `/swarm <goal>`
// sends a PromptRequest with Swarm set to the goal; the daemon plans the work,
// asks the person to start it (the plan card, an approval question whose
// ApprovalExtras.SwarmPlan carries the plan), and streams a SwarmStatus on
// TokenResponse.SwarmStatus whenever something changes: one whole snapshot
// each time, so a client keeps only the latest.
//
// The fields ride in the *Extras structs of extras.go, so protocol.go keeps
// its lines (the retrieval eval reads it). Every field is additive: a client
// that does not declare CapSwarm is never sent a swarm, and a daemon that does
// not know Swarm treats the request as a question.

// CapSwarm declares a client that can start a swarm and show its status. A
// daemon refuses a Swarm request from a client that did not declare it.
const CapSwarm = "swarm"

// SwarmLatest is the SwarmID that means "this workspace's most recent swarm".
const SwarmLatest = "latest"

// PromptRequest.SwarmAction values. "" with Swarm set starts a new swarm.
const (
	// SwarmActionResume runs a stopped swarm on from its record.
	SwarmActionResume = "resume"
	// SwarmActionReview sends a swarm's merged changes for review without
	// calling the model.
	SwarmActionReview = "review"
	// SwarmActionDiff answers with the integration copy's diff as it stands.
	SwarmActionDiff = "diff"
	// SwarmActionLog answers with one child's log (SwarmChild names it).
	SwarmActionLog = "log"
	// The steering actions act on a running swarm, on a second connection
	// while the first carries the swarm. SwarmChild names the worker:
	// SwarmActionTell gives it SwarmText at its next segment;
	// SwarmActionStop stops it (SwarmChild "all": every worker);
	// SwarmActionRestart runs its unit again in a fresh copy.
	SwarmActionTell    = "tell"
	SwarmActionStop    = "stop"
	SwarmActionRestart = "restart"
)

// SwarmChildAll is the SwarmChild that SwarmActionStop takes for every worker.
const SwarmChildAll = "all"

// SwarmStatus.Phase values.
const (
	SwarmPhasePlanning  = "planning"  // the master is reading and planning
	SwarmPhaseWaiting   = "waiting"   // the plan card is waiting for the person
	SwarmPhaseRunning   = "running"   // writers and readers at work
	SwarmPhaseJoining   = "joining"   // the whole check and its repairs
	SwarmPhaseFinishing = "finishing" // the master was told to finish; the last units end
	SwarmPhaseDone      = "done"      // the whole check passed; the review follows
	SwarmPhaseFailed    = "failed"    // ended without a passing whole check
	SwarmPhaseStopped   = "stopped"   // esc, or the plan card was dropped
)

// SwarmChild.Kind values.
const (
	SwarmKindMaster     = "master"
	SwarmKindReader     = "reader"
	SwarmKindWriter     = "writer"
	SwarmKindIntegrator = "integrator"
)

// SwarmChild.State values.
const (
	SwarmChildSpawned   = "spawned"
	SwarmChildRunning   = "running"
	SwarmChildDone      = "done"
	SwarmChildFailed    = "failed"
	SwarmChildCancelled = "cancelled"
	SwarmChildStuck     = "stuck"
)

// SwarmUnit.Status values.
const (
	SwarmUnitPlanned = "planned"
	SwarmUnitRunning = "running"
	SwarmUnitDone    = "done"   // its check passed after its last edit
	SwarmUnitMerged  = "merged" // done, and merged into the integration copy
	SwarmUnitFailed  = "failed"
)

// SwarmStatus is where a swarm stands, whole.
type SwarmStatus struct {
	ID    string `json:"id"`
	Goal  string `json:"goal,omitempty"`
	Phase string `json:"phase"`
	// Seconds is how long the swarm has run, wall clock.
	Seconds int `json:"seconds"`
	// Spent and Budget are the swarm's whole budget and what it has used.
	Spent  SwarmAmount `json:"spent"`
	Budget SwarmAmount `json:"budget"`
	// Autopilot says why the daemon finishes the plan without the master
	// ("master unavailable, ..."); "" while the master directs.
	Autopilot string `json:"autopilot,omitempty"`
	// Waiting names the children with a question queued, oldest first.
	Waiting  []string     `json:"waiting,omitempty"`
	Units    []SwarmUnit  `json:"units,omitempty"`
	Children []SwarmChild `json:"children,omitempty"`
	// Diff is the integration copy's change so far.
	Diff *SwarmDiffStat `json:"diff,omitempty"`
	// Check is the whole check, once it has run: its command and verdict.
	Check       string `json:"check,omitempty"`
	CheckPassed bool   `json:"check_passed,omitempty"`
	// Detail says why a swarm that is no longer running stopped.
	Detail string `json:"detail,omitempty"`
}

// SwarmAmount is spend in the budget's units.
type SwarmAmount struct {
	USD     float64 `json:"usd,omitempty"`
	Calls   int     `json:"calls,omitempty"`
	Tokens  int     `json:"tokens,omitempty"`
	Minutes int     `json:"minutes,omitempty"`
}

// SwarmUnit is one unit of the plan.
type SwarmUnit struct {
	ID    string   `json:"id"`
	Title string   `json:"title,omitempty"`
	Owns  []string `json:"owns,omitempty"`
	Deps  []string `json:"deps,omitempty"`
	Check string   `json:"check,omitempty"`
	// Status is one of the SwarmUnit* values; "" in a plan not yet started.
	Status string `json:"status,omitempty"`
	// Child is the writer working it now, or that worked it last.
	Child    string `json:"child,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
}

// SwarmChild is one agent of the swarm.
type SwarmChild struct {
	ID    string `json:"id"` // master, r1.., w1.., i1..
	Kind  string `json:"kind"`
	State string `json:"state"`
	// Unit is the unit a writer works, or a reader's area.
	Unit string `json:"unit,omitempty"`
	// Doing is its latest step, in words ("Read api/status.go").
	Doing string `json:"doing,omitempty"`
	// Seconds is how long it ran: until now, or until it ended.
	Seconds int `json:"seconds"`
	// StartedAt is when it started, in seconds after the swarm did, for the
	// end card's timeline.
	StartedAt int `json:"started_at"`
	// Idle is how long since its last progress, not counting waits.
	Idle  int `json:"idle,omitempty"`
	Calls int `json:"calls,omitempty"`
	// Check is its unit's check result: "passed", "failed" or "" (none yet).
	Check string `json:"check,omitempty"`
	// Detail says why a child that ended did not finish.
	Detail string `json:"detail,omitempty"`
	// Drift is the guard's view of a writer: "watch", "warn", "stopped", or
	// "" when it sees nothing (daemon/swarmguard.go).
	Drift string `json:"drift,omitempty"`
}

// SwarmDiffStat sizes a diff.
type SwarmDiffStat struct {
	Files   int `json:"files"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
}

// SwarmPlan is the plan card: the plan the master made, for the person to
// start or drop. It rides on a ToolApprovalRequest; yes starts the swarm and
// is the swarm grant, no ends the swarm with nothing started.
type SwarmPlan struct {
	Goal   string      `json:"goal,omitempty"`
	Units  []SwarmUnit `json:"units"`
	Budget SwarmAmount `json:"budget"`
	// Grant is the one line that says what starting gives the workers.
	Grant string `json:"grant,omitempty"`
	// Added marks a card for one unit a worker proposed during the run, not
	// the master's plan. With auto-approve on, the person answers it; with it
	// off, the client answers yes by auto-approve's mark (Auto), and the unit
	// is listed in the review. A client that does not know it shows it as a
	// plan card: the person answers, the safe direction.
	Added *SwarmAdded `json:"added,omitempty"`
}

// SwarmAdded is who proposed a unit during the run, and why.
type SwarmAdded struct {
	By  string `json:"by"`
	Why string `json:"why,omitempty"`
}

// SwarmGrantLine is the plan card's line about the swarm grant (the owner's
// wording, docs/SWARM_DESIGN.md).
const SwarmGrantLine = "Workers run under auto-approve's rule; they stop for credentials, accounts and deletes."

// SwarmPlanAnswer is the answer to a plan card that asks for changes: a no
// (Decision ApprovalDeny), with Revise saying what to change. The master
// plans again with it instead of ending the swarm. A daemon that does not
// read Revise takes it for the plain no it also is, and the swarm ends with
// nothing started: never the unsafe direction.
type SwarmPlanAnswer struct {
	ToolApprovalResponse
	Revise string `json:"revise,omitempty"`
}

// SwarmReviseMax is the most characters a plan change may carry; a client
// stops taking more, and the daemon cuts what is longer.
const SwarmReviseMax = 1000

// FeatureSwarmUnattended: the daemon runs a swarm for an unattended client
// (`mochiii --swarm "<goal>"`): no plan card, the grant given as the first
// plan is taken, every command and network call still asked of the client,
// and the request's TaskBudget as the swarm's whole budget. A client must not
// send an unattended swarm to a daemon without it: an older daemon that does
// not know Swarm would answer the goal as a question, and one that does
// refuses an unattended swarm.
const FeatureSwarmUnattended = "swarm_unattended"
