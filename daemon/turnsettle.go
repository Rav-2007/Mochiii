package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"mochiii/editapply"
	"mochiii/protocol"
)

// WHAT A CUT-OFF TURN LEFT IS SETTLED HERE (turnjournal.go keeps it;
// docs/SESSION_RESUME.md).
//
// A turn's file that no running turn of this daemon owns belongs to a turn that was
// cut off. settleTurns puts it in its window's chat, once, as an exchange marked
// IncompleteInterrupted, and its edits wait for the review. One daemon serves a
// workspace, and it knows every turn it runs, so "nobody owns it" is a fact and not
// a guess.
//
// It runs when the window next asks for its chat or asks a question, and when the
// launch looks for a session to bring back.

// interruptedBeforeAnswering stands for the answer of a turn cut off before it had
// one (stoppedBeforeAnswering is the same for a turn its user stopped).
const interruptedBeforeAnswering = "(Interrupted before any answer was written.)"

// interruptedNote is incompleteHistoryNote for IncompleteInterrupted.
func interruptedNote(reason string) string {
	if reason != protocol.IncompleteInterrupted {
		return ""
	}
	return "\n\n[This turn was interrupted: Mochiii or its terminal stopped before it finished, which nobody chose. " +
		"The work above is real but unfinished, and edits it proposed may never have been applied: read the files " +
		"before relying on them.]"
}

