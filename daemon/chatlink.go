package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// IS THE CURRENT CHAT SAVED? Leaving, ctrl+n and /resume erase it without a word
// when it is, so a wrong yes loses work.
//
// It used to be answered by counting: the link recorded how many turns the chat had
// when it was saved. FOUND 2026-12-31: save, /rewind one question, ask another, and
// the count is the same while the newest exchange is in no saved copy. /history said
// "saved", /exit asked nothing, and the exchange was gone. The link now records which
// turns they were.

// turnsSum names turns by role and text, the way extendSaved compares them: a
// resumed turn can be stored with a new time.
func turnsSum(turns []storedTurn) string {
	h := sha256.New()
	for _, t := range turns {
		for _, part := range []string{t.Role, t.Content} {
			_, _ = h.Write([]byte(strconv.Itoa(len(part)) + ":" + part)) // a hash never fails a write
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// holds reports whether current is what was saved. A link written before it had a
// sum can still only count.
func (l chatLink) holds(current []storedTurn) bool {
	return l.Turns == len(current) && (l.Sum == "" || l.Sum == turnsSum(current))
}

// linkedCopy reports whether the current chat has a saved copy that can be read.
// The link alone does not say: the copy may have been deleted since.
func (a *chatArchive) linkedCopy() bool {
	link := a.readLink()
	if link.ID == "" {
		return false
	}
	_, _, err := a.loadStored(link.ID)
	return err == nil
}

// keptForSave is the messages a fold took from the chat, as the daemon kept them for
// /rewind (foldkeep.go), for a save whose client did not send its own copy: after
// /resume last the screen begins with the summary too. Empty when there are none, and
// for a chat /compact shortened, whose full copy was saved then.
//
// FOUND 2026-12-31: such a save wrote the summary and what followed it, said
// "saved", and leaving then erased the only whole copy.
func (s *Server) keptForSave(ctx context.Context, sc chatScope) []storedTurn {
	rows, err := s.memory.turnRows(ctx, sc)
	if err != nil || len(rows) < 2 || !strings.HasPrefix(rows[1].Content, foldSummaryLead) {
		return nil
	}
	kept := readableTurns(s.foldedFor(sc, rows))
	if len(kept) == 0 || beginsChat(kept, strings.TrimPrefix(rows[0].Content, continuingPrefix)) {
		return kept
	}
	return append([]storedTurn{rows[0].storedTurn, rows[1].storedTurn}, kept...)
}

// beginsChat reports whether kept starts where the chat did: a summary's title is the
// chat's first question (planFold). It does not when foldkeep.go dropped the oldest to
// stay within its bounds, or a fold's messages could not be kept. The summary is then
// all there is of them, so it is saved in front of the rest.
func beginsChat(kept []storedTurn, title string) bool {
	for _, t := range kept {
		if t.Role == "user" && strings.TrimSpace(t.Content) != "" {
			return clipRunes(oneLine(strings.TrimPrefix(t.Content, continuingPrefix)), archiveTitleRunes) == title
		}
	}
	return false
}
