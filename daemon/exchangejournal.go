package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"mochiii/daemon/mcp"
	"mochiii/editapply"
	"mochiii/protocol"
)

// A QUESTION BEING ANSWERED IS KEPT AS IT GOES (docs/SESSION_RESUME.md; owner,
// 2026-12-30). An exchange, a question with its answer, was saved when it ended, so
// whatever ended it first -- a crash, kill -9, lost power -- took the question, the
// answer so far and every edit nobody had reviewed yet.
//
// Now a terminal's exchange writes two files while it runs, under
//
//	<state>/exchanges/<workspace tag>/<window>/
//
//	<id>.json     the question, the answer so far, the tools used
//	edits.json    the edits waiting for their review, by exchange
//
// The first goes when the exchange ends. The second outlives it: a
// terminal can also die with the review open, so an exchange's edits stay until the
// terminal says the review ended (HistoryReviewed). What is found later, and is no
// exchange this daemon is running, was cut off: settleExchanges saves it in the chat once,
// marked as interrupted, and its edits go to the ordinary review (waitingEdits).
// Nothing is asked again and nothing is applied here.
//
// ONLY AN INTERACTIVE TERMINAL'S QUESTIONS. An unattended run and one that asked to
// store nothing are not kept, and the editor's chat is not this file's. A long task
// and a swarm keep their question and text here and their edits in their own
// ledgers.
//
// IT HANGS ON THE EXCHANGE'S ONE WRITE PATH (exchangeWriter), so whatever the user was
// shown is what is kept, on the agent path and the plain one alike.

const (
	// exchangeSaveEvery is the most answer text a crash can lose, in time.
	exchangeSaveEvery = 2 * time.Second
	// exchangeScanShare bounds what looking for changed files costs an exchange: a scan
	// that took d is not repeated for exchangeScanShare*d.
	exchangeScanShare = 10
	// resumeEndWait is how long /resume last waits for an exchange to be saved.
	resumeEndWait       = 2 * time.Second
	exchangeEditsFile   = "edits.json"
	maxExchangeRecord   = 32 << 20
	maxExchangesWaiting = 5 // exchanges whose edits edits.json holds at most, the newest
)