// settleTurns saves in sc's chat every turn of its window that was cut off.
func (s *Server) settleTurns(sc chatScope) {
	dir := s.turnsDir(sc.Window)
	if dir == "" || s.memory == nil {
		return
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(names) == 0 {
		return
	}
	sort.Strings(names) // a turn's id begins with its time
	for _, path := range names {
		turn := strings.TrimSuffix(filepath.Base(path), ".json")
		if !validTaskID(turn) || s.turnRunning(turn) {
			continue
		}
		data, size, err := readBoundedFile(path, maxTurnRecord)
		var rec journalledTurn
		if err == nil && size <= maxTurnRecord {
			err = json.Unmarshal(data, &rec)
		}
		if os.IsNotExist(err) {
			continue // settled by another request of this window a moment ago
		}
		if err != nil || size > maxTurnRecord || rec.Turn != turn {
			s.logger.Printf("turn journal: a turn that was cut off cannot be read back: %v", err)
			_ = os.Remove(path)
			continue
		}
		if err := s.keepTextEdits(dir, rec); err != nil {
			s.logger.Printf("turn journal: %v", err)
		}
		// Removed only once it is saved: until then the next request tries again.
		if err := s.keepInterrupted(sc, rec, path); err != nil {
			s.logger.Printf("turn journal: saving a turn that was cut off: %v", err)
		}
	}
	_ = os.Remove(dir) // only when nothing is left in it
}

func (s *Server) turnRunning(turn string) bool {
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	return s.turns.byTurn[turn] != nil
}

// keepInterrupted appends rec to the chat, at the time it was last heard from, and
// removes its file. A turn that ended in the instant between its save and its
// file's removal is already the chat's newest exchange, and is not added twice.
func (s *Server) keepInterrupted(sc chatScope, rec journalledTurn, path string) error {
	ctx := context.Background()
	s.chatOf(sc).mu.Lock()
	defer s.chatOf(sc).mu.Unlock()
	if _, err := os.Stat(path); err != nil {
		return nil // another request had it first
	}
	rows, err := s.memory.turnRows(ctx, sc)
	if err != nil {
		return err
	}
	if n := len(rows); n >= 2 && rows[n-2].Role == "user" && rows[n-2].Content == rec.Question {
		if at, err := time.Parse(time.RFC3339Nano, rows[n-2].CreatedAt); err == nil && !at.Before(rec.Started) {
			return os.Remove(path)
		}
	}
	if strings.TrimSpace(rec.Question) != "" {
		answer := rec.Answer + summariseToolActivity(rec.Tools)
		if strings.TrimSpace(answer) == "" {
			answer = interruptedBeforeAnswering
		}
		if err := s.memory.appendTurnAt(ctx, sc, "user", rec.Question, rec.Updated); err != nil {
			return err
		}
		if err := s.memory.appendTurnAt(ctx, sc, "assistant", answer+incompleteHistoryNote(protocol.IncompleteInterrupted), rec.Updated); err != nil {
			return err
		}
		s.logger.Printf("a turn that was cut off is saved in its chat: %d byte(s) of answer, %d tool call(s)", len(rec.Answer), len(rec.Tools))
	}
	return os.Remove(path)
}

// editsWaiting is what a client is sent for review.
type editsWaiting struct {
	blocks []protocol.EditBlockWire
	lost   bool // there were more, too large to keep
}

// settleForClient settles sc's turns for a client about to be sent its chat, and
// returns the edits waiting for review when it asked for them.
func (s *Server) settleForClient(sc chatScope, wantsEdits bool) editsWaiting {
	if sc.Window == "" {
		return editsWaiting{}
	}
	if wantsEdits {
		s.abandonTurns(sc.Window)
	}
	s.settleTurns(sc)
	if !wantsEdits {
		return editsWaiting{}
	}
	return s.waitingEdits(sc)
}

// waitingEdits is the edits of sc's ended turns that nobody has reviewed, oldest
// turn first. One the files already show is left out: a terminal can die between
// applying an edit and saying so.
func (s *Server) waitingEdits(sc chatScope) (w editsWaiting) {
	dir, realRoot := s.turnsDir(sc.Window), s.realRootOrEmpty()
	if dir == "" || realRoot == "" {
		return w
	}
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	for _, e := range loadTurnEdits(dir) {
		if s.turns.byTurn[e.Turn] != nil {
			continue
		}
		w.lost = w.lost || e.TooLarge
		for _, b := range e.Blocks {
			if !editMade(realRoot, editapply.EditBlock{FilePath: b.Path, Search: b.Search, Replace: b.Replace}) {
				w.blocks = append(w.blocks, protocol.EditBlockWire{FilePath: b.Path, Search: b.Search, Replace: b.Replace})
			}
		}
	}
	return w
}

// editMade reports whether b's file already shows b: what it adds is there, and
// what it replaces is not.
func editMade(realRoot string, b editapply.EditBlock) bool {
	if !filepath.IsLocal(filepath.FromSlash(b.FilePath)) {
		return false // outside the project: the review decides
	}
	content, size, err := readBoundedFile(filepath.Join(realRoot, filepath.FromSlash(b.FilePath)), maxFileSize)
	if err != nil || size > maxFileSize {
		return false
	}
	now := string(content)
	if b.Search == "" {
		return now == b.Replace
	}
	return b.Replace != "" && strings.Contains(now, b.Replace) &&
		(!strings.Contains(now, b.Search) || strings.Contains(b.Replace, b.Search))
}

// reviewed forgets the edits of sc's ended turns: their review is over.
func (s *Server) reviewed(sc chatScope) {
	dir := s.turnsDir(sc.Window)
	if dir == "" {
		return
	}
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	all := loadTurnEdits(dir)
	if len(all) == 0 {
		return
	}
	if err := writeTurnEdits(dir, slices.DeleteFunc(all, func(e turnEdits) bool { return s.turns.byTurn[e.Turn] == nil })); err != nil {
		s.logger.Printf("turn journal: %v", err)
	}
	_ = os.Remove(dir) // only when nothing is left in it
}

// forgetTurns drops what sc's window left of ended turns: its chat was cleared, or
// is another chat now. It returns what to add to the log line, as dropFolded does.
func (s *Server) forgetTurns(sc chatScope) string {
	dir := s.turnsDir(sc.Window)
	if dir == "" {
		return ""
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	dropped := 0
	for _, path := range names {
		if turn := strings.TrimSuffix(filepath.Base(path), ".json"); validTaskID(turn) && !s.turnRunning(turn) && os.Remove(path) == nil {
			dropped++
		}
	}
	s.reviewed(sc)
	_ = os.Remove(dir)
	if dropped == 0 {
		return ""
	}
	return ", with a turn that was cut off"
}

// sweepTurns removes what windows cut off before cutoff left, once their record is
// gone or as old (sessionoffer.go keeps those).
func (s *Server) sweepTurns(cutoff time.Time) {
	windows := s.windowsDir()
	if windows == "" {
		return
	}
	root := filepath.Join(filepath.Dir(filepath.Dir(windows)), "turns", filepath.Base(windows))
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !e.IsDir() || !windowPattern.MatchString(e.Name()) || info.ModTime().After(cutoff) ||
			s.seenSince(e.Name(), cutoff) || s.windowRecent(e.Name(), cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			s.logger.Printf("turn journal: %v", err)
		}
	}
}
