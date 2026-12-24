package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"mochiii/editapply"
	"mochiii/protocol"
)

// A SWARM'S COPIES: ONE BASE, AND A COPY OF IT FOR EACH WORKER
// (docs/SWARM_DESIGN.md, "Fork").
//
// A swarm takes one snapshot of the project, the base: an ordinary working
// copy (newStagedWorkspace) that nothing ever edits. Each worker gets a copy
// of the base, not of the project, for two reasons:
//
//   - every worker starts from the same files, even while the person keeps
//     editing the project. A worker copied from the project a minute after
//     another would start from a different tree;
//   - the join merges each worker's changes against one common ancestor, and
//     the base is that ancestor.
//
// What the base recorded about the real project comes along into each copy's
// manifest. So a copy's netChanges still knows a file the person changed after
// the base was taken, and does not offer a version that would undo theirs.
//
// ANY COPY CAN BE FORKED, not only a base: a unit that depends on others forks
// the integration copy, which holds their merged work. So a fork takes every
// file of its source, new ones included, and its source's record of which
// files an edit, a command or a script changed (touched, byCommand, byScript):
// a fork's netChanges offers what its source's would, and what the fork adds.
// NOT its order, applied edits, checkpoints or backups: those are the record
// of the agent working in a copy, and a worker's checkpoints and "your edited
// files" are its own -- carried over, a checkpoint would hold files the worker
// does not own, and restoring it would try to edit them.

// forkMarginBytes is the free disk a fork always leaves.
var forkMarginBytes int64 = 1 << 30

// diskFree is how many bytes of dir's file system an ordinary user may still
// fill; ok is false where that cannot be told (diskfree_*.go). A var so a test
// can fill the disk.
var diskFree = availableBytes

// errForkNoDisk is why a worker's copy was not made.
var errForkNoDisk = errors.New("not enough free disk for another copy of the project")

// forkFrom makes a copy of base for one worker. It refuses, before writing
// anything, when the copy would leave less than forkMarginBytes free.
//
// base must hold still while it is forked: nothing may edit it, merge into it
// or run in it until forkFrom returns. A base never changes; the supervisor
// holds the integration copy still while a unit forks it.
func forkFrom(base *stagedWorkspace) (*stagedWorkspace, error) {
	var size int64
	for _, f := range base.manifest {
		size += f.stageSize
	}
	parent := filepath.Dir(base.root)
	if free, ok := diskFree(parent); ok && free < size+forkMarginBytes {
		return nil, fmt.Errorf("%w: it takes %s, and %s is free", errForkNoDisk, humanBytes(size), humanBytes(free))
	}
	// Named as every copy of this project is, so a daemon that dies mid-swarm
	// leaves nothing sweepStaleStages does not remove.
	dir, err := os.MkdirTemp(parent, protocol.WorkspaceTag(base.real)+"-")
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	st := &stagedWorkspace{real: base.real, root: root,
		manifest: make(map[string]stagedFile, len(base.manifest)), touched: maps.Clone(base.touched),
		byCommand: maps.Clone(base.byCommand), byScript: maps.Clone(base.byScript),
		scope: base.scope.clone()} // a partial copy's fork is as partial (stagescope.go)
	if st.touched == nil {
		st.touched = map[string]bool{}
	}
	if err := st.copyOf(base); err != nil {
		st.close()
		return nil, err
	}
	return st, nil
}

// copyOf fills st with base's files: every one, its folders, and its links as
// they are written (a linked dependency folder still points into the real
// project). A file base's manifest records keeps what base knew of the real
// one; a file base made has no entry, as in base. Unlike copyFrom, a file that
// cannot be copied fails the fork: base is this daemon's own copy, so that is
// a full disk or worse, and a worker without a file every other worker has
// would not be working on the same tree.
func (st *stagedWorkspace) copyOf(base *stagedWorkspace) error {
	return filepath.WalkDir(base.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == base.root {
			return nil
		}
		rel, err := filepath.Rel(base.root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(st.root, rel)
		switch {
		case d.IsDir():
			if editapply.IsProtectedDirName(d.Name()) {
				return fs.SkipDir // a backup session, should base ever have one
			}
			return os.MkdirAll(target, 0o700)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case !d.Type().IsRegular():
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := copyRegularFile(path, target, info.Mode().Perm()); err != nil {
			return err
		}
		was, known := base.manifest[rel]
		if !known {
			return nil // a file base made: new in the project, as it is in base
		}
		copied, err := os.Stat(target)
		if err != nil {
			return err
		}
		entry := stagedFile{realSize: was.realSize, realMod: was.realMod,
			stageSize: copied.Size(), stageMod: copied.ModTime()}
		// A FILE ITS SOURCE CHANGED STAYS CHANGED. netChanges skips a file whose
		// copy still has the size and time it was copied with; this one was
		// copied already changed (by a command in the source: gofmt, a
		// generator), so it must be compared with the project, never skipped.
		if info.Size() != was.stageSize || !info.ModTime().Equal(was.stageMod) {
			entry.stageSize = -1
		}
		st.manifest[rel] = entry
		return nil
	})
}
