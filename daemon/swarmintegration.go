package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"mochiii/editapply"
)

// THE INTEGRATION COPY (S4; the rolling join of S5 builds on it).
//
// One copy of the project, made when the swarm starts. Every writer's copy is
// forked from it (stagefork.go), so a unit sees the merged work of the units
// it depends on; each writer whose unit passes is merged back into it as it
// ends; and at the end it is the turn's working copy, so the person reviews
// the swarm's work as one diff (swarmturn.go).
//
//   - Two methods, fork and merge, are the contract with S5: it replaces
//     merge's body with the three-way merge, the checks after each merge and
//     the integrator, and keeps both signatures.
//   - merge here takes a passing writer's own files and nothing else. Units
//     never own the same file (validateUnits), so for owned files that is the
//     merge, exactly; what a writer's commands changed elsewhere stays in its
//     copy (swarmisolation.go).
//   - It is held still while it is forked or merged into: one lock.
//   - After every merge the files merges changed are saved beside the swarm's
//     ledger, so a resumed swarm starts from the units already done.

// swarmIntegration is a swarm's integration copy.
type swarmIntegration struct {
	mu sync.Mutex
	st *stagedWorkspace
	// dir is where the merged files are saved (swarms/<tag>/<id>/integration);
	// "" keeps nothing.
	dir string
	// merged is every file a merge wrote, and removed every one it deleted:
	// what is saved, and what a resume puts back.
	merged  map[string]bool
	removed map[string]bool
	// gen counts the merges' writes to the copy, each counted before it is
	// made: a goal check of the merged work read at one gen still holds at the
	// same gen (goalcheck.go). A merge that changes no file leaves it be.
	gen uint64
	// checker runs one check in a copy (swarmjoin.go joinChecker); nil runs
	// none. done is every unit merged so far, whose checks it may run again.
	checker func(ctx context.Context, st *stagedWorkspace, command string) (passed bool, output string, err error)
	done    []swarmUnit
}

// errIntegrationClosed is a fork or merge after the swarm ended.
var errIntegrationClosed = errors.New("the swarm's integration copy is closed")

// newSwarmIntegration makes the integration copy of realRoot, with what was
// saved in dir put back (a resumed swarm).
func newSwarmIntegration(realRoot, dir string) (*swarmIntegration, error) {
	st, err := newStagedWorkspace(realRoot)
	if err != nil {
		return nil, err
	}
	g := &swarmIntegration{st: st, dir: dir, merged: map[string]bool{}, removed: map[string]bool{}}
	if err := g.restoreSaved(); err != nil {
		st.close()
		return nil, fmt.Errorf("putting back the units already merged: %w", err)
	}
	return g, nil
}

// fork makes a writer's copy, and keeps what the integration copy held of the
// files owns names: the ancestor S5's three-way merge needs (a file absent
// from it is one the writer adds).
func (g *swarmIntegration) fork(owns []string) (*stagedWorkspace, map[string][]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.st == nil {
		return nil, nil, errIntegrationClosed
	}
	o := ownedSet(owns)
	ancestor, err := ownedFiles(g.st, o)
	if err != nil {
		return nil, nil, err
	}
	w, err := forkFrom(g.st)
	if err != nil {
		return nil, nil, err
	}
	return w, ancestor, nil
}

