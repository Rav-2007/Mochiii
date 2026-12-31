package protocol

import "time"

// A SESSION THAT WAS CUT OFF, OFFERED AT THE NEXT LAUNCH (docs/SESSION_RESUME.md;
// owner, 2026-12-30). The chat half of what taskoffer.go does for a long task: a
// client that declares CapSessionOffer on its launch connection is told, once,
// about the project's newest window that ended without its user ending it. One
// line, never a question, and no model is called.

// CapSessionOffer asks the daemon to report a session that was cut off
// (HandshakeExtras.SessionOffer). Declared on the launch connection only.
const CapSessionOffer = "session_offer"

// HistoryCutOff is the HistoryRequest action behind /resume last: the newest
// session that was cut off, told about already or not (HistoryExtras.Session);
// none is an answer without one. A daemon older than it says "unknown history
// action".
const HistoryCutOff = "cut_off"

// SessionOffer is a terminal window's chat whose window was cut off.
type SessionOffer struct {
	// Window is the window's id: the client that takes the session over goes on
	// under it, so the chat, its saved copy and its backups are the same ones.
	Window string `json:"window"`
	// Updated is when the session was last heard from.
	Updated time.Time `json:"updated"`
	// Questions is how many it holds, and Last the newest, shortened. It is the
	// user's own text read back from disk: sanitise it before a terminal sees it.
	Questions int    `json:"questions"`
	Last      string `json:"last,omitempty"`
	// Unfinished says the newest question was still being answered. Additive.
	Unfinished bool `json:"unfinished,omitempty"`
	// Unreviewed is how many edits were waiting for the user's review. Additive.
	Unreviewed int `json:"unreviewed,omitempty"`
}

// IncompleteInterrupted (IncompleteInfo.Reason): Mochiii or its terminal stopped
// while the question was being answered -- a crash, a kill, lost power -- so nobody
// chose to stop it, and edits it proposed may not have been applied. In the
// daemon's stored chat only: no Done is ever sent for such a turn.
const IncompleteInterrupted = "interrupted"

// HistoryReviewed is the HistoryRequest action a terminal sends when the review of
// a turn's edits ends, however it ended: the daemon kept them until then, in case
// the terminal did not live to finish it. A daemon older than it says "unknown
// history action".
const HistoryReviewed = "reviewed"
