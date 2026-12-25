package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"mochiii/editapply"
	"mochiii/protocol"
)

// A FOLDER TOO LARGE TO COPY STILL GETS A WORKING COPY: OF THE PROJECT BEING
// WORKED ON (owner, 2026-12-22: "when the mochiii is opened even in home, the
// agent be able to manage ... only focus what the user asks and wants to do").
//
// Started in a home folder (a friend's held 448,130 files and 48 GB), the
// turn measured the whole folder, found it too large, and had no working copy
// at all: no edit could be tested before review, and none could be built on.
// But the user was working on one React app inside it. Now such a turn copies,
// on first use, only the project folder the work is in -- the nearest folder
// above the edited file, or the command's folder, that holds a project marker
// (package.json, .git, go.mod ...) -- and each further project it reaches the
// same way, within the same limits as a whole copy. A file in no project is
// copied alone.
//
// THE COPY KEEPS THE PROJECT'S PATHS. It is a copy of the root with only those
// parts in it, so every workspace-relative path means what it meant: edits,
// netChanges and the review are unchanged. What is NOT in the copy is read,
// listed and searched in the real folder (covers), and a command whose folder
// is in no project runs there too, as on a turn with no copy.

// projectMarkers are the names whose presence makes a folder a project.
var projectMarkers = []string{
	".git", ".hg", ".svn", "package.json", "deno.json", "pyproject.toml", "requirements.txt", "setup.py",
	"Pipfile", "go.mod", "Cargo.toml", "pom.xml", "build.gradle", "build.gradle.kts", "composer.json",
	"Gemfile", "CMakeLists.txt", "Makefile", "pubspec.yaml", "mix.exs", protocol.InstructionsFile, "index.html",
}

// projectMarkerExts are extensions whose presence makes a folder a project
// (a Visual Studio solution or project).
var projectMarkerExts = []string{".sln", ".csproj"}

// hasProjectMarker reports whether dir holds a project marker.
func hasProjectMarker(dir string) bool {
	for _, name := range projectMarkers {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	entries, err := readDirBounded(dir, 2000)
	if err != nil {
		return false
	}
	for _, e := range entries {
		for _, ext := range projectMarkerExts {
			if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ext) {
				return true
			}
		}
	}
	return false
}

// stageScope is what a partial working copy holds.
type stageScope struct {
	parts   []string         // workspace-relative folders and files copied, in the order reached
	files   int              // what they hold, against stageMaxFiles
	bytes   int64            // and stageMaxBytes
	refused map[string]error // project folders found too large to copy, so not tried again
	last    string           // the folder of the part most recently reached: where sandbox_exec runs
}

// clone is a copy of sc a fork can change on its own (stagefork.go); nil for
// nil, the whole project.
func (sc *stageScope) clone() *stageScope {
	if sc == nil {
		return nil
	}
	c := *sc
	c.parts = slices.Clone(sc.parts)
	c.refused = maps.Clone(sc.refused)
	return &c
}

// newWorkingCopy is the turn's working copy of realRoot: all of it, or, when
// scoped, an empty copy that takes in the projects worked on as they are reached.
func newWorkingCopy(realRoot string, scoped bool) (*stagedWorkspace, error) {
	if !scoped {
		return newStagedWorkspace(realRoot)
	}
	parent, err := stageParentDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, protocol.WorkspaceTag(realRoot)+"-")
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &stagedWorkspace{real: realRoot, root: root, manifest: map[string]stagedFile{}, touched: map[string]bool{},
		scope: &stageScope{refused: map[string]error{}}}, nil
}

// copyFrom copies the whole project; a partial copy starts empty.
func (st *stagedWorkspace) copyFrom() error {
	if st.scope != nil {
		return nil
	}
	return st.copyTree(st.real)
}

// counters are what copyTree counts against the limits: fresh for a whole
// copy, the scope's running totals for a partial one.
func (st *stagedWorkspace) counters() (*int, *int64) {
	if st.scope == nil {
		var files int
		var total int64
		return &files, &total
	}
	return &st.scope.files, &st.scope.bytes
}

// copied reports, for a partial copy taking in a folder, a file it already
// holds: never copied over, since an edit may have changed it.
func (st *stagedWorkspace) copied(rel string) bool {
	if st.scope == nil {
		return false
	}
	_, had := st.manifest[rel]
	return had || st.touched[rel]
}

