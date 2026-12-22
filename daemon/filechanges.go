package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"mochiii/editapply"
	"mochiii/protocol"
)

// WHAT A TOOL CHANGED OUTSIDE REVIEW IS SHOWN WITH ITS LINES (owner,
// 2026-12-22, with auto-approve on: "it must show the content where the agent
// update, create, delete, alter").
//
// An edit is a diff, and the client draws it -- as a card waiting for y, or,
// under auto-approve, in the chat as it is applied (clients/tui/autoedits.go).
// Three other ways the agent changes files had no lines on screen at all:
//
//   - delete_path: the file went to the trash, and the chat said "delete_path".
//   - move_path: the same, with no "from" or "to".
//   - run_command in the REAL project (git, installers, or every command when
//     the turn has no working copy): what `sed -i`, `rm` or `cat >` did was
//     named to the model, and nothing showed the user.
//
// Each now returns its changes (mcp.Result.Changes), which ride on the call's
// succeeded activity to the client: the lines a delete took out, a move's two
// paths, and for a command each file it created, changed or deleted, a
// changed file as the places that changed (lineHunks), not the whole file.
//
// FOR A COMMAND, THE LINES BEFORE ARE READ FIRST (takeTextSnapshot): text files
// of the project up to changeMaxFileBytes each and changeMaxSnapBytes in all,
// in memory, dropped after. A project past that still has its changes named,
// with a note that the earlier lines were not kept.
//
// THE USER'S OWN SCREEN ONLY: never sent to the model, never saved. A file
// whose name looks like credentials is named and its lines are not shown;
// .gitignored files are not compared at all (projectStates).

const (
	changeMaxFileBytes = 256 << 10 // a file larger is named, not read
	changeMaxSnapBytes = 8 << 20   // the most one command's before-copy holds
	changeMaxLines     = 200       // the most lines of one change sent; the client shows fewer
	changeMaxChanges   = 40        // the most changes one call reports
)

// changeText reads path as text to show: its text, or why it is not shown.
func changeText(path string) (text, note string) {
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return "", "could not be read"
	case info.IsDir():
		return "", "a folder"
	case !info.Mode().IsRegular():
		return "", "not a regular file"
	case editapply.MatchesSecretName(filepath.Base(path)):
		return "", "looks like a credentials file, so its lines are not shown"
	case info.Size() > changeMaxFileBytes:
		return "", fmt.Sprintf("%d KB, too big to show", info.Size()>>10)
	}
	raw, size, err := readBoundedFile(path, changeMaxFileBytes+1) // bounded at the read: it may have grown since the stat
	if err != nil {
		return "", "could not be read"
	}
	if int64(len(raw)) > changeMaxFileBytes {
		return "", fmt.Sprintf("%d KB, too big to show", size>>10)
	}
	if strings.ContainsRune(string(raw), 0) || !utf8.Valid(raw) {
		return "", "not text"
	}
	return string(raw), ""
}

// cutLines keeps the first changeMaxLines lines of s, and says how many there
// were when it cut (0 when it did not).
func cutLines(s string) (string, int) {
	lines := splitLinesKeep(s)
	if len(lines) <= changeMaxLines {
		return s, 0
	}
	return strings.Join(lines[:changeMaxLines], ""), len(lines)
}

// deletedChange is what deleting t takes out, read before it goes.
func deletedChange(t opTarget) protocol.FileChange {
	c := protocol.FileChange{Kind: protocol.FileDeleted, Path: t.display}
	if info, err := os.Lstat(t.abs); err == nil && info.IsDir() {
		n := 0
		_ = filepath.WalkDir(t.abs, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		c.Note = fmt.Sprintf("a folder of %d file%s", n, pluralS(n))
		return c
	}
	text, note := changeText(t.abs)
	if note != "" {
		c.Note = note
		return c
	}
	c.Start = 1
	c.Before, c.Lines = cutLines(text)
	if c.Before == "" {
		c.Note = "it was empty"
	}
	return c
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// textSnapshot is the project's text files, read before a command runs.
type textSnapshot map[string]string

// takeTextSnapshot reads the files of states (projectStates of root) that are
// text and small enough, up to changeMaxSnapBytes in all.
func takeTextSnapshot(root string, states map[string]stagedState) textSnapshot {
	snap := textSnapshot{}
	var total int64
	for rel, st := range states {
		if st.size > changeMaxFileBytes || total+st.size > changeMaxSnapBytes {
			continue
		}
		if text, note := changeText(filepath.Join(root, rel)); note == "" {
			snap[rel] = text
			total += int64(len(text))
		}
	}
	return snap
}

// commandChanges are what a command changed in root: changed (statesChanged)
// read against before (the states) and snap (the text) taken before it ran.
func commandChanges(root string, changed []string, before map[string]stagedState, snap textSnapshot) []protocol.FileChange {
	var out []protocol.FileChange
	for _, rel := range changed {
		if len(out) >= changeMaxChanges {
			break
		}
		path := filepath.ToSlash(rel)
		_, existed := before[rel]
		_, err := os.Lstat(filepath.Join(root, rel))
		exists := err == nil
		old, had := snap[rel]
		switch {
		case existed && !exists:
			c := protocol.FileChange{Kind: protocol.FileDeleted, Path: path}
			if had {
				c.Start = 1
				c.Before, c.Lines = cutLines(old)
			} else {
				c.Note = "its lines were not kept before the command ran"
			}
			out = append(out, c)
		case !existed && exists:
			c := protocol.FileChange{Kind: protocol.FileCreated, Path: path}
			if text, note := changeText(filepath.Join(root, rel)); note != "" {
				c.Note = note
			} else {
				c.Start = 1
				c.After, c.Lines = cutLines(text)
			}
			out = append(out, c)
		case exists:
			text, note := changeText(filepath.Join(root, rel))
			switch {
			case note != "":
				out = append(out, protocol.FileChange{Kind: protocol.FileChanged, Path: path, Note: note})
			case !had:
				out = append(out, protocol.FileChange{Kind: protocol.FileChanged, Path: path,
					Note: "its lines before the command were not kept, so the change cannot be shown"})
			default:
				out = append(out, changedHunks(path, old, text)...)
			}
		}
	}
	return out
}

// changedHunks are the places old became now, each its own change.
func changedHunks(path, old, now string) []protocol.FileChange {
	a, b := splitLinesKeep(old), splitLinesKeep(now)
	var out []protocol.FileChange
	for _, h := range lineHunks(a, b) {
		c := protocol.FileChange{Kind: protocol.FileChanged, Path: path, Start: h.a0 + 1}
		var cutA, cutB int
		c.Before, cutA = cutLines(strings.Join(a[h.a0:h.a1], ""))
		c.After, cutB = cutLines(strings.Join(b[h.b0:h.b1], ""))
		if cutA > 0 || cutB > 0 {
			c.Lines = (h.a1 - h.a0) + (h.b1 - h.b0)
		}
		out = append(out, c)
		if len(out) >= changeMaxChanges {
			break
		}
	}
	return out
}