// keptExchange is <id>.json.
type keptExchange struct {
	ID       string    `json:"id"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
	Question string    `json:"question"` // scrubbed, as persistTurn stores it
	Answer   string    `json:"answer,omitempty"`
	Tools    []string  `json:"tools,omitempty"`
	// TextEdits says edit blocks written in the answer are offered for review:
	// not in plan mode, a check, a document, a long task or a swarm.
	TextEdits bool `json:"text_edits,omitempty"`
}

// exchangeEdits is one exchange's edits in edits.json. TooLarge stands for edits past
// maxTaskDiffBytes, which are not kept.
type exchangeEdits struct {
	ID       string          `json:"id"`
	Blocks   []taskDiffBlock `json:"blocks,omitempty"`
	TooLarge bool            `json:"too_large,omitempty"`
}

// exchangesInFlight is this daemon's running exchanges, by exchange; mu also covers every
// edits.json. The zero value is ready to use.
type exchangesInFlight struct {
	mu   sync.Mutex
	byID map[string]*exchangeJournal
}

// exchangeJournal keeps one running exchange. Every method takes a nil one: an exchange that is
// not kept.
type exchangeJournal struct {
	s     *Server
	sc    chatScope
	dir   string
	ended chan struct{}

	mu       sync.Mutex
	rec      keptExchange
	answer   strings.Builder
	unsaved  bool
	savedAt  time.Time
	late     *time.Timer // saves what no later message came to save; nil when none is due
	over     bool
	cancel   context.CancelFunc
	left     bool // /resume last took its session to another window
	offered  bool // edits.json holds what its review will show
	failed   bool // a write failed and was logged: once an exchange is enough
	sink     *proposalSink
	changed  bool // a tool may have changed files since the last scan
	scanned  time.Time
	scanCost time.Duration
}

type exchangeJournalKey struct{}

func journalFrom(ctx context.Context) *exchangeJournal {
	j, _ := ctx.Value(exchangeJournalKey{}).(*exchangeJournal)
	return j
}

// withExchangeJournal starts keeping the exchange that answers req, when it is an
// interactive terminal's. newExchangeWriter takes it from the context, and its done
// ends it. What an earlier exchange of the window left is settled first, so the chat
// stays in order.
func (s *Server) withExchangeJournal(ctx context.Context, req protocol.PromptRequest) context.Context {
	flags, sc := connFlagsOf(ctx), s.scope(ctx)
	if flags.unattended || flags.noPersist || s.memory == nil || sc.Surface != SurfaceTerminal {
		return ctx
	}
	dir := s.exchangesDir(sc.Window)
	if dir == "" {
		return ctx
	}
	s.settleExchanges(sc)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.logger.Printf("exchange journal: %v", err)
		return ctx
	}
	now := time.Now().UTC()
	question, _ := scrub(req.Prompt, s.noScrub())
	j := &exchangeJournal{s: s, sc: sc, dir: dir, ended: make(chan struct{}), unsaved: true, rec: keptExchange{
		ID: newTaskID(now), Started: now, Question: question,
		TextEdits: !isPlanMode(req.Mode) && !isDocMode(req.Mode) && !isCheckMode(req.Mode) &&
			!isSwarmRequest(req) && !isTaskRequest(req),
	}}
	s.exchanges.mu.Lock()
	for s.exchanges.byID[j.rec.ID] != nil { // the same second and the same two random bytes
		j.rec.ID = newTaskID(now)
	}
	if s.exchanges.byID == nil {
		s.exchanges.byID = map[string]*exchangeJournal{}
	}
	s.exchanges.byID[j.rec.ID] = j
	s.exchanges.mu.Unlock()
	j.mu.Lock()
	j.save()
	j.mu.Unlock()
	return context.WithValue(ctx, exchangeJournalKey{}, j)
}

// isTaskRequest reports whether req runs a long task, whose ledger keeps its edits.
func isTaskRequest(req protocol.PromptRequest) bool {
	return isLongTaskMode(req.Mode) || req.Task != ""
}

// exchangesDir is where window's exchanges are kept; "" when it cannot say.
func (s *Server) exchangesDir(window string) string {
	windows := s.windowsDir()
	if windows == "" || !windowPattern.MatchString(window) {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Dir(windows)), "exchanges", filepath.Base(windows), window)
}

// save writes the exchange's file. The caller holds mu. A failure is logged once and
// never stops an exchange.
func (j *exchangeJournal) save() {
	j.rec.Answer, j.rec.Updated = j.answer.String(), time.Now().UTC()
	data, err := json.Marshal(j.rec)
	if err == nil {
		err = writeTaskFile(j.dir, j.rec.ID+".json", data)
	}
	j.unsaved, j.savedAt = false, time.Now()
	j.say(err)
}

func (j *exchangeJournal) say(err error) {
	if err != nil && !j.failed {
		j.failed = true
		j.s.logger.Printf("exchange journal: this exchange could not be kept as it goes: %v", err)
	}
}

// watch keeps sink's edits as the exchange's own. Not a long task's or a swarm's, which
// their ledgers keep, nor a check's or a plan's, which offers none.
func (j *exchangeJournal) watch(sink *proposalSink, req protocol.PromptRequest) {
	if j == nil || sink == nil || sink.checking || isPlanMode(req.Mode) || isTaskRequest(req) || isSwarmRequest(req) {
		return
	}
	j.mu.Lock()
	j.sink = sink
	j.mu.Unlock()
}

// changesReviewed reports whether a built-in tool's work is what the review shows.
func changesReviewed(tool string) bool {
	return editToolPaths[tool] != "" || commandTools[tool] || tool == "checkpoint"
}

// saw keeps what one message of the exchange showed the user, and returns it.
func (j *exchangeJournal) saw(resp protocol.TokenResponse) protocol.TokenResponse {
	if j == nil {
		return resp
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if resp.Token != "" {
		j.answer.WriteString(resp.Token)
		j.unsaved = true
	}
	now := false // a tool is where an exchange stops writing for a while
	if a := resp.ToolActivity; a != nil {
		now = true
		if a.Phase == protocol.ToolPhaseSucceeded || a.Phase == protocol.ToolPhaseFailed {
			j.rec.Tools, j.unsaved = append(j.rec.Tools, strings.TrimPrefix(a.Server+"__"+a.Tool, "__")), true
			j.changed = j.changed || a.Server == mcp.BuiltinServerName && changesReviewed(a.Tool)
		}
	}
	if j.changed && time.Since(j.scanned) >= exchangeScanShare*j.scanCost {
		j.scan()
	}
	if j.unsaved && (now || time.Since(j.savedAt) >= exchangeSaveEvery) {
		j.save()
	}
	// A model can say something and then nothing for minutes.
	if j.unsaved && j.late == nil {
		j.late = time.AfterFunc(exchangeSaveEvery, func() {
			j.mu.Lock()
			defer j.mu.Unlock()
			if j.late = nil; j.unsaved && !j.over {
				j.save()
			}
		})
	}
	return resp
}

// scan keeps the exchange's edits as they are now. The caller holds mu.
func (j *exchangeJournal) scan() {
	if j.sink == nil {
		j.changed = false
		return
	}
	began := time.Now()
	blocks := slices.Clone(j.sink.blocks)
	if j.sink.stage != nil {
		net, _ := j.sink.stage.netChanges()
		blocks = append(net, blocks...)
	}
	j.say(j.s.keepEdits(j.dir, j.rec.ID, blocks))
	j.changed, j.scanned, j.scanCost = false, time.Now(), time.Since(began)
}

// offering records blocks as what this exchange's review will show, before the exchange is
// saved, and returns ctx.
func offering(ctx context.Context, blocks []editapply.EditBlock) context.Context {
	j := journalFrom(ctx)
	if j == nil {
		return ctx
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.sink != nil || j.rec.TextEdits {
		j.offered = len(blocks) > 0
		j.say(j.s.keepEdits(j.dir, j.rec.ID, blocks))
	}
	return ctx
}

// cutOff tells an exchange cut off from one its user stopped, by the window's lock
// (protocol.WindowCutOff), and keeps the edits made so far for the first. The lock
// can be let go a moment late, so it looks more than once.
func (j *exchangeJournal) cutOff() bool {
	if j == nil {
		return false
	}
	gone := j.abandoned()
	for i := 0; !gone && i < 3; i++ {
		if i > 0 {
			time.Sleep(15 * time.Millisecond)
		}
		gone = protocol.WindowCutOff(j.s.windowsDir(), j.sc.Window)
	}
	if !gone {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.changed {
		j.scan()
	}
	j.rec.Answer, j.offered = j.answer.String(), true
	j.say(j.s.keepTextEdits(j.dir, j.rec))
	return true
}

// remove takes the exchange's file away, and its edits unless a review is to show them.
// The caller holds mu.
func (j *exchangeJournal) remove() {
	_ = os.Remove(filepath.Join(j.dir, j.rec.ID+".json"))
	if !j.offered {
		j.say(j.s.keepEdits(j.dir, j.rec.ID, nil))
	}
	_ = os.Remove(j.dir) // only when nothing is left in it
}

// abandoned reports whether /resume last has taken this session to another window.
func (j *exchangeJournal) abandoned() bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.left
}

// exchangeWriter is a turnWriter whose exchange is kept: the journal sees what is
// sent, and the two end together. Its journal is nil for an exchange that is not
// kept. turnwriter.go knows nothing of it.
type exchangeWriter struct {
	*turnWriter
	journal *exchangeJournal
}

// newExchangeWriter is newTurnWriter with ctx's journal, which endForResume ends the
// exchange through. The caller defers done().
func newExchangeWriter(ctx context.Context, enc *json.Encoder) (context.Context, *exchangeWriter) {
	ctx, tw := newTurnWriter(ctx, enc)
	j := journalFrom(ctx)
	if j != nil {
		j.mu.Lock()
		j.cancel = tw.cancel
		j.mu.Unlock()
	}
	return ctx, &exchangeWriter{turnWriter: tw, journal: j}
}

// write keeps the message, then sends it: what could not be sent is kept too.
func (w *exchangeWriter) write(resp protocol.TokenResponse) error {
	return w.turnWriter.write(w.journal.saw(resp))
}

// clientGone is also true once the session was taken to another window.
func (w *exchangeWriter) clientGone() bool {
	return w.turnWriter.clientGone() || w.journal.abandoned()
}

// done releases the context first, so nothing is still being kept when the journal ends.
func (w *exchangeWriter) done() {
	w.turnWriter.done()
	w.journal.done()
}

// done ends the journal with its exchange, whose file goes: the exchange is saved in the
// chat, or it failed or was stopped and its user saw that. Only when Mochiii itself
// is stopping is it left, for the next daemon to settle -- which finds one that was
// saved after all, as it would after a crash between the two (keepInterrupted).
func (j *exchangeJournal) done() {
	if j == nil {
		return
	}
	j.mu.Lock()
	j.over = true
	if j.s.shutdownContext().Err() != nil {
		j.save()
	} else {
		j.remove()
	}
	j.mu.Unlock()
	j.s.exchanges.mu.Lock()
	delete(j.s.exchanges.byID, j.rec.ID)
	j.s.exchanges.mu.Unlock()
	close(j.ended)
}

// endForResume ends what window was still being answered, because /resume last is
// taking its session to another window, and waits a moment for it to be saved.
func (s *Server) endForResume(window string) {
	var running []*exchangeJournal
	s.exchanges.mu.Lock()
	for _, j := range s.exchanges.byID {
		if j.sc.Window == window {
			running = append(running, j)
		}
	}
	s.exchanges.mu.Unlock()
	deadline := time.After(resumeEndWait)
	for _, j := range running {
		j.mu.Lock()
		j.left = true
		if j.cancel != nil {
			j.cancel()
		}
		j.mu.Unlock()
	}
	for _, j := range running {
		select {
		case <-j.ended:
		case <-deadline:
			return
		}
	}
}

// keepEdits makes blocks the edits kept for exchange id; none removes them.
func (s *Server) keepEdits(dir, id string, blocks []editapply.EditBlock) error {
	s.exchanges.mu.Lock()
	defer s.exchanges.mu.Unlock()
	all := slices.DeleteFunc(loadExchangeEdits(dir), func(e exchangeEdits) bool { return e.ID == id })
	if len(blocks) > 0 {
		e := exchangeEdits{ID: id}
		size := 0
		for _, b := range blocks {
			size += len(b.FilePath) + len(b.Search) + len(b.Replace)
			e.Blocks = append(e.Blocks, taskDiffBlock{Path: b.FilePath, Search: b.Search, Replace: b.Replace})
		}
		if size > maxTaskDiffBytes/2 { // JSON can double a text
			e.Blocks, e.TooLarge = nil, true
		}
		all = append(all, e)
	}
	// A terminal that never says a review ended must not pile them up for ever.
	if extra := len(all) - maxExchangesWaiting; extra > 0 {
		all = all[extra:]
	}
	return writeExchangeEdits(dir, all)
}

// writeExchangeEdits writes edits.json, or removes it when nothing is left. The caller
// holds exchanges.mu.
func writeExchangeEdits(dir string, all []exchangeEdits) error {
	if len(all) == 0 {
		if err := os.Remove(filepath.Join(dir, exchangeEditsFile)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return writeTaskFile(dir, exchangeEditsFile, data)
}

// loadExchangeEdits reads edits.json; one that cannot be read is as good as none.
func loadExchangeEdits(dir string) []exchangeEdits {
	data, size, err := readBoundedFile(filepath.Join(dir, exchangeEditsFile), 2*maxTaskDiffBytes)
	if err != nil || size > 2*maxTaskDiffBytes {
		return nil
	}
	var all []exchangeEdits
	if json.Unmarshal(data, &all) != nil {
		return nil
	}
	return all
}

// keepTextEdits keeps the edit blocks finished in a cut-off answer's text, when the
// exchange had no edits of its own.
func (s *Server) keepTextEdits(dir string, rec keptExchange) error {
	if !rec.TextEdits || slices.ContainsFunc(loadExchangeEdits(dir), func(e exchangeEdits) bool { return e.ID == rec.ID }) {
		return nil
	}
	blocks, _ := s.parseAndLogEditBlocks(rec.Answer)
	return s.keepEdits(dir, rec.ID, blocks)
}
