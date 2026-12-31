package main

import (
	"context"
	"time"

	"mochiii/protocol"
)

// A SESSION THAT WAS CUT OFF CAN BE BROUGHT BACK (docs/SESSION_RESUME.md; owner,
// 2026-12-30: "uses the same session when it is resolved or restart the
// terminal"). Every finished exchange was already in memory.db, under the id of a
// window that no longer exists, and nothing could reach it.
//
// The terminal keeps a record of itself while it is open and removes it when its
// user leaves on purpose (protocol/windowrecord.go), so a record nobody holds is a
// session that was cut off. This file finds the newest one that holds a chat: at
// launch, told about once (HandshakeExtras.SessionOffer), and for /resume last,
// whenever it is asked (HistoryCutOff). The terminal then takes the window's id
// over and goes on with the chat where it is; nothing is copied here.
//
// THE NEWEST ONLY, as taskoffer.go offers only the latest task, and so that the
// line and /resume last always mean the same session.

// sessionLastRunes bounds the last question quoted in an offer.
const sessionLastRunes = 120

// windowsDir is where this project's window records are; "" when it cannot say.
func (s *Server) windowsDir() string {
	realRoot := s.realRootOrEmpty()
	if realRoot == "" {
		return ""
	}
	state, err := StateDir()
	if err != nil {
		return ""
	}
	return protocol.WindowsDir(state, realRoot)
}

// sessionOffer is the launch's: the newest session cut off, unless it was told
// about already; nil for a client that did not ask. It never fails a handshake.
func (s *Server) sessionOffer(ctx context.Context, hs protocol.HandshakeRequest, now time.Time) *protocol.SessionOffer {
	if !hs.HasCapability(protocol.CapSessionOffer) {
		return nil
	}
	o := s.cutOffSession(ctx, now)
	if o == nil {
		return nil
	}
	dir := s.windowsDir()
	if protocol.WindowOffered(dir, o.Window) {
		return nil
	}
	// Not recorded means told again at the next launch: better twice than never.
	if err := protocol.MarkWindowOffered(dir, o.Window); err != nil {
		s.logger.Printf("session offer: recording it failed: %v", err)
	}
	return o
}

// cutOffSession is the newest terminal session of this project that was cut off
// within idleWindowTTL and holds a chat, or nil.
func (s *Server) cutOffSession(ctx context.Context, now time.Time) *protocol.SessionOffer {
	dir := s.windowsDir()
	if dir == "" || s.memory == nil {
		return nil
	}
	var newest *protocol.SessionOffer
	for window, opened := range protocol.Windows(dir) {
		if !protocol.WindowCutOff(dir, window) {
			continue
		}
		sc := chatScope{Workspace: s.workspace, Surface: SurfaceTerminal, Window: window}
		s.endForResume(window) // exchangejournal.go
		s.settleExchanges(sc)  // the question it was answering joins its chat (exchangesettle.go)
		o := s.sessionOf(ctx, window, opened)
		if o == nil || now.Sub(o.Updated) > idleWindowTTL || (newest != nil && !o.Updated.After(newest.Updated)) {
			continue
		}
		o.Unreviewed = len(s.waitingEdits(sc).blocks)
		newest = o
	}
	return newest
}

// sessionOf is what window's chat holds, nil when it holds nothing.
func (s *Server) sessionOf(ctx context.Context, window string, opened time.Time) *protocol.SessionOffer {
	rows, err := s.memory.turnRows(ctx, chatScope{Workspace: s.workspace, Surface: SurfaceTerminal, Window: window})
	if err != nil {
		s.logger.Printf("session offer: %v", err)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	// A saved chat that was resumed keeps the times its turns were first said, so
	// the window's own start can be the later of the two.
	o := &protocol.SessionOffer{Window: window, Updated: opened}
	if at, err := time.Parse(time.RFC3339Nano, rows[len(rows)-1].CreatedAt); err == nil && at.After(opened) {
		o.Updated = at
	}
	o.Unfinished = incompleteReasonOf(rows[len(rows)-1].Content) == protocol.IncompleteInterrupted
	questions := rewindQuestions(rows)
	if o.Questions = len(questions); o.Questions > 0 {
		o.Last = truncateRunes(oneLine(questions[0].Text), sessionLastRunes)
	}
	return o
}

// windowRecent reports whether window's terminal is open now, or opened after
// cutoff, by its own record: true even when this daemon started after it and has
// not heard from it. A resumed saved chat's turns are as old as they were said,
// so the turns alone would call its window idle.
func (s *Server) windowRecent(window string, cutoff time.Time) bool {
	dir := s.windowsDir()
	return dir != "" && (protocol.Windows(dir)[window].After(cutoff) || protocol.WindowHeld(dir, window))
}

// sweepWindowRecords removes the records of windows cut off before cutoff whose
// chat is gone: there is nothing left to bring back.
func (s *Server) sweepWindowRecords(live map[string]bool, cutoff time.Time) {
	dir := s.windowsDir()
	if dir == "" {
		return
	}
	s.sweepExchanges(cutoff) // exchangesettle.go
	for window, opened := range protocol.Windows(dir) {
		if !live[window] && opened.Before(cutoff) {
			protocol.ForgetWindow(dir, window) // refuses one that is open
		}
	}
}