// merge takes the passing writer's work on u's files into the integration
// copy, three ways (swarmjoin.go merge3): ancestor is what the integration
// copy held of them when the writer's copy was forked. A conflict is merged
// with its markers and returned as *swarmMergeConflict; otherwise the checks
// that the merge may have broken run in a copy of the result, and the first
// that fails is returned as *swarmMergeCheckFailed. Either way the unit's
// work is in: an integrator resolves what it broke.
func (g *swarmIntegration) merge(ctx context.Context, w *stagedWorkspace, u swarmUnit, ancestor map[string][]byte) error {
	g.mu.Lock()
	locked := true
	defer func() {
		if locked {
			g.mu.Unlock()
		}
	}()
	if g.st == nil {
		return errIntegrationClosed
	}
	o := ownedSet(u.Owns)
	theirs, err := ownedFiles(w, o)
	if err != nil {
		return err
	}
	ours, err := ownedFiles(g.st, o)
	if err != nil {
		return err
	}
	files := map[string]bool{}
	for rel := range theirs {
		files[rel] = true
	}
	for rel := range ancestor {
		files[rel] = true
	}
	var changed, conflicts []string
	for _, rel := range sortedOwnedKeys(files) {
		t, inT := theirs[rel]
		b, inB := ancestor[rel]
		c, inC := ours[rel]
		switch {
		case inT && inC:
			out, conflict := merge3(b, c, t, u.ID) // b is nil for a file both added: merged from nothing
			switch {
			case conflict:
				conflicts = append(conflicts, filepath.ToSlash(rel))
			case u.Integrator && hasConflictMarkers(out):
				conflicts = append(conflicts, filepath.ToSlash(rel)+" (an integrator left conflict markers)")
			}
			if bytes.Equal(out, c) {
				continue
			}
			t = out
		case inT && inB: // the integration copy removed it since the fork
			if bytes.Equal(t, b) {
				continue // the writer did not change it: it stays removed
			}
			conflicts = append(conflicts, filepath.ToSlash(rel)+" (removed in the integration copy, changed by the unit)")
		case !inT && inC: // the writer removed it
			if !inB || !bytes.Equal(c, b) {
				conflicts = append(conflicts, filepath.ToSlash(rel)+" (removed by the unit, changed in the integration copy)")
				continue
			}
			g.gen++ // before the write: one that fails halfway has changed the copy too
			if err := g.st.removeCopyFile(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("merging the removal of %s: %w", filepath.ToSlash(rel), err)
			}
			g.removed[rel], g.merged[rel] = true, false
			changed = append(changed, rel)
			continue
		case !inT:
			continue // removed on both sides
		}
		perm := os.FileMode(0o644)
		if info, err := os.Stat(filepath.Join(w.root, rel)); err == nil {
			perm = info.Mode().Perm()
		}
		g.gen++
		if err := writeIntegrationFile(g.st, rel, t, perm); err != nil {
			return fmt.Errorf("merging %s: %w", filepath.ToSlash(rel), err)
		}
		g.merged[rel], g.removed[rel] = true, false
		changed = append(changed, rel)
	}
	for _, rel := range changed {
		g.st.markTouched(rel)
	}
	if err := g.saveMergedLocked(); err != nil {
		return err
	}
	g.done = append(g.done, u)
	if len(conflicts) > 0 {
		return &swarmMergeConflict{Unit: u.ID, Files: conflicts}
	}
	checks := checksAfter(u, g.done)
	if g.checker == nil || len(checks) == 0 {
		return nil
	}
	// THE CHECKS RUN IN A COPY of the merged state, so what they write (a build,
	// a cache) never reaches the integration copy, and the next writer can fork
	// it meanwhile.
	c, err := forkFrom(g.st)
	if err != nil {
		return fmt.Errorf("a copy to check the merge in could not be made: %w", err)
	}
	locked = false
	g.mu.Unlock()
	defer c.close()
	for _, check := range checks {
		passed, out, err := g.checker(ctx, c, check)
		if err != nil {
			return fmt.Errorf("checking the merge with `%s`: %w", check, err)
		}
		if !passed {
			return &swarmMergeCheckFailed{Unit: u.ID, Check: check, Output: out}
		}
	}
	return nil
}

// handOver gives the integration copy to the caller, who closes it: the
// turn's working copy, reviewed as one diff. nil once handed over or closed.
func (g *swarmIntegration) handOver() *stagedWorkspace {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.st
	g.st = nil
	return st
}

// closeCopy removes the integration copy, unless it was handed over.
func (g *swarmIntegration) closeCopy() {
	if st := g.handOver(); st != nil {
		st.close()
	}
}

// markTouched records rel as changed in the copy, as an edit tool's change
// is, so netChanges offers it.
func (st *stagedWorkspace) markTouched(rel string) {
	if st.touched == nil {
		st.touched = map[string]bool{}
	}
	if !st.touched[rel] {
		st.touched[rel] = true
		st.order = append(st.order, rel)
	}
}

// ownedSet is the ownership of a unit's files, with no worker named: a set
// for merging, never for a refusal. A unit that owns nothing owns no file.
func ownedSet(owns []string) *ownership {
	o, err := newOwnership("", owns)
	if err != nil {
		return &ownership{}
	}
	return o
}

