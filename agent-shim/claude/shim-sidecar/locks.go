package main

// locks.go — A SESSION'S START AND END ARE EVENTS.
//
// Which workspaces are active is read off their locks (active.go). Until
// 2026-12-24 every lock was asked about once a second, because the kernel said
// nothing of either edge: 285 questions a second, 0.0025 cores with nobody
// writing. Now each edge is a change to the lock file, which the kernel reports
// like any other (watches.go):
//
//   - THE END is the flock let go. macOS reports it however the holder let go
//     (NOTE_FUNLOCK), and linux as the holder's close of the file.
//   - THE START raises nothing by itself, so shim-lock sets the file's times once
//     it holds the lock and before its session does anything at all.
//
// AN EVENT IS A REASON TO ASK, NEVER THE ANSWER. Whatever is reported of a lock
// file, the kernel is asked about that one lock (internal/livelock). So an event
// that is late, doubled or somebody else's, as when the daemon probes a lock by
// taking it, costs one question and changes nothing that is not so.
//
// A LOCK IS WATCHED BEFORE THE ANSWER THAT STANDS. A workspace met for the first
// time is asked about at once, so its files are read on this turn, and again once
// its lock file is watched: a claim made between the two is found by the second
// question. A lock file that does not exist is reported by its directory.
//
// A LOCK THAT AN EVENT NAMED AND THAT WAS STILL HELD IS DOUBTED, and asked about
// once more a second later. Linux reports the close JUST BEFORE the lock is free
// (kernelevent), so the question can come too early, and nothing further would
// ever be reported.
//
// THE RESCAN STILL ASKS EVERY LOCK, and tells on the events: an answer that
// changed with nothing reported is stated like a file's (stateMissed). A session
// begun by a shim-lock from before 2026-12-24 is found that way.

import (
	"sort"

	"zettel/shim-claude-sidecar/internal/livelock"
	"zettel/shim-claude-sidecar/internal/logging"
)

// workspaceLock is one workspace's lock file, and what was last learned of it.
type workspaceLock struct {
	// key is the workspace's.
	key string
	// held is the last answer; "could not tell" is held.
	held bool
	// answered says held is the kernel's own answer.
	answered bool
	// ask says the lock is to be asked about, and named that the kernel reported
	// its file since it was last asked about.
	ask   bool
	named bool
	// doubted says it was still held when it was asked about for being named.
	doubted bool
}

// noteLock has one workspace lock asked about on this turn or the next, and
// answers whether path is one. named says the kernel reported it.
func (s *sidecar) noteLock(path string, named bool) bool {
	lock := s.locks[path]
	if lock == nil {
		return false
	}
	lock.ask, lock.named = true, lock.named || named
	s.activeMoved = true
	return true
}

// askEveryLock has the next refresh of the active set ask about every lock.
func (s *sidecar) askEveryLock() {
	for _, lock := range s.locks {
		lock.ask = true
	}
}

// askDoubtfulLocks has every lock asked about whose last answer may not stand:
// one that could not be asked about, and a doubted one.
func (s *sidecar) askDoubtfulLocks() {
	for path, lock := range s.locks {
		if s.lockIsDoubtful(path, lock) {
			s.noteLock(path, false)
		}
	}
}

// doubtsALock says whether there is such a lock.
func (s *sidecar) doubtsALock() bool {
	for path, lock := range s.locks {
		if s.lockIsDoubtful(path, lock) {
			return true
		}
	}
	return false
}

func (s *sidecar) lockIsDoubtful(path string, lock *workspaceLock) bool {
	_, failed := s.lockFailures[path]
	return lock.doubted || failed
}

// probeActive answers every conversation whose workspace lock a live shim
// holds, mapped to its workspace key. The locks noted since the last time are
// asked about, and any never asked about yet; the others stand as they last
// answered. rescanning says every lock is asked about, so a change of one is
// checked against what the kernel reported.
func (s *sidecar) probeActive(rescanning bool) map[string]string {
	workspaces := s.identity.Workspaces()
	s.keepLocks(workspaces)
	var asked []string
	for path, lock := range s.locks {
		if lock.ask {
			asked = append(asked, path)
		}
	}
	if len(asked) > 0 {
		sort.Strings(asked)
		s.askLocks(asked, rescanning)
	}
	next := make(map[string]string, len(s.locks))
	for _, lock := range s.locks {
		if lock.held {
			next[workspaces[lock.key]] = lock.key
		}
	}
	return next
}

// keepLocks makes the known locks those of workspaces, by key. A new one is to
// be asked about, and one that is gone takes its stated failure with it.
func (s *sidecar) keepLocks(workspaces map[string]string) {
	for path, lock := range s.locks {
		if _, still := workspaces[lock.key]; !still {
			delete(s.locks, path)
			delete(s.lockFailures, path)
		}
	}
	for key := range workspaces {
		path := livelock.Path(s.options.LockDir, key)
		if s.locks[path] == nil {
			s.locks[path] = &workspaceLock{key: key, ask: true}
		}
	}
}

// askLocks asks the kernel about the named locks and keeps what it says.
func (s *sidecar) askLocks(paths []string, rescanning bool) {
	held, errs := s.lockHeld(paths)
	for _, path := range paths {
		lock := s.locks[path]
		before := *lock
		*lock = workspaceLock{key: before.key}
		if err := errs[path]; err != nil {
			// COULD NOT TELL IS NEVER READ AS FREE. Watching a conversation whose
			// shim may be gone costs a few watches; not watching one whose shim is
			// alive would leave its answer unread.
			lock.held = true
			s.stateLockFailure(path, lock.key, err)
			continue
		}
		lock.held, lock.answered = held[path], true
		if _, failed := s.lockFailures[path]; failed {
			delete(s.lockFailures, path)
			s.log.With(logging.Context{Operation: "workspace-lock-probe", Path: path}).Log(
				"workspace {key}'s lock answers again (held={held_entry})", logging.Values{"key": lock.key, "held_entry": lock.held})
		}
		stood := before.answered && before.held == lock.held
		lock.doubted = before.named && lock.held && (stood || !before.answered)
		if stood || !before.answered {
			continue
		}
		s.log.With(logging.Context{Operation: "workspace-lock-probe", Path: path}).LogVerbose(
			"workspace {key}'s lock changed hands (held={held_entry}, reported={reported})", logging.Values{"key": lock.key, "held_entry": lock.held, "reported": before.named})
		if rescanning && !before.named && !before.doubted && s.paths.reports(path) {
			s.missed[path] = s.now()
		}
	}
}

// stateLockFailure states a lock that could not be probed once per path per
// distinct error; a repeat is verbose.
func (s *sidecar) stateLockFailure(path, key string, err error) {
	detail := err.Error()
	bound := s.log.With(logging.Context{Operation: "workspace-lock-probe", Path: path, Level: "warn"})
	if !newFailure(s.lockFailures, path, detail) {
		bound.With(logging.Context{Level: "debug"}).LogVerbose("workspace {key}'s lock still cannot be probed; it is still treated as held: {cause}", logging.Values{"key": key, "cause": err.Error()})
		return
	}
	bound.Log("workspace {key}'s lock cannot be probed, so its conversation is treated as ACTIVE and its files stay watched: {cause}", logging.Values{"key": key, "cause": err.Error()})
}
