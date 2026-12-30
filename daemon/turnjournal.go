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
// 2026-12-30). A turn was saved when it ended, so whatever ended it first -- a
// crash, kill -9, lost power -- took the question, the answer so far and every
// edit nobody had reviewed yet.
//
// Now a terminal's turn writes two files while it runs, under
//
//	<state>/turns/<workspace tag>/<window>/
//
//	<turn>.json   the question, the answer so far, the tools used
//	edits.json    the edits waiting for their review, by turn
//
// The first goes when the turn ends. The second outlives it: a
// terminal can also die with the review open, so a turn's edits stay until the
// terminal says the review ended (HistoryReviewed). What is found later, and is no
// turn this daemon is running, was cut off: settleTurns saves it in the chat once,
// marked as interrupted, and its edits go to the ordinary review (waitingEdits).
// Nothing is asked again and nothing is applied here.
//
// ONLY AN INTERACTIVE TERMINAL'S TURNS. An unattended run and one that asked to
// store nothing are not kept, and the editor's chat is not this file's. A long task
// and a swarm keep their question and text here and their edits in their own
// ledgers.
//
// IT HANGS ON THE TURN'S ONE WRITE PATH (turnwriter.go), so whatever the user was
// shown is what is kept, on the agent path and the plain one alike.

const (
	// turnSaveEvery is the most answer text a crash can lose, in time.
	turnSaveEvery = 2 * time.Second
	// turnScanShare bounds what looking for changed files costs a turn: a scan
	// that took d is not repeated for turnScanShare*d.
	turnScanShare = 10
	// turnAbandonWait is how long a turn whose terminal is gone gets to stop.
	turnAbandonWait = 2 * time.Second
	turnEditsFile   = "edits.json"
	maxTurnRecord   = 32 << 20
	maxTurnsWaiting = 5 // turns whose edits edits.json holds at most, the newest
)

