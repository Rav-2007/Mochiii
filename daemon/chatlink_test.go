package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// currentEntry is what /history says of the chat on screen, which is what leaving,
// ctrl+n and /resume go by.
func currentEntry(t *testing.T, srv *Server, window string) protocol.HistoryEntry {
	t.Helper()
	list := askHistoryWin(t, srv, window, protocol.HistoryRequest{Action: protocol.HistoryList})
	for _, e := range list.Entries {
		if e.Current {
			return e
		}
	}
	t.Fatalf("no current chat in %+v", list)
	return protocol.HistoryEntry{}
}

func (f *rewindFixture) save(t *testing.T) string {
	t.Helper()
	r := askHistoryWin(t, f.srv, "aaaa1111", protocol.HistoryRequest{Action: protocol.HistorySave})
	if r.Error != "" || r.Entry == nil {
		t.Fatalf("save: %+v", r)
	}
	return r.Entry.ID
}

// saved is a saved chat of the terminal's, as /history shows it.
func (f *rewindFixture) saved(t *testing.T, id string) []protocol.Turn {
	t.Helper()
	r := askHistoryWin(t, f.srv, "aaaa1111", protocol.HistoryRequest{Action: protocol.HistoryShow, ID: id})
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	return r.Turns
}

// saveThenDelete saves the current chat with a client's copy that must not be used,
// and removes the saved chat again, so the next save starts from nothing.
func saveThenDelete(t *testing.T, srv *Server, folded []protocol.Turn) []protocol.Turn {
	t.Helper()
	r := askHistory(t, srv, protocol.HistoryRequest{Action: protocol.HistorySave,
		HistoryRequestExtras: protocol.HistoryRequestExtras{Folded: folded}})
	if r.Error != "" || r.Entry == nil || r.FoldedSaved {
		t.Fatalf("save: %+v", r)
	}
	turns := savedTurns(t, srv, r.Entry.ID)
	if removed := askHistory(t, srv, protocol.HistoryRequest{Action: protocol.HistoryDelete, ID: r.Entry.ID}); removed.Error != "" {
		t.Fatal(removed.Error)
	}
	return turns
}

// The new question is in no saved copy, so the chat must not be called saved: /exit
// and ctrl+n would erase it without asking.
//
// Neuter check: have chatLink.holds compare only the count.
func TestARewoundChatThatWentOnIsNotSaved(t *testing.T) {
	f := newRewindFixture(t)
	f.exchange(t, "q1")
	f.exchange(t, "q2")
	first := f.save(t)
	if e := currentEntry(t, f.srv, "aaaa1111"); e.Unsaved || e.SavedAs != first {
		t.Fatalf("just saved: %+v", e)
	}
	f.back(t, 1, true, false)
	f.exchange(t, "the new question")
	if e := currentEntry(t, f.srv, "aaaa1111"); !e.Unsaved {
		t.Errorf("a question that is in no saved copy is called saved: %+v", e)
	}
	second := f.save(t)
	if e := currentEntry(t, f.srv, "aaaa1111"); e.Unsaved || e.SavedAs != second {
		t.Errorf("saved again: %+v", e)
	}
	both := fmt.Sprint(f.saved(t, first), f.saved(t, second))
	if !strings.Contains(both, "q2") || !strings.Contains(both, "the new question") {
		t.Errorf("one of the two versions is in no saved chat: %s", both)
	}
}

// Going back to exactly what was saved is saved: no needless question. So is a chat
// just resumed, whatever times its turns carry.
func TestARewindToWhatWasSavedIsSaved(t *testing.T) {
	f := newRewindFixture(t)
	f.exchange(t, "q1")
	id := f.save(t)
	f.exchange(t, "q2")
	f.back(t, 1, true, false)
	if e := currentEntry(t, f.srv, "aaaa1111"); e.Unsaved {
		t.Errorf("rewound to what was saved: %+v", e)
	}
	if r := askHistoryWin(t, f.srv, "bbbb2222", protocol.HistoryRequest{Action: protocol.HistoryResume, ID: id}); r.Error != "" {
		t.Fatal(r.Error)
	}
	if e := currentEntry(t, f.srv, "bbbb2222"); e.Unsaved || e.SavedAs != id {
		t.Errorf("just resumed: %+v", e)
	}
}

// A link written by an earlier version names no turns. It is still read, by count.
func TestALinkFromBeforeTheSumStillCounts(t *testing.T) {
	var l chatLink
	if err := json.Unmarshal([]byte(`{"id":"`+idA+`","turns":2}`), &l); err != nil {
		t.Fatal(err)
	}
	if !l.holds(turnsOf("q", "a")) || l.holds(turnsOf("q", "a", "q", "a")) {
		t.Errorf("%+v does not count", l)
	}
	if turnsSum(turnsOf("ab", "c")) == turnsSum(turnsOf("a", "bc")) {
		t.Error("two different chats have one sum")
	}
}

