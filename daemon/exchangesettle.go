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

// WHAT A CUT-OFF EXCHANGE LEFT IS SETTLED HERE (exchangejournal.go keeps it;
// docs/SESSION_RESUME.md).
//
// A file that no running exchange of this daemon owns is what a cut-off one left.
// settleExchanges puts it in its window's chat, once, as an exchange marked
// IncompleteInterrupted, and its edits wait for the review. One daemon serves a
// workspace, and it knows every exchange it runs, so "nobody owns it" is a fact and not
// a guess.
//
// It runs when the window next asks for its chat or asks a question, and when the
// launch looks for a session to bring back.

// interruptedBeforeAnswering stands for the answer of an exchange cut off before it had
// one (stoppedBeforeAnswering is the same for an exchange its user stopped).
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

// settleExchanges saves in sc's chat every exchange of its window that was cut off.
func (s *Server) settleExchanges(sc chatScope) {
	dir := s.exchangesDir(sc.Window)
	if dir == "" || s.memory == nil {
		return
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(names) == 0 {
		return
	}
	sort.Strings(names) // an exchange's id begins with its time
	for _, path := range names {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		if !validTaskID(id) || s.exchangeRunning(id) {
			continue
		}
		data, size, err := readBoundedFile(path, maxExchangeRecord)
		var rec keptExchange
		if err == nil && size <= maxExchangeRecord {
			err = json.Unmarshal(data, &rec)
		}
		if os.IsNotExist(err) {
			continue // settled by another request of this window a moment ago
		}
		if err != nil || size > maxExchangeRecord || rec.ID != id {
			s.logger.Printf("exchange journal: an exchange that was cut off cannot be read back: %v", err)
			_ = os.Remove(path)
			continue
		}
		if err := s.keepTextEdits(dir, rec); err != nil {
			s.logger.Printf("exchange journal: %v", err)
		}
		// Removed only once it is saved: until then the next request tries again.
		if err := s.keepInterrupted(sc, rec, path); err != nil {
			s.logger.Printf("exchange journal: saving an exchange that was cut off: %v", err)
		}
	}
	_ = os.Remove(dir) // only when nothing is left in it
}

func (s *Server) exchangeRunning(id string) bool {
	s.exchanges.mu.Lock()
	defer s.exchanges.mu.Unlock()
	return s.exchanges.byID[id] != nil
}

// keepInterrupted appends rec to the chat, at the time it was last heard from, and
// removes its file. An exchange that ended in the instant between its save and its
// file's removal is already the chat's newest exchange, and is not added twice.
func (s *Server) keepInterrupted(sc chatScope, rec keptExchange, path string) error {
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
	if n := len(rows); n >= 2 && isExchangeStart(rows[n-2], rec) {
		return os.Remove(path)
	}
	if strings.TrimSpace(rec.Question) != "" {
		answer := rec.Answer + summariseToolActivity(rec.Tools)
		if strings.TrimSpace(answer) == "" {
			answer = interruptedBeforeAnswering
		}
		// Killed between the two halves of its save, the question is there already.
		half := len(rows) > 0 && isExchangeStart(rows[len(rows)-1], rec)
		if !half {
			if err := s.memory.appendTurnAt(ctx, sc, "user", rec.Question, rec.Updated); err != nil {
				return err
			}
		}
		if err := s.memory.appendTurnAt(ctx, sc, "assistant", answer+incompleteHistoryNote(protocol.IncompleteInterrupted), rec.Updated); err != nil {
			return err
		}
		s.logger.Printf("an exchange that was cut off is saved in its chat: %d byte(s) of answer, %d tool call(s)", len(rec.Answer), len(rec.Tools))
	}
	return os.Remove(path)
}

// isExchangeStart reports whether row is the question rec answers, stored since
// rec began: the same words asked earlier are another exchange.
func isExchangeStart(row storedRow, rec keptExchange) bool {
	at, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
	return row.Role == "user" && row.Content == rec.Question && err == nil && !at.Before(rec.Started)
}

// editsWaiting is what a client is sent for review.
type editsWaiting struct {
	blocks []protocol.EditBlockWire
	lost   bool // there were more, too large to keep
}

// settleForClient settles sc's exchanges for a client about to be sent its chat, and
// returns the edits waiting for review when it asked for them.
func (s *Server) settleForClient(sc chatScope, wantsEdits bool) editsWaiting {
	if sc.Window == "" {
		return editsWaiting{}
	}
	if wantsEdits {
		s.endForResume(sc.Window)
	}
	s.settleExchanges(sc)
	if !wantsEdits {
		return editsWaiting{}
	}
	return s.waitingEdits(sc)
}

// waitingEdits is the edits of sc's ended exchanges that nobody has reviewed, oldest
// exchange first. One the files already show is left out: a terminal can die between
// applying an edit and saying so.
func (s *Server) waitingEdits(sc chatScope) (w editsWaiting) {
	dir, realRoot := s.exchangesDir(sc.Window), s.realRootOrEmpty()
	if dir == "" || realRoot == "" {
		return w
	}
	s.exchanges.mu.Lock()
	defer s.exchanges.mu.Unlock()
	for _, e := range loadExchangeEdits(dir) {
		if s.exchanges.byID[e.ID] != nil {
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

// reviewed forgets the edits of sc's ended exchanges: their review is over.
func (s *Server) reviewed(sc chatScope) {
	dir := s.exchangesDir(sc.Window)
	if dir == "" {
		return
	}
	s.exchanges.mu.Lock()
	defer s.exchanges.mu.Unlock()
	all := loadExchangeEdits(dir)
	if len(all) == 0 {
		return
	}
	if err := writeExchangeEdits(dir, slices.DeleteFunc(all, func(e exchangeEdits) bool { return s.exchanges.byID[e.ID] == nil })); err != nil {
		s.logger.Printf("exchange journal: %v", err)
	}
	_ = os.Remove(dir) // only when nothing is left in it
}

// forgetExchanges drops what sc's window left of ended exchanges: its chat was cleared, or
// is another chat now. It returns what to add to the log line, as dropFolded does.
func (s *Server) forgetExchanges(sc chatScope) string {
	dir := s.exchangesDir(sc.Window)
	if dir == "" {
		return ""
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	dropped := 0
	for _, path := range names {
		if id := strings.TrimSuffix(filepath.Base(path), ".json"); validTaskID(id) && !s.exchangeRunning(id) && os.Remove(path) == nil {
			dropped++
		}
	}
	s.reviewed(sc)
	_ = os.Remove(dir)
	if dropped == 0 {
		return ""
	}
	return ", with an exchange that was cut off"
}

// sweepExchanges removes what windows cut off before cutoff left, once their record is
// gone or as old (sessionoffer.go keeps those).
func (s *Server) sweepExchanges(cutoff time.Time) {
	windows := s.windowsDir()
	if windows == "" {
		return
	}
	root := filepath.Join(filepath.Dir(filepath.Dir(windows)), "exchanges", filepath.Base(windows))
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
			s.logger.Printf("exchange journal: %v", err)
		}
	}
}