// whole is the copy when it holds the whole project, nil for a partial one or
// none: for what reads the copy's root as the project's (the repository map).
func (st *stagedWorkspace) whole() *stagedWorkspace {
	if st == nil || st.scope != nil {
		return nil
	}
	return st
}

// covers reports whether the copy stands in for the project at rel. A whole
// copy covers everything; a partial one, what it has taken in.
func (st *stagedWorkspace) covers(rel string) bool {
	if st == nil || st.scope == nil {
		return st != nil
	}
	rel = filepath.Clean(rel)
	if rel == "." || st.touched[rel] {
		return rel != "."
	}
	for _, part := range st.scope.parts {
		if rel == part || strings.HasPrefix(rel, part+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// searchesCopy reports whether a read or search of p (as the model gave it,
// "" for the root) is served from the copy.
func (st *stagedWorkspace) searchesCopy(p string) bool {
	if st == nil || st.scope == nil {
		return st != nil
	}
	p = strings.TrimSpace(p)
	if p == "" || p == "." {
		return false
	}
	rel, ok := st.relFor(p)
	return ok && st.covers(rel)
}

// cover makes the copy stand in for rel if it can: the project folder around
// it is taken in (or rel alone, a file in no project). dir says rel names a
// folder, which is never taken in alone. False leaves rel to the real project.
func (st *stagedWorkspace) cover(rel string, dir bool) bool {
	if st == nil {
		return false
	}
	if st.covers(rel) {
		return true
	}
	rel = filepath.Clean(rel)
	if rel == "." || rootedPath(rel) || leavesRoot(rel) || editapply.ProtectedDirComponent(rel) != "" {
		return false
	}
	part := st.projectOf(rel, dir)
	if part == "" {
		if dir {
			return false
		}
		part = rel
	}
	if _, refused := st.scope.refused[part]; refused {
		return false
	}
	if err := st.takeIn(part, part != rel || dir); err != nil {
		st.scope.refused[part] = err
		return false
	}
	return true
}

// projectOf is the nearest folder at or above rel's folder, below the root,
// that holds a project marker -- in the project or in the copy (one the agent
// is making) -- or "".
func (st *stagedWorkspace) projectOf(rel string, dir bool) string {
	d := rel
	if !dir {
		d = filepath.Dir(rel)
	}
	for d != "." && d != "" && d != string(filepath.Separator) {
		if hasProjectMarker(filepath.Join(st.real, d)) || hasProjectMarker(filepath.Join(st.root, d)) {
			return d
		}
		d = filepath.Dir(d)
	}
	return ""
}

// takeIn copies part -- a project folder (isDir), a file, or a name nothing
// has yet -- into the copy, if the copy's limits allow it.
func (st *stagedWorkspace) takeIn(part string, isDir bool) error {
	full := filepath.Join(st.real, part)
	info, err := os.Lstat(full)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Nothing to copy: a file or folder the agent is about to make.
	case err != nil:
		return err
	case info.IsDir():
		if err := st.measurePart(full); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(st.root, part), 0o700); err != nil {
			return err
		}
		if err := st.copyTree(full); err != nil {
			return err
		}
	case info.Mode().IsRegular():
		if newGitignoreMatcher(st.real).matchFile(part) {
			return fmt.Errorf("%s is .gitignored", filepath.ToSlash(part))
		}
		if err := stageCountLimit(st.real, &st.scope.files, &st.scope.bytes, info.Size()); err != nil {
			return err
		}
		target := filepath.Join(st.root, part)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := copyRegularFile(full, target, info.Mode().Perm()); err != nil {
			return err
		}
		if copied, err := os.Stat(target); err == nil {
			st.manifest[part] = stagedFile{realSize: info.Size(), realMod: info.ModTime(),
				stageSize: copied.Size(), stageMod: copied.ModTime()}
		}
	default:
		return fmt.Errorf("%s is not a regular file or folder", filepath.ToSlash(part))
	}
	st.scope.parts = append(st.scope.parts, part)
	if isDir {
		st.scope.last = part
	}
	return nil
}

// measurePart walks a project folder as copyTree would copy it, without
// copying, and returns the size error when taking it in would cross the
// copy's limits: a folder is taken in whole or not at all.
func (st *stagedWorkspace) measurePart(full string) error {
	parent, _ := stageParentDir()
	ignore := newGitignoreMatcher(st.real)
	files, total := st.scope.files, st.scope.bytes
	err := filepath.WalkDir(full, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == full {
			return nil //nolint:nilerr // what the copy cannot read, it leaves out
		}
		rel, err := filepath.Rel(st.real, path)
		if err != nil {
			return nil //nolint:nilerr
		}
		if d.IsDir() {
			if path == st.root || stageSkipsDir(path, rel, parent, ignore, d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || ignore.matchFile(rel) || st.copied(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil //nolint:nilerr
		}
		return stageCountLimit(full, &files, &total, info.Size())
	})
	var size stageSizeError
	if errors.As(err, &size) {
		return size
	}
	return nil
}

// ---------------------------------------------------------------------------
// Commands in a partial copy.
// ---------------------------------------------------------------------------

// commandPlace is the folder, workspace-relative, a command starts in and
// works on: its cwd, then a leading cd. ok is false for a folder outside the
// project.
func (st *stagedWorkspace) commandPlace(cwd, line string) (string, bool) {
	dir := "."
	if c := strings.TrimSpace(cwd); c != "" && c != "." {
		rel, ok := st.relFor(c)
		if !ok {
			return "", false
		}
		dir = filepath.Clean(rel)
	}
	if target := leadingCd(line, runtime.GOOS); target != "" {
		if abs, isAbs := expandOutsidePath(target); isAbs {
			rel, ok := st.relFor(abs)
			if !ok {
				return "", false
			}
			return filepath.Clean(rel), true
		}
		return filepath.Clean(filepath.Join(dir, target)), true
	}
	return dir, true
}

// takesCommand reports whether a command runs in the copy, taking in the
// project it works on if that is what it takes. A whole copy takes every
// command; a partial one, a command in a project folder it holds or can hold.
func (st *stagedWorkspace) takesCommand(cwd, line string) bool {
	if st == nil || st.scope == nil {
		return st != nil
	}
	dir, ok := st.commandPlace(cwd, line)
	return ok && dir != "." && st.cover(dir, true)
}

// holdsCommand is takesCommand without taking anything in: whether the copy
// already stands in for where the command works.
func (st *stagedWorkspace) holdsCommand(cwd, line string) bool {
	if st == nil || st.scope == nil {
		return st != nil
	}
	dir, ok := st.commandPlace(cwd, line)
	return ok && dir != "." && st.covers(dir)
}

// leadingCd is the folder a line's first command changes to, "" when it does
// not start with cd (or pushd). On Windows the line is cmd.exe's, whose
// backslashes are not escapes and whose cd takes /d.
func leadingCd(line, goos string) string {
	if goos == "windows" {
		first := line
		for _, sep := range []string{"&&", "&", "||", "|"} {
			if i := strings.Index(first, sep); i >= 0 {
				first = first[:i]
			}
		}
		fields := strings.Fields(first)
		if len(fields) < 2 || (!strings.EqualFold(fields[0], "cd") && !strings.EqualFold(fields[0], "pushd")) {
			return ""
		}
		rest := strings.TrimSpace(first[strings.Index(first, fields[0])+len(fields[0]):])
		if strings.HasPrefix(strings.ToLower(rest), "/d ") {
			rest = strings.TrimSpace(rest[3:])
		}
		return strings.Trim(rest, `"`)
	}
	cmds := shellCommandWords(line)
	if len(cmds) == 0 {
		return ""
	}
	words := withoutRedirections(cmds[0])
	if len(words) < 2 || (words[0] != "cd" && words[0] != "pushd") {
		return ""
	}
	for _, w := range words[1:] {
		if !strings.HasPrefix(w, "-") {
			return w
		}
	}
	return ""
}

// toCopyParts is toCopy for a partial copy: only the paths of what it holds
// are pointed at it; every other path in the line still means the real file.
func (st *stagedWorkspace) toCopyParts(line string, aliases ...string) string {
	home, _ := os.UserHomeDir()
	for _, part := range st.scope.parts {
		roots := []string{filepath.Join(st.real, part)}
		for _, a := range aliases {
			if a = filepath.Clean(a); a != "." && a != st.real {
				roots = append(roots, filepath.Join(a, part))
			}
		}
		if home != "" {
			if rel, ok := strings.CutPrefix(roots[0], home+string(filepath.Separator)); ok {
				roots = append(roots, "~"+string(filepath.Separator)+rel)
			}
		}
		for _, root := range roots {
			if slash := filepath.ToSlash(root); slash != root {
				roots = append(roots, slash)
			}
		}
		for _, root := range roots {
			line = replacePathPrefix(line, root, filepath.Join(st.root, part))
		}
	}
	return line
}

// realStates is projectStates of what the copy stands in for: the whole
// project, or each folder a partial copy holds -- not the rest of a home
// folder, walked before and after every command for nothing.
func (st *stagedWorkspace) realStates() (map[string]stagedState, bool) {
	if st.scope == nil {
		return projectStates(st.real)
	}
	all, complete := map[string]stagedState{}, true
	for _, part := range st.scope.parts {
		info, err := os.Stat(filepath.Join(st.real, part))
		if err != nil || !info.IsDir() {
			continue
		}
		states, ok := projectStates(filepath.Join(st.real, part))
		complete = complete && ok
		for rel, s := range states {
			all[filepath.Join(part, rel)] = s
		}
	}
	return all, complete
}

// realStatesOnly is realStates without its completeness.
func (st *stagedWorkspace) realStatesOnly() map[string]stagedState {
	states, _ := st.realStates()
	return states
}

// execRoot is where sandbox_exec runs in the copy: its root, or for a partial
// copy the project folder most recently reached.
func (st *stagedWorkspace) execRoot() string {
	if st.scope == nil {
		return st.root
	}
	return filepath.Join(st.root, st.scope.last)
}

// ---------------------------------------------------------------------------
// The turn's side.
// ---------------------------------------------------------------------------

// measureCopy decides the turn's working copy before it is told anything:
// the whole project when it fits; when it is too large, a copy of the
// projects inside it the work reaches (scopedBy says why); none otherwise.
func (p *proposalSink) measureCopy() {
	from, err := measuredSource(p.stageFrom)
	if errors.Is(err, errStageTooLarge) {
		p.scopedBy = err
		return
	}
	p.stageFrom, p.stageErr = from, err
}

// copiesProjects reports whether the turn has a working copy, whole or of the
// projects it reaches: what machineReach may say of where commands run.
func (p *proposalSink) copiesProjects() bool { return p != nil && p.stageFrom != "" }

// execCopy is the copy sandbox_exec runs in: nil when the turn has none, or
// when a partial copy has reached no project yet -- the command then runs in
// the real folder, as on a turn with no copy, and its prompt says so.
func (p *proposalSink) execCopy() *stagedWorkspace {
	st, _ := p.workingCopy()
	if st == nil || (st.scope != nil && st.scope.last == "") {
		return nil
	}
	return st
}

// commandInCopy reports whether run_command runs this call in the copy.
func (p *proposalSink) commandInCopy(args runCommandArgs) bool {
	st, _ := p.workingCopy()
	return st.takesCommand(args.Cwd, args.Command)
}

// scopedCopyDirective is what a turn with a partial working copy is told, in
// place of workingCopyDirective.
func scopedCopyDirective(why error) string {
	what := "The folder Mochiii was started in is too large to copy whole"
	var size stageSizeError
	if errors.As(why, &size) {
		what += " (" + size.crossed() + ")"
		if size.isHome() {
			what = "The folder Mochiii was started in is the user's HOME FOLDER, too large to copy whole"
		}
	}
	return "YOUR EDITS TAKE EFFECT IN A WORKING COPY OF THE PROJECT YOU WORK ON. " + what + ", so it is not copied: " +
		"the first time you edit a file in a project inside it -- the nearest folder above the file that holds " +
		"package.json, .git, go.mod, pyproject.toml or the like -- or run a command there (run_command's cwd, or a " +
		"leading cd), that project folder alone is copied, privately, for this turn. In it, propose_edit applies each " +
		"edit at once to the copy: read_file shows your changes and run_command and sandbox_exec build and test them, " +
		"while the user's real files stay untouched until they review all of your changes when you finish. \"The " +
		"project\" and \"the working copy\" in these instructions mean those project folders. An edit to a file in no " +
		"project folder is copied alone; a project too large to copy gets proposals to its real files instead. " +
		"Reads, grep and find_files outside the copied projects see the real files; inside one (give its path) they " +
		"see your edits. Do not list or read the whole folder: search for what the user asked about. " + testYourChanges
}