// foldedChat is a chat whose first n questions were folded away and kept.
func foldedChat(t *testing.T, f *rewindFixture, n int, lead string) {
	t.Helper()
	sc := f.srv.scope(f.ctx)
	var early []storedTurn
	for i := range n {
		early = append(early, exchange(fmt.Sprintf("early %d", i), "said")...)
	}
	late := exchange("late", "said late")
	pair := []storedTurn{{Role: "user", Content: continuingPrefix + "early 0", CreatedAt: late[0].CreatedAt},
		{Role: "assistant", Content: lead + "\n\nTHE SUMMARY", CreatedAt: late[0].CreatedAt}}
	if err := f.srv.memory.ReplaceWorkspace(f.ctx, sc, append(pair, late...)); err != nil {
		t.Fatal(err)
	}
	if err := keepFolded(sc, early, late[0]); err != nil {
		t.Fatal(err)
	}
}

// After /resume last the screen begins with the summary, so the client has nothing to
// send. What the daemon kept is saved, not the summary -- by /save, and by a bookmark,
// which saves the chat first.
//
// Neuter check: have keptForSave return nil.
func TestSave_AFoldedChatIsWholeWithoutTheClientsCopy(t *testing.T) {
	for _, action := range []string{protocol.HistorySave, protocol.HistoryBookmark} {
		t.Run(action, func(t *testing.T) {
			f := newRewindFixture(t)
			foldedChat(t, f, 3, foldSummaryLead)
			r := askHistoryWin(t, f.srv, "aaaa1111", protocol.HistoryRequest{Action: action})
			if r.Error != "" || r.Entry == nil {
				t.Fatalf("%+v", r)
			}
			saved := f.saved(t, r.Entry.ID)
			if len(saved) != 8 || saved[0].Content != "early 0" || strings.Contains(fmt.Sprint(saved), "THE SUMMARY") {
				t.Errorf("%d turns saved, first %q; want all 8", len(saved), saved[0].Content)
			}
			if e := currentEntry(t, f.srv, "aaaa1111"); e.Unsaved {
				t.Errorf("just saved: %+v", e)
			}
			// Saving more work extends that copy.
			f.exchange(t, "later")
			if again := f.saved(t, f.save(t)); len(again) != 10 {
				t.Errorf("saved again: %d turns, want 10", len(again))
			}
		})
	}
}

// foldkeep.go keeps so many messages and drops the oldest. Of those there is only the
// summary, so it is saved in front of the rest, and once: saving more work extends it.
//
// Neuter check: have beginsChat return true.
func TestSave_AFoldedChatKeptInPartKeepsItsSummary(t *testing.T) {
	f := newRewindFixture(t)
	foldedChat(t, f, maxFoldedRows/2+50, foldSummaryLead)
	got := f.saved(t, f.save(t))
	if len(got) != 2+maxFoldedRows+2 || !strings.Contains(got[1].Content, "THE SUMMARY") || got[2].Content != "early 50" {
		t.Fatalf("%d turns saved, opening %q, %q", len(got), got[1].Content, got[2].Content)
	}
	f.exchange(t, "later")
	got = f.saved(t, f.save(t))
	if files := savedFiles(t); len(files) != 1 || len(got) != 2+maxFoldedRows+4 || strings.Count(fmt.Sprint(got), "THE SUMMARY") != 1 {
		t.Errorf("saved again: %d turns in %d files", len(got), len(files))
	}
}