// journalledTurn is <turn>.json.
type journalledTurn struct {
	Turn     string    `json:"turn"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
	Question string    `json:"question"` // scrubbed, as persistTurn stores it
	Answer   string    `json:"answer,omitempty"`
	Tools    []string  `json:"tools,omitempty"`
	// TextEdits says edit blocks written in the answer are offered for review:
	// not in plan mode, a check, a document, a long task or a swarm.
	TextEdits bool `json:"text_edits,omitempty"`
}

// turnEdits is one turn's edits in edits.json. TooLarge stands for edits past
// maxTaskDiffBytes, which are not kept.
type turnEdits struct {
	Turn     string          `json:"turn"`
	Blocks   []taskDiffBlock `json:"blocks,omitempty"`
	TooLarge bool            `json:"too_large,omitempty"`
}

// turnsInFlight is this daemon's running turns, by turn; mu also covers every
// edits.json. The zero value is ready to use.
type turnsInFlight struct {
	mu     sync.Mutex
	byTurn map[string]*turnJournal
}

// turnJournal keeps one running turn. Every method takes a nil one: a turn that is
// not kept.
type turnJournal struct {
	s     *Server
	sc    chatScope
	dir   string
	ended chan struct{}

	mu       sync.Mutex
	rec      journalledTurn
	answer   strings.Builder
	unsaved  bool
	savedAt  time.Time
	late     *time.Timer // saves what no later message came to save; nil when none is due
	over     bool
	cancel   context.CancelFunc
	left     bool // its terminal is gone, and another has taken the session over
	offered  bool // edits.json holds what its review will show
	failed   bool // a write failed and was logged: once a turn is enough
	sink     *proposalSink
	changed  bool // a tool may have changed files since the last scan
	scanned  time.Time
	scanCost time.Duration
}

type turnJournalKey struct{}

func journalFrom(ctx context.Context) *turnJournal {
	j, _ := ctx.Value(turnJournalKey{}).(*turnJournal)
	return j
}

// withTurnJournal starts keeping the turn that answers req, when it is an
// interactive terminal's. newTurnWriter takes it from the context, and its done
// ends it. What an earlier turn of the window left is settled first, so the chat
// stays in order.
func (s *Server) withTurnJournal(ctx context.Context, req protocol.PromptRequest) context.Context {
	flags, sc := connFlagsOf(ctx), s.scope(ctx)
	if flags.unattended || flags.noPersist || s.memory == nil || sc.Surface != SurfaceTerminal {
		return ctx
	}
	dir := s.turnsDir(sc.Window)
	if dir == "" {
		return ctx
	}
	s.settleTurns(sc)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.logger.Printf("turn journal: %v", err)
		return ctx
	}
	now := time.Now().UTC()
	question, _ := scrub(req.Prompt, s.noScrub())
	j := &turnJournal{s: s, sc: sc, dir: dir, ended: make(chan struct{}), unsaved: true, rec: journalledTurn{
		Turn: newTaskID(now), Started: now, Question: question,
		TextEdits: !isPlanMode(req.Mode) && !isDocMode(req.Mode) && !isCheckMode(req.Mode) &&
			!isSwarmRequest(req) && !isTaskRequest(req),
	}}
	s.turns.mu.Lock()
	for s.turns.byTurn[j.rec.Turn] != nil { // the same second and the same two random bytes
		j.rec.Turn = newTaskID(now)
	}
	if s.turns.byTurn == nil {
		s.turns.byTurn = map[string]*turnJournal{}
	}
	s.turns.byTurn[j.rec.Turn] = j
	s.turns.mu.Unlock()
	j.mu.Lock()
	j.save()
	j.mu.Unlock()
	return context.WithValue(ctx, turnJournalKey{}, j)
}

// isTaskRequest reports whether req runs a long task, whose ledger keeps its edits.
func isTaskRequest(req protocol.PromptRequest) bool {
	return isLongTaskMode(req.Mode) || req.Task != ""
}

// turnsDir is where window's turns are kept; "" when it cannot say.
func (s *Server) turnsDir(window string) string {
	windows := s.windowsDir()
	if windows == "" || !windowPattern.MatchString(window) {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Dir(windows)), "turns", filepath.Base(windows), window)
}

// save writes the turn's file. The caller holds mu. A failure is logged once and
// never stops a turn.
func (j *turnJournal) save() {
	j.rec.Answer, j.rec.Updated = j.answer.String(), time.Now().UTC()
	data, err := json.Marshal(j.rec)
	if err == nil {
		err = writeTaskFile(j.dir, j.rec.Turn+".json", data)
	}
	j.unsaved, j.savedAt = false, time.Now()
	j.say(err)
}

func (j *turnJournal) say(err error) {
	if err != nil && !j.failed {
		j.failed = true
		j.s.logger.Printf("turn journal: this turn could not be kept as it goes: %v", err)
	}
}

// watch keeps sink's edits as the turn's own. Not a long task's or a swarm's, which
// their ledgers keep, nor a check's or a plan's, which offers none.
func (j *turnJournal) watch(sink *proposalSink, req protocol.PromptRequest) {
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

// saw keeps what one message of the turn showed the user, and returns it.
func (j *turnJournal) saw(resp protocol.TokenResponse) protocol.TokenResponse {
	if j == nil {
		return resp
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if resp.Token != "" {
		j.answer.WriteString(resp.Token)
		j.unsaved = true
	}
	now := false // a tool is where a turn stops writing for a while
	if a := resp.ToolActivity; a != nil {
		now = true
		if a.Phase == protocol.ToolPhaseSucceeded || a.Phase == protocol.ToolPhaseFailed {
			j.rec.Tools, j.unsaved = append(j.rec.Tools, strings.TrimPrefix(a.Server+"__"+a.Tool, "__")), true
			j.changed = j.changed || a.Server == mcp.BuiltinServerName && changesReviewed(a.Tool)
		}
	}
	if j.changed && time.Since(j.scanned) >= turnScanShare*j.scanCost {
		j.scan()
	}
	if j.unsaved && (now || time.Since(j.savedAt) >= turnSaveEvery) {
		j.save()
	}
	// A model can say something and then nothing for minutes.
	if j.unsaved && j.late == nil {
		j.late = time.AfterFunc(turnSaveEvery, func() {
			j.mu.Lock()
			defer j.mu.Unlock()
			if j.late = nil; j.unsaved && !j.over {
				j.save()
			}
		})
	}
	return resp
}

// scan keeps the turn's edits as they are now. The caller holds mu.
func (j *turnJournal) scan() {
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
	j.say(j.s.keepEdits(j.dir, j.rec.Turn, blocks))
	j.changed, j.scanned, j.scanCost = false, time.Now(), time.Since(began)
}

// offering records blocks as what this turn's review will show, before the turn is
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
		j.say(j.s.keepEdits(j.dir, j.rec.Turn, blocks))
	}
	return ctx
}

// cutOff reports whether the turn's terminal is gone without its user leaving, and
// if so keeps the edits made so far. A dying process drops its connection and its
// window's lock a moment apart, so it looks more than once.
func (j *turnJournal) cutOff() bool {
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

// remove takes the turn's file away, and its edits unless a review is to show them.
// The caller holds mu.
func (j *turnJournal) remove() {
	_ = os.Remove(filepath.Join(j.dir, j.rec.Turn+".json"))
	if !j.offered {
		j.say(j.s.keepEdits(j.dir, j.rec.Turn, nil))
	}
	_ = os.Remove(j.dir) // only when nothing is left in it
}

// abandoned reports whether another terminal has taken the turn's session over.
func (j *turnJournal) abandoned() bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.left
}

// keptTurn is a turnWriter's cancel with the turn's journal, nil for a turn that is
// not kept.
type keptTurn struct {
	cancel  context.CancelFunc
	journal *turnJournal
}

// keepTurn pairs cancel with ctx's journal, and gives it to abandonTurns.
func keepTurn(ctx context.Context, cancel context.CancelFunc) keptTurn {
	j := journalFrom(ctx)
	if j != nil {
		j.mu.Lock()
		j.cancel = cancel
		j.mu.Unlock()
	}
	return keptTurn{cancel: cancel, journal: j}
}

func (k keptTurn) end() {
	k.cancel()
	k.journal.done()
}

// done ends the journal with its turn, whose file goes: the turn is saved in the
// chat, or it failed or was stopped and its user saw that. Only when Mochiii itself
// is stopping is it left, for the next daemon to settle -- which finds one that was
// saved after all, as it would after a crash between the two (keepInterrupted).
func (j *turnJournal) done() {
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
	j.s.turns.mu.Lock()
	delete(j.s.turns.byTurn, j.rec.Turn)
	j.s.turns.mu.Unlock()
	close(j.ended)
}

// abandonTurns stops the turns still running for a window whose terminal is gone,
// and waits a moment for them to be saved.
func (s *Server) abandonTurns(window string) {
	var running []*turnJournal
	s.turns.mu.Lock()
	for _, j := range s.turns.byTurn {
		if j.sc.Window == window {
			running = append(running, j)
		}
	}
	s.turns.mu.Unlock()
	deadline := time.After(turnAbandonWait)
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

// keepEdits makes blocks the edits kept for turn; none removes them.
func (s *Server) keepEdits(dir, turn string, blocks []editapply.EditBlock) error {
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	all := slices.DeleteFunc(loadTurnEdits(dir), func(e turnEdits) bool { return e.Turn == turn })
	if len(blocks) > 0 {
		e := turnEdits{Turn: turn}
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
	if extra := len(all) - maxTurnsWaiting; extra > 0 {
		all = all[extra:]
	}
	return writeTurnEdits(dir, all)
}

// writeTurnEdits writes edits.json, or removes it when nothing is left. The caller
// holds turns.mu.
func writeTurnEdits(dir string, all []turnEdits) error {
	if len(all) == 0 {
		if err := os.Remove(filepath.Join(dir, turnEditsFile)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return writeTaskFile(dir, turnEditsFile, data)
}

// loadTurnEdits reads edits.json; one that cannot be read is as good as none.
func loadTurnEdits(dir string) []turnEdits {
	data, size, err := readBoundedFile(filepath.Join(dir, turnEditsFile), 2*maxTaskDiffBytes)
	if err != nil || size > 2*maxTaskDiffBytes {
		return nil
	}
	var all []turnEdits
	if json.Unmarshal(data, &all) != nil {
		return nil
	}
	return all
}

// keepTextEdits keeps the edit blocks finished in a cut-off answer's text, when the
// turn had no edits of its own.
func (s *Server) keepTextEdits(dir string, rec journalledTurn) error {
	if !rec.TextEdits || slices.ContainsFunc(loadTurnEdits(dir), func(e turnEdits) bool { return e.Turn == rec.Turn }) {
		return nil
	}
	blocks, _ := s.parseAndLogEditBlocks(rec.Answer)
	return s.keepEdits(dir, rec.Turn, blocks)
}
