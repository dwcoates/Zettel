package main

// watches.go — WHAT THE KERNEL IS ASKED TO REPORT, AND WHAT IT COULD NOT BE.
//
// The loop (loop.go) reads a file because the kernel said it changed. This is
// the set of paths it asked about, over a kernelevent.PathSet, and it carries
// the one promise the loop is built on: EVERY PATH THE LOOP WANTS IS EITHER
// REPORTED BY THE KERNEL OR LOOKED AT ONCE A SECOND. A path the kernel would
// not watch, as on a host out of descriptors, is kept as refused, and every look
// (retry) asks again and answers it to be read whatever became of the asking.
//
// A PATH THAT IS NOT THERE IS REPORTED BY ITS DIRECTORY. What makes it is an
// entry made in that directory, so while the kernel reports the directory the
// path needs no look: it is asked for again when the directory changes (find).
// Paths are registered in name order, so a directory is reported before what it
// holds is found to be missing.
//
// A REFUSAL ENDS NOTHING AND IS SAID ONCE. The host does run out: on 2026-12-23
// every open on it failed for ten seconds. A watch already held costs no open,
// so its reports go on through that, and a refused one is an ERROR the first
// time, verbose while it lasts, and INFO when it is over. A path that does not
// exist is no refusal at all: the file it names has ended or has not begun, and
// whoever reads it says which.

import (
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"sync/atomic"

	"zettel/logging/kernelevent"
	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/logging"
)

// pathWatch is the kernel's side of the set: kernelevent.PathSet in production,
// whose contract these methods are, and a stand-in a test hands changes to.
type pathWatch interface {
	Add(path string) error
	Pause(path string) error
	Remove(path string)
	Ready() <-chan struct{}
	Take() (map[string]error, error)
	Close()
}

var _ pathWatch = (*kernelevent.PathSet)(nil)

// openPathWatch makes the kernel's path set.
func openPathWatch() (pathWatch, error) {
	set, err := kernelevent.NewPathSet()
	if err != nil {
		return nil, err
	}
	return set, nil
}

// errNoPathWatch is every path's refusal while there is no kernel set at all.
var errNoPathWatch = errors.New("the kernel watch could not be opened")

// pathState is one wanted path.
type pathState struct {
	// refusal is why the kernel does not watch it, nil while it does.
	refusal error
	// stated says the refusal is on record.
	stated bool
	// paused says its reports are stopped until resume.
	paused bool
}

// absent says the path was not there to be watched.
func (s *pathState) absent() bool { return disk.Gone(s.refusal) }

// pathWatches is the paths the loop wants reported.
type pathWatches struct {
	open func() (pathWatch, error)
	// set is nil before the first path is wanted, and while the kernel refuses
	// one or the last one failed.
	set   pathWatch
	paths map[string]*pathState
	// failed says the set's own failure is on record.
	failed bool
	log    *logging.Bound
	// held is how many paths the kernel watches, for the gauge, which another
	// goroutine reads.
	held atomic.Int64
}

func newPathWatches(open func() (pathWatch, error), log *logging.Bound) *pathWatches {
	return &pathWatches{open: open, paths: map[string]*pathState{}, log: log}
}

// keep makes want the wanted paths, and answers the ones that were not wanted
// before, and any found to be there meanwhile (find). Each was registered before
// it is answered, so a look at it now misses nothing.
func (p *pathWatches) keep(want map[string]bool) (added []string) {
	defer p.count()
	for path := range p.paths {
		if !want[path] {
			delete(p.paths, path)
			if p.set != nil {
				p.set.Remove(path)
			}
		}
	}
	for path := range want {
		if p.paths[path] == nil {
			added = append(added, path)
		}
	}
	if len(added) == 0 {
		return nil
	}
	sort.Strings(added)
	p.reopen()
	for _, path := range added {
		p.paths[path] = &pathState{}
		p.add(path)
	}
	return append(added, p.find(added)...)
}

// find asks the kernel again about every wanted path that was not there and
// whose directory is one of dirs, which were just reported or just registered.
// It answers the ones that are there now, and what is found in those in turn.
func (p *pathWatches) find(dirs []string) []string {
	if p.set == nil || len(dirs) == 0 {
		return nil
	}
	among := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		among[dir] = true
	}
	var absent []string
	for path, state := range p.paths {
		if state.absent() && among[filepath.Dir(path)] {
			absent = append(absent, path)
		}
	}
	sort.Strings(absent)
	var found []string
	for _, path := range absent {
		p.add(path)
		if !p.paths[path].absent() {
			found = append(found, path)
		}
	}
	return append(found, p.find(found)...)
}

// needLook says whether some wanted path is reported by nothing: neither by the
// kernel nor, while it is not there, by its directory.
func (p *pathWatches) needLook() bool {
	for path, state := range p.paths {
		if state.refusal != nil && !(state.absent() && p.reports(filepath.Dir(path))) {
			return true
		}
	}
	return false
}

// reopen makes the kernel's set when there is none.
func (p *pathWatches) reopen() {
	if p.set != nil {
		return
	}
	set, err := p.open()
	if err != nil {
		p.lose(err)
		return
	}
	p.set = set
	if p.failed {
		p.failed = false
		p.log.With(logging.Context{Operation: "path-watch"}).Log("the kernel reports file changes again; every path is registered with it anew", nil)
	}
}