// Whole, this chat is more than one file may hold. It is saved with its summary, as it
// used to be: refusing would leave it with no way to be saved or compacted at all.
//
// Neuter check: drop the errChatTooLarge line in saveFoldedChatLocked.
func TestSave_AFoldedChatTooLargeForOneFileIsStillSaved(t *testing.T) {
	f := newRewindFixture(t)
	sc := f.srv.scope(f.ctx)
	foldedChat(t, f, 1, foldSummaryLead)
	rows := f.stored(t)
	stored, err := f.srv.memory.LoadAllTurns(f.ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := keepFolded(sc, exchange("early 0", strings.Repeat("long ", maxArchiveBytes/5)), stored[2]); err != nil {
		t.Fatal(err)
	}
	if got := f.saved(t, f.save(t)); len(got) != len(rows) || !strings.Contains(got[1].Content, "THE SUMMARY") {
		t.Errorf("%d turns saved, want the %d of the chat as it is", len(got), len(rows))
	}
}

// /compact saved the whole chat itself, and then the chat is its summary by choice.
func TestSave_ACompactedChatIsSavedAsItIs(t *testing.T) {
	f := newRewindFixture(t)
	foldedChat(t, f, 3, compactSummaryLead)
	if saved := f.saved(t, f.save(t)); len(saved) != 4 {
		t.Errorf("%d turns saved, want the summary and what followed", len(saved))
	}
}

// A terminal's chat has no limit on messages (wholesession.go), so neither has the
// part of it a client sends with a save.
//
// Neuter check: refuse more than maxTurnsPerWorkspace in foldedForSave.
func TestSave_AVeryLongFoldedChatIsWhole(t *testing.T) {
	f := newRewindFixture(t)
	foldedChat(t, f, 1, foldSummaryLead)
	var shown []protocol.Turn
	for i := range maxTurnsPerWorkspace {
		shown = append(shown, protocol.Turn{Role: "user", Content: fmt.Sprintf("early %d", i)}, protocol.Turn{Role: "assistant", Content: "said"})
	}
	r := askHistoryWin(t, f.srv, "aaaa1111", protocol.HistoryRequest{Action: protocol.HistorySave,
		HistoryRequestExtras: protocol.HistoryRequestExtras{Folded: shown}})
	if r.Error != "" || r.Entry == nil || !r.FoldedSaved || r.Entry.Turns != len(shown)+2 {
		t.Errorf("saved %+v (%s), want %d turns", r.Entry, r.Error, len(shown)+2)
	}
}

// The daemon killed between storing the question and storing its answer.
//
// Neuter check: drop the half test in keepInterrupted.
func TestAnExchangeHalfSavedIsNotAskedTwice(t *testing.T) {
	f := newRewindFixture(t)
	sc := f.srv.scope(f.ctx)
	f.exchange(t, "Q") // the same words earlier are another exchange
	now := time.Now().UTC()
	rec := keptExchange{ID: newTaskID(now), Started: now, Updated: now, Question: "Q", Answer: "half an answer"}
	dir := f.srv.exchangesDir(sc.Window)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, rec.ID+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := f.srv.memory.AppendTurn(f.ctx, sc, "user", "Q"); err != nil {
		t.Fatal(err)
	}
	f.srv.settleExchanges(sc)
	got := f.stored(t)
	if len(got) != 4 || got[2] != "Q" || !strings.HasPrefix(got[3], "half an answer") {
		t.Errorf("stored %d: %q", len(got), got)
	}
}

// A copy its user deleted is gone: a fold brings the saved copy up to date and must
// not make one again.
//
// Neuter check: have foldChat ask only whether there is a link.
func TestFold_DoesNotBringBackADeletedCopy(t *testing.T) {
	d := newFoldDaemon(t)
	c := &foldClient{d: d, caps: []string{protocol.CapFold}}
	c.ask(t, question(1))
	saved := saveNow(t, d.srv, "")
	if r := askHistory(t, d.srv, protocol.HistoryRequest{Action: protocol.HistoryDelete, ID: saved.Entry.ID}); r.Error != "" {
		t.Fatal(r.Error)
	}
	for i := 2; i <= 9; i++ {
		c.ask(t, question(i))
	}
	if len(c.folds) == 0 {
		t.Fatal("nothing folded, so this test means nothing")
	}
	if files := savedFiles(t); len(files) != 0 {
		t.Errorf("the deleted chat is saved again: %q", files)
	}
	// Saved on purpose now, it is whole.
	r := askHistory(t, d.srv, protocol.HistoryRequest{Action: protocol.HistorySave})
	if turns := savedTurns(t, d.srv, r.Entry.ID); len(turns) != len(c.shown) || turns[0].Content != question(1) {
		t.Errorf("saved %d turns of %d", len(turns), len(c.shown))
	}
}

// "The full chat is saved in history" is what /compact says, and it is, when a fold
// had shortened the chat first.
//
// Neuter check: call saveChatLocked in compactChat.
func TestCompact_AFoldedChatIsSavedWhole(t *testing.T) {
	d := newFoldDaemon(t)
	c := &foldClient{d: d, caps: []string{protocol.CapFold}}
	for i := 1; i <= 8; i++ {
		c.ask(t, question(i))
	}
	if len(c.folds) == 0 {
		t.Fatal("nothing folded, so this test means nothing")
	}
	r := askHistory(t, d.srv, protocol.HistoryRequest{Action: protocol.HistoryCompact})
	if r.Error != "" || r.Entry == nil {
		t.Fatalf("compact: %+v", r)
	}
	if turns := savedTurns(t, d.srv, r.Entry.ID); len(turns) != len(c.shown) || turns[0].Content != question(1) {
		t.Errorf("saved %d turns of %d, first %q", len(turns), len(c.shown), turns[0].Content)
	}
}
