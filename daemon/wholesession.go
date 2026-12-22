package main

import "math"

// THE WHOLE SESSION STAYS, AND THE MODEL IS SENT ALL OF IT UNTIL IT IS FULL
// (owner, 2026-12-22: "the agent must be able to use/read the session, and only
// should be compacted when the memory gets full, also the session all chats and
// content must be there. Nothing should be erased until the user either deletes
// it or closes the session").
//
// Three things cut a chat before it was full, and all three are gone:
//
//   - A COUNT. Every model whose window is unknown or under about 370K tokens
//     was sent the newest twelve messages (maxHistoryTurns), and the rest were
//     folded into a summary -- or simply left out where no fold could be made --
//     after six exchanges, however short they were. Now only the bytes decide:
//     a share of the model's window (historyBytesBudget, foldBudgetBytes), and
//     past it the oldest part is folded into a summary. A model whose window is
//     not known keeps maxHistoryBytes (about 73K tokens) as its assumed size,
//     and a provider that refuses a request as too long teaches the real one
//     (learnedWindowFor).
//   - THE HANDSHAKE READ the newest twelve messages of the stored chat, so a
//     client that connected to a chat saw only its end. It reads the whole chat.
//   - THE STORE kept at most maxTurnsPerWorkspace messages of a chat and deleted
//     the oldest past that. The terminal's chat is never cut: it lives for one
//     session -- a start, ctrl+n, or a quit that was told "not saved, will be
//     erased" starts a new one -- so it cannot grow without end, and what is
//     erased is erased by the person. The editor's chat, which outlives a
//     session, keeps its bound (owner: the editor is not changed now).
//
// What is still not sent: a tool's OUTPUT. An agent turn is kept as what it said
// and which tools it ran (D11, agentturn.go): file contents and command output
// stay out of the history, as they always have, and are read again when needed.

// historyNoTurnCap and historyNoBytesCap are "no limit" for prepareHistoryWithin.
const (
	historyNoTurnCap  = math.MaxInt32
	historyNoBytesCap = math.MaxInt
)

// historyCountCap is the count of messages past which the oldest are folded:
// none. A var only so the fold tests, which are about how a fold is made and not
// about when, can bring folds on after a few short exchanges as the old count did
// (fold_test.go newFoldDaemon).
var historyCountCap = historyNoTurnCap

// wholeChat is loadRecentTurnsAt's limit for every turn: SQLite's LIMIT -1.
const wholeChat = -1

// prunedChat reports whether a chat is bounded by maxTurnsPerWorkspace: every
// chat but the terminal's.
func prunedChat(sc chatScope) bool { return sc.Surface != SurfaceTerminal }