// lose drops the kernel's set after ERR. Every path is refused until a look
// makes a new one.
func (p *pathWatches) lose(err error) {
	if p.set != nil {
		p.set.Close()
		p.set = nil
	}
	for _, state := range p.paths {
		state.refusal, state.paused = errNoPathWatch, false
	}
	bound := p.log.With(logging.Context{Operation: "path-watch"})
	if p.failed {
		bound.LogVerbose("the kernel still reports no file changes; every path is looked at once a second: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	p.failed = true
	bound.With(logging.Context{Level: "error"}).Log("the kernel reports no file changes, so every path is looked at once a second until it does: {cause}", logging.Values{"cause": err.Error()})
}

// add registers one wanted path and records the answer.
func (p *pathWatches) add(path string) {
	if p.set == nil {
		p.paths[path].refusal = errNoPathWatch
		return
	}
	p.answer(path, p.set.Add(path))
}

// answer records whether the kernel watches a path, stating a refusal once and
// its end once.
func (p *pathWatches) answer(path string, err error) {
	state := p.paths[path]
	state.refusal = err
	bound := p.log.With(logging.Context{Operation: "path-watch", Path: path})
	switch {
	case err == nil:
		if state.stated {
			state.stated = false
			bound.Log("the kernel watches this path again; what changed meanwhile is read now", nil)
		}
	case disk.Gone(err):
		bound.LogVerbose("this path is not there to be watched; it is looked for when its directory changes, and once a second while the kernel does not report that", nil)
	case state.stated:
		bound.LogVerbose("the kernel still will not watch this path: {cause}", logging.Values{"cause": err.Error()})
	default:
		state.stated = true
		bound.With(logging.Context{Level: "error"}).Log("the kernel will not watch this path, so it is looked at once a second until it does: {cause}", logging.Values{"cause": err.Error()})
	}
}

// take answers the paths that changed since the last take, those that were not
// there and now are among them, and apart from them the ones that are gone.
func (p *pathWatches) take() (changed, gone []string) {
	if p.set == nil {
		return nil, nil
	}
	defer p.count()
	// THE SIGNAL IS DRAINED BEFORE THE REPORTS ARE, so one that comes between
	// the two leaves a signal behind for the next wait.
	select {
	case <-p.set.Ready():
	default:
	}
	changes, err := p.set.Take()
	for path, refusal := range changes {
		if p.paths[path] == nil {
			continue
		}
		if refusal != nil {
			p.answer(path, refusal)
		}
		if disk.Gone(refusal) {
			gone = append(gone, path)
		} else {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	sort.Strings(gone)
	if err != nil {
		p.lose(err)
	}
	changed = append(changed, p.find(changed)...)
	// One that is back already changed, and is not gone.
	return changed, slices.DeleteFunc(gone, p.reports)
}

// retry asks the kernel again about every path it does not watch, and answers
// all of them: whatever it says now, nothing has reported them until now.
func (p *pathWatches) retry() []string {
	defer p.count()
	var refused []string
	for path, state := range p.paths {
		if state.refusal != nil {
			refused = append(refused, path)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	sort.Strings(refused)
	p.reopen()
	for _, path := range refused {
		p.add(path)
	}
	return refused
}

// pause stops a path's reports until resume, so a file written without rest
// wakes nobody before it is due.
func (p *pathWatches) pause(path string) {
	state := p.paths[path]
	if state == nil || state.refusal != nil || state.paused {
		return
	}
	if err := p.set.Pause(path); err != nil {
		// Not paused is still watched, or refused if the kernel gave it up:
		// either way it is read when it is due.
		p.log.With(logging.Context{Operation: "path-watch", Path: path, Level: "warn"}).Log(
			"this path's reports could not be paused, so its writer wakes the reader at every write: {cause}", logging.Values{"cause": err.Error()})
		p.renew(path)
		return
	}
	state.paused = true
}

// resume takes a paused path's reports up again. The caller reads the path
// afterwards: what changed during the pause was never reported.
func (p *pathWatches) resume(path string) {
	state := p.paths[path]
	if state == nil || !state.paused {
		return
	}
	defer p.count()
	state.paused = false
	p.add(path)
}

// renew registers a path from nothing, and answers it and whatever it is then
// found to hold (find): nothing reported either until now.
func (p *pathWatches) renew(path string) []string {
	state := p.paths[path]
	if state == nil || p.set == nil {
		return nil
	}
	defer p.count()
	p.set.Remove(path)
	state.paused = false
	p.add(path)
	return append([]string{path}, p.find([]string{path})...)
}

// reports says whether the kernel would report a change to a path.
func (p *pathWatches) reports(path string) bool {
	state := p.paths[path]
	return state != nil && state.refusal == nil && !state.paused
}

// isPaused says whether a path's reports are stopped until resume.
func (p *pathWatches) isPaused(path string) bool {
	state := p.paths[path]
	return state != nil && state.paused
}

// ready is signaled when there is something to take; never while there is no
// set to take it from.
func (p *pathWatches) ready() <-chan struct{} {
	if p.set == nil {
		return nil
	}
	return p.set.Ready()
}

// waiting reports whether there is something to take already.
func (p *pathWatches) waiting() bool { return len(p.ready()) > 0 }

// close ends every watch.
func (p *pathWatches) close() {
	if p.set != nil {
		p.set.Close()
		p.set = nil
	}
	p.paths = map[string]*pathState{}
	p.count()
}

// count publishes how many paths the kernel watches.
func (p *pathWatches) count() {
	held := int64(0)
	for _, state := range p.paths {
		if state.refusal == nil {
			held++
		}
	}
	p.held.Store(held)
}