// ownedFiles is every regular file of st that o covers, with its bytes.
func ownedFiles(st *stagedWorkspace, o *ownership) (map[string][]byte, error) {
	out := map[string][]byte{}
	if len(o.entries) == 0 {
		return out, nil
	}
	err := filepath.WalkDir(st.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == st.root {
			return nil //nolint:nilerr // a file that vanished mid-walk is not one to merge
		}
		if d.IsDir() {
			if editapply.IsProtectedDirName(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(st.root, p)
		if err != nil || !o.covers(rel) {
			return nil //nolint:nilerr
		}
		data, err := readMergeFile(p)
		if err != nil {
			return err
		}
		out[rel] = data
		return nil
	})
	return out, err
}

// writeIntegrationFile writes rel in st, making its folders.
func writeIntegrationFile(st *stagedWorkspace, rel string, data []byte, perm os.FileMode) error {
	root, err := os.OpenRoot(st.root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return root.WriteFile(rel, data, perm)
}

// swarmMergeMaxBytes bounds one file a merge reads: what it may allocate is
// decided here, not by the file.
const swarmMergeMaxBytes = 64 << 20

// readMergeFile reads a file a merge takes, refusing one past the bound.
func readMergeFile(path string) ([]byte, error) {
	data, size, err := readBoundedFile(path, swarmMergeMaxBytes)
	if err != nil {
		return nil, err
	}
	if size > swarmMergeMaxBytes {
		return nil, fmt.Errorf("%s is %s, more than a swarm merges (%s)", filepath.Base(path), humanBytes(size),
			humanBytes(swarmMergeMaxBytes))
	}
	return data, nil
}

func sortedOwnedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// What is saved: the merged files under files/, and integration.json naming
// them and the removed ones. The JSON is written last, so a save cut short
// leaves the last whole one.
const (
	swarmIntegrationRecord = "integration.json"
	swarmIntegrationFiles  = "files"
)

type swarmIntegrationSaved struct {
	Merged  []string `json:"merged,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// saveMergedLocked writes what merges changed. Called with g.mu held.
func (g *swarmIntegration) saveMergedLocked() error {
	if g.dir == "" {
		return nil
	}
	files := filepath.Join(g.dir, swarmIntegrationFiles)
	if err := os.MkdirAll(files, 0o700); err != nil {
		return err
	}
	var rec swarmIntegrationSaved
	for _, rel := range sortedOwnedKeys(g.merged) {
		if !g.merged[rel] {
			continue
		}
		data, err := readMergeFile(filepath.Join(g.st.root, rel))
		if err != nil {
			return err
		}
		target := filepath.Join(files, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			return err
		}
		rec.Merged = append(rec.Merged, filepath.ToSlash(rel))
	}
	for _, rel := range sortedOwnedKeys(g.removed) {
		if g.removed[rel] {
			rec.Removed = append(rec.Removed, filepath.ToSlash(rel))
		}
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeTaskFile(g.dir, swarmIntegrationRecord, data)
}

// restoreSaved puts back what a saved integration copy held. Nothing saved is
// nothing to do.
func (g *swarmIntegration) restoreSaved() error {
	if g.dir == "" {
		return nil
	}
	data, err := readMergeFile(filepath.Join(g.dir, swarmIntegrationRecord))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var rec swarmIntegrationSaved
	if err := json.Unmarshal(data, &rec); err != nil {
		return err
	}
	for _, slash := range rec.Merged {
		rel, ok := savedRel(slash)
		if !ok {
			return fmt.Errorf("%q is not a file of the project", slash)
		}
		saved, err := readMergeFile(filepath.Join(g.dir, swarmIntegrationFiles, rel))
		if err != nil {
			return err
		}
		if err := writeIntegrationFile(g.st, rel, saved, 0o644); err != nil {
			return err
		}
		g.merged[rel] = true
		g.st.markTouched(rel)
	}
	for _, slash := range rec.Removed {
		rel, ok := savedRel(slash)
		if !ok {
			return fmt.Errorf("%q is not a file of the project", slash)
		}
		if err := g.st.removeCopyFile(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		g.removed[rel] = true
		g.st.markTouched(rel)
	}
	return nil
}

// savedRel is a saved name as a path inside the project, refused when it is
// not one: the record is a file on disk, and a file can be edited.
func savedRel(slash string) (string, bool) {
	clean := cleanOwned(slash)
	if clean == "" {
		return "", false
	}
	return filepath.FromSlash(clean), true
}
