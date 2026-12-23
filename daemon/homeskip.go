package main

import (
	"os"
	"path/filepath"
	"strings"
)

// A SEARCH FROM THE HOME FOLDER LOOKS AT THE USER'S FILES, NOT EVERY APP'S
// (owner, 2026-12-22: "when the mochiii is opened even in home, the agent be
// able to manage ... it can search when it is needed").
//
// A friend's Windows home folder held 448,130 files: AppData, caches, SDKs.
// grep and find_files stop after a bounded number of files, and walked in
// name order they spent that bound in AppData and hidden folders before
// reaching the React app the user was asking about. So a walk that passes
// through the home folder leaves out what holds applications' data rather
// than the user's own work: the hidden folders directly in it (.cache,
// .npm, .vscode ...) and the few named ones each system keeps there.
//
// Only when the walk PASSES THROUGH: a search started inside one of these
// (path ".config/nvim") searches it, and a file directly in the home folder
// (.bashrc) is still found. What was left out is said, so the model can ask
// for it by path.

// homeAppDirs are folders directly in a home folder that hold applications'
// data, by the name each system gives them.
var homeAppDirs = map[string]bool{
	"AppData": true, "Application Data": true, "Local Settings": true, // Windows
	"Library": true, // macOS
	"snap":    true, // Linux
	// Toolchains and their caches, installed per user.
	"scoop": true, "anaconda3": true, "miniconda3": true, "miniforge3": true,
}

// appDataSkipper decides, for one walk, which folders are applications' data.
// Its zero value skips nothing.
type appDataSkipper struct {
	home string // the home folder relative to the walk's root, "" when the root does not hold it
}

// newAppDataSkipper is the skipper for a walk of root: it skips only when
// root is the home folder or holds it.
func newAppDataSkipper(root string) appDataSkipper {
	home, err := os.UserHomeDir()
	if err != nil || root == "" {
		return appDataSkipper{}
	}
	return appDataSkipperFor(root, home)
}

// appDataSkipperFor is newAppDataSkipper with the home folder given.
func appDataSkipperFor(root, home string) appDataSkipper {
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	rel, err := filepath.Rel(root, home)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return appDataSkipper{}
	}
	return appDataSkipper{home: rel}
}

// skips reports whether the folder at rel (relative to the walk's root) holds
// applications' data.
func (a appDataSkipper) skips(rel string) bool {
	if a.home == "" {
		return false
	}
	rel = filepath.Clean(rel)
	parent, name := filepath.Dir(rel), filepath.Base(rel)
	if parent == a.home {
		return strings.HasPrefix(name, ".") || homeAppDirs[name]
	}
	// Go's module and build caches live under ~/go/pkg.
	return rel == filepath.Join(a.home, "go", "pkg")
}

// appDataNote follows a search that left applications' data out.
const appDataNote = "(Applications' data in the home folder -- its hidden folders, AppData, Library -- was not " +
	"searched: give one as the path to search it.)"

// active reports whether this walk passes through the home folder at all.
func (a appDataSkipper) active() bool { return a.home != "" }
