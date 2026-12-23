package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mochiii/editapply"
)

// The working copy's size, measured before a turn is told anything about it.
// In its own file, not stage.go: code added there shifts the 40-line windows
// the retrieval eval answers from (it cost gated question 21 on PR #241).

// stageSizeError is errStageTooLarge with what was crossed and where: the user
// was told "larger than 50000 files or 500 MB" and could not tell which, or
// that the project being counted was their whole home folder.
type stageSizeError struct {
	root    string
	byFiles bool // false: the bytes limit was crossed first
}

func (e stageSizeError) Error() string {
	return errStageTooLarge.Error() + ": " + e.crossed()
}

func (e stageSizeError) Is(target error) bool { return target == errStageTooLarge }

// crossed says which limit was crossed, for the user and for the model.
func (e stageSizeError) crossed() string {
	if e.byFiles {
		return fmt.Sprintf("it holds more than %d files", stageMaxFiles)
	}
	return fmt.Sprintf("its files add up to more than %d MB", stageMaxBytes>>20)
}

// isHome reports whether the project is the user's home folder, where the
// count takes in every app's data, downloads and caches.
func (e stageSizeError) isHome() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	a, errA := os.Stat(home)
	b, errB := os.Stat(e.root)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// stageCountLimit counts one more file of size bytes against the copy's
// limits, returning the error once one is crossed.
func stageCountLimit(root string, files *int, total *int64, size int64) error {
	*files++
	*total += size
	switch {
	case *files > stageMaxFiles:
		return stageSizeError{root: root, byFiles: true}
	case *total > stageMaxBytes:
		return stageSizeError{root: root}
	}
	return nil
}

// stageSkipsDir reports whether the copy leaves a folder out: the copies
// themselves, protected folders, linked dependency folders (which cost nothing)
// and gitignored ones -- the folders copyFrom does not copy.
func stageSkipsDir(path, rel, copies string, ignore *gitignoreMatcher, name string) bool {
	return path == copies || editapply.IsProtectedDirName(name) || stageLinkedDirs[name] || ignore.matchDir(rel)
}

// THE TURN IS TOLD THE TRUTH (found 2026-12-22). The copy is made on first
// use, so a project too large for it was found only after the turn's
// instructions had told the model "YOUR EDITS TAKE EFFECT IN A WORKING COPY ...
// the user's real files stay untouched". A model started in a Windows home
// folder repeated that to its user while auto-approve wrote its edits to the
// real files. Now newTurnSink measures first: a walk that copies nothing and
// stops at the first limit crossed, remembered for a while so a large folder
// is not walked again on every turn.
const (
	stageFitsRemembered  = time.Minute
	stageLargeRemembered = 10 * time.Minute
)

type stageMeasured struct {
	err error
	at  time.Time
}

var (
	stageMeasuredMu sync.Mutex
	stageMeasures   = map[string]stageMeasured{}
)

// measureForCopy returns a stageSizeError when root is too large to copy, and
// nil when it fits or could not be measured (the copy then decides, as before).
func measureForCopy(root string) error {
	key := fmt.Sprintf("%s\x00%d\x00%d", root, stageMaxFiles, stageMaxBytes)
	stageMeasuredMu.Lock()
	seen, ok := stageMeasures[key]
	stageMeasuredMu.Unlock()
	keep := stageFitsRemembered
	if seen.err != nil {
		keep = stageLargeRemembered
	}
	if ok && time.Since(seen.at) < keep {
		return seen.err
	}
	err := walkForCopySize(root)
	stageMeasuredMu.Lock()
	stageMeasures[key] = stageMeasured{err: err, at: time.Now()}
	stageMeasuredMu.Unlock()
	return err
}

func walkForCopySize(root string) error {
	parent, _ := stageParentDir()
	ignore := newGitignoreMatcher(root)
	var files int
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil //nolint:nilerr // what the copy cannot read, it leaves out
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil //nolint:nilerr
		}
		if d.IsDir() {
			if stageSkipsDir(path, rel, parent, ignore, d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || ignore.matchFile(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil //nolint:nilerr
		}
		return stageCountLimit(root, &files, &total, info.Size())
	})
	var size stageSizeError
	if errors.As(err, &size) {
		return size
	}
	return nil
}

// promisesCopy reports whether this turn's text may tell the model it works
// in a working copy: the copy is made on first use, but a source is set only
// when the project was measured and fits (newTurnSink).
func (p *proposalSink) promisesCopy() bool { return p != nil && p.stageFrom != "" && p.scopedBy == nil }

// noWorkingCopyDirective is what a turn that would have had a working copy is
// told when the project is too large for one. Other text a turn can carry (a
// long task's mechanics, a tool's error) still mentions a working copy, so it
// says outright that none of that holds.
func noWorkingCopyDirective(err error) string {
	why := "the project is too large to copy"
	var size stageSizeError
	if errors.As(err, &size) {
		why += " (" + size.crossed() + ")"
		if size.isHome() {
			why += ". The project is the user's HOME FOLDER, so every app's data, downloads and caches were " +
				"counted; if they meant one project inside it, tell them to start Mochiii in that project's folder"
		}
	}
	return "THIS TURN HAS NO WORKING COPY: " + why + ". Your edits are proposals to the user's REAL files: each " +
		"is written when the user accepts it, at once when they have auto-approve on. Until then read_file, " +
		"grep and commands see the files without your proposed edits. Never tell the user your changes are " +
		"staged, held in a copy, or that their files are untouched; anything in these instructions about a " +
		"working copy does not apply to this turn."
}

// measuredSource is a turn's working-copy source after measuring it: from
// unchanged when it fits (or is ""), and "" with the reason when it is too
// large, so the user is told as when making the copy fails.
func measuredSource(from string) (string, error) {
	if from == "" {
		return "", nil
	}
	if err := measureForCopy(from); err != nil {
		return "", err
	}
	return from, nil
}

// turnCopyNote is what the turn's system message says about the working copy:
// that it has one, that it has none because the project is too large, or
// nothing (plan modes, a config that switched it off).
func turnCopyNote(sink *proposalSink) string {
	switch {
	case sink.scopedBy != nil:
		return scopedCopyDirective(sink.scopedBy) // stagescope.go
	case sink.stageFrom != "":
		return workingCopyDirective
	case errors.Is(sink.stageErr, errStageTooLarge):
		return noWorkingCopyDirective(sink.stageErr)
	}
	return ""
}

// stageSizeDetail is the user's message for a project too large to copy:
// "larger than 50000 files or 500 MB" read as an exaggeration to a user whose
// project was small, when Mochiii had been started in their home folder and
// counted all of it.
func stageSizeDetail(err error) string {
	var size stageSizeError
	if !errors.As(err, &size) {
		return fmt.Sprintf("this project is larger than %d files or %d MB, so this turn has no private "+
			"working copy: its edits go to your real files when you accept them, and it cannot test them first",
			stageMaxFiles, stageMaxBytes>>20)
	}
	where := "this project"
	if size.isHome() {
		where = "this project is your home folder, so every app's data, downloads and caches were counted, and it"
	}
	detail := where + " " + size.crossed() + ", so this turn has no private working copy: its edits " +
		"go to your real files when you accept them, and it cannot test them first"
	if size.isHome() {
		detail += ". Start Mochiii in your project's own folder to have one"
	}
	return detail
}
