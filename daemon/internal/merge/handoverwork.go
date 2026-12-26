package merge

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/stateroot"
)

// This file is the WORK DIRECTORY of a handover check (handovergate.go), and
// the sweep of the ones a daemon killed in a check left behind.
//
// EACH CHECK MAKES ITS OWN, never one an earlier check used: a build of a
// daemon that was killed in a check may still be writing into that check's.
//
// A KERNEL LOCK BESIDE THE DIRECTORY SAYS ITS CHECK GOES ON. It is taken before
// the directory is made and dropped by the kernel at its daemon's death,
// however that came, so a sweep takes the directories of dead checks alone.
// Two daemons can run a check of one key at once: a deploy lead's
// workspace that moves to a successor has its remediation taken up there while
// the outgoing daemon may still be in its check.

// A lock's empty file outlives a daemon killed between taking the lock and
// making the directory. No sweep takes a lock file alone: it may be one a check
// has made and not locked yet.

// The endings of a work directory's name and of its lock's. The directory's was
// .d in builds that took no lock (before 2026-12-24), so no sweep here takes
// one from such a build's check.
const (
	handoverWorkExt = ".work"
	handoverLockExt = ".lock"
)

// handoverWork is the work directory of one check going on.
type handoverWork struct {
	dir  string
	lock *recordlock.Record
}

// handoverWorkPath is the work directory called NAME of a check of KEY, beside
// the checks' logs. A NAME of "*" matches every one.
func handoverWorkPath(stateDir, key, name string) string {
	return filepath.Join(LogsDir(stateDir), key+"-handover-"+name+handoverWorkExt)
}

// handoverWorkLock is the lock file of the work directory DIR.
func handoverWorkLock(dir string) string {
	return strings.TrimSuffix(dir, handoverWorkExt) + handoverLockExt
}

// newHandoverWork makes the work directory of a check of KEY that starts now.
// The caller removes it once the check ended.
func newHandoverWork(stateDir, key string) (*handoverWork, error) {
	dir := handoverWorkPath(stateDir, key, rand.Text())
	if err := stateroot.MkdirBelow(stateDir, LogsDir(stateDir), 0o755); err != nil {
		return nil, fmt.Errorf("lock its work directory: make the checks' directory: %w", err)
	}
	lock, held, err := recordlock.HoldIn(handoverWorkLock(dir))
	if err != nil {
		return nil, fmt.Errorf("lock its work directory: %w", err)
	}
	if !held {
		return nil, fmt.Errorf("lock its work directory: %s, a name just made up, is held already", handoverWorkLock(dir))
	}
	work := &handoverWork{dir: dir, lock: lock}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, errors.Join(fmt.Errorf("make its work directory: %w", err), work.remove())
	}
	return work, nil
}

// remove removes the lock's file and the directory, then lets the lock go. Its
// check ended, so a sweep that locks a new file meanwhile removes the same
// directory, and the file may be gone already. THE FILE GOES FIRST: a daemon
// killed between the two leaves the directory, which a sweep finds.
func (w *handoverWork) remove() error {
	unlock := os.Remove(w.lock.Path())
	if errors.Is(unlock, os.ErrNotExist) {
		unlock = nil
	}
	return errors.Join(unlock, os.RemoveAll(w.dir), w.lock.Release())
}

// sweepHandoverWork removes, recording through LOG, every work directory a
// check of KEY left when its daemon died in it. One whose check goes on in
// another daemon is left to it. One that will not go is recorded and left: no
// later check uses it.
func (o *orchestrator) sweepHandoverWork(log dlog.Logger, key string) {
	pattern := handoverWorkPath(o.deps.StateDir, key, "*")
	left, err := filepath.Glob(pattern)
	if err != nil {
		log.Error(opHandoverCheck, "could not list the work directories of dead handover checks", dlog.Context{"key": key, "pattern": pattern, "error": err.Error()})
		return
	}
	for _, dir := range left {
		sweepOneHandoverWork(log, key, dir)
	}
}

// sweepOneHandoverWork is sweepHandoverWork for the one directory DIR, listed
// a moment ago.
func sweepOneHandoverWork(log dlog.Logger, key, dir string) {
	fields := dlog.Context{"key": key, "work_dir": dir}
	lock, held, err := recordlock.HoldIn(handoverWorkLock(dir))
	if err != nil {
		log.Error(opHandoverCheck, "could not tell whether a handover check still uses its work directory", withField(fields, "error", err.Error()))
		return
	}
	if !held {
		log.Info(opHandoverCheck, "left the work directory of a handover check that goes on in another daemon", fields)
		return
	}
	// ITS CHECK MAY HAVE ENDED SINCE IT WAS LISTED and removed it itself: only
	// the lock file made just now is left to remove.
	_, gone := os.Lstat(dir)
	if err := (&handoverWork{dir: dir, lock: lock}).remove(); err != nil {
		log.Error(opHandoverCheck, "could not remove the work directory of a dead handover check", withField(fields, "error", err.Error()))
		return
	}
	if errors.Is(gone, os.ErrNotExist) {
		log.Debug(opHandoverCheck, "a handover check removed its work directory before the sweep reached it", fields)
		return
	}
	log.Info(opHandoverCheck, "removed the work directory of a handover check that no longer runs", fields)
}
