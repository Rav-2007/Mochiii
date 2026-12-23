package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mochiii/daemon/mcp"
	"mochiii/editapply"
	"mochiii/protocol"
)

// AN EDIT AUTO-APPROVE ANSWERED IS WRITTEN AT ONCE (owner, 2026-12-22).
//
// From a user's screenshot: Mochiii in a Windows home folder (no working copy:
// too large), auto-approve on, a React app. The agent edited App.js, was asked
// to "run in local server", and answered "you need to accept my pending edit"
// -- while the chat already said "edits: 1 applied". Both were true at
// different moments: with no working copy an edit is a proposal, and
// auto-approve applied the proposals only when the turn ended, so within the
// turn nothing the agent ran could see its own edit.
//
// Now, on a turn with no working copy for the file, an edit whose propose_edit
// call auto-approve answered is written to the real file then and there: the
// same gates (PrepareEdit's confinement and match, Apply's staleness check and
// atomic write), a backup session /undo and /rewind find (outsideRecord), and
// its lines on the user's screen (FileChange). Keyed on THIS CALL's answer, not
// on a flag sent with the question: turning auto-approve off mid-turn makes
// the next edit a question for the person again, and their yes files a
// proposal as it always did. What auto-approve leaves to the person -- an edit
// to MOCHIII.md or to their own settings (autorule.go) -- is never answered by
// it, so never reaches here.

type autoApprovedKey struct{}

// withAutoApproved marks a call's context: auto-approve answered it.
func withAutoApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, autoApprovedKey{}, true)
}

// autoApproved reports whether auto-approve answered this call.
func autoApproved(ctx context.Context) bool {
	on, _ := ctx.Value(autoApprovedKey{}).(bool)
	return on
}

// appliesAtOnce reports whether an edit prepared against the real project is
// written now rather than filed for review: auto-approve answered its call,
// it is inside the project, and the turn is an ordinary one (a /spec or
// /instructions draft, and a /spec check, keep their own review).
func (p *proposalSink) appliesAtOnce(ctx context.Context, prepared *editapply.PreparedEdit) bool {
	return p != nil && autoApproved(ctx) && prepared != nil && prepared.OutsideRoot == "" &&
		p.docMode == "" && !p.checking
}

// applyAtOnce writes prepared to the real project, in this turn's backup
// session, and says so to the model and on the user's screen.
func (s *Server) applyAtOnce(ctx context.Context, realRoot, shown string, prepared *editapply.PreparedEdit, proposals *proposalSink) (mcp.Result, error) {
	session, err := proposals.autoSession(realRoot, s.scope(ctx))
	if err == nil {
		err = editapply.Apply(realRoot, prepared, session)
	}
	if err != nil {
		return editFailure(shown, err.Error(), err)
	}
	if rel, err := filepath.Rel(realRoot, prepared.TargetPath); err == nil {
		proposals.appliedNow = append(proposals.appliedNow, filepath.ToSlash(rel))
	}
	what := fmt.Sprintf("changed lines %d-%d of %s", prepared.StartLine, prepared.EndLine, shown)
	if prepared.Creates {
		what = "created " + shown
	}
	if prepared.MatchNote != "" {
		what += " (" + prepared.MatchNote + ")"
	}
	return mcp.Result{
		Content: "Done: " + what + " in the user's REAL files. Auto-approve answered this edit, so it was written " +
			"at once (a backup was kept: /undo takes it back). read_file shows it, and commands and servers see it " +
			"now. Do not propose it again, and do not tell the user it is waiting for them.",
		Changes: appliedChanges(shown, prepared),
	}, nil
}

// autoSession is this turn's backup session for edits written at once, made
// on the first, with the record /undo and /rewind find it by.
func (p *proposalSink) autoSession(realRoot string, sc chatScope) (string, error) {
	if p.autoBackup != "" {
		return p.autoBackup, nil
	}
	dir, err := editapply.NewBackupSessionDir(realRoot)
	if err != nil {
		return "", err
	}
	rec, _ := json.Marshal(outsideRecord{Command: "edits auto-approve applied", At: time.Now().UTC(),
		Surface: string(sc.Surface), Window: sc.Window})
	if err := os.WriteFile(filepath.Join(dir, outsideRecordName), rec, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	_ = editapply.PinBackupSession(dir, sc.Window)
	p.autoBackup = dir
	return dir, nil
}

// appliedChanges is the edit's lines for the user's screen, as a command's
// changes are drawn (filechanges.go); a file named like credentials is named,
// its lines not shown.
func appliedChanges(shown string, p *editapply.PreparedEdit) []protocol.FileChange {
	path := filepath.ToSlash(shown)
	if editapply.MatchesSecretName(filepath.Base(p.TargetPath)) {
		return []protocol.FileChange{{Kind: protocol.FileChanged, Path: path, Note: "its name looks like credentials, so its lines are not shown"}}
	}
	if p.Creates {
		c := protocol.FileChange{Kind: protocol.FileCreated, Path: path, Start: 1}
		c.After, c.Lines = cutLines(p.NewContent)
		return []protocol.FileChange{c}
	}
	return changedHunks(path, p.Original, p.NewContent)
}
