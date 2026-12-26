package kernelevent

import (
	"context"
	"sync"
)

// PathSet reports which of a set of paths changed, a set that grows and
// shrinks while the kernel is being waited on: Add and Remove run beside the
// wait, and a caller that selects learns of a change on Ready and reads which
// paths it was under with Take. A Follower fixes its whole set at once and
// blocks in Wait; a PathSet is for a loop that has other events of its own.
//
// NO CHANGE IS MISSED BY A CALLER THAT ADDS A PATH FIRST AND LOOKS AT IT
// AFTERWARDS. What lands before Add returns is there to be seen by that look,
// and what lands after is reported. Whatever a change made a path name instead
// is watched before the change is reported, so the look that follows a report
// is a look after a registration too.
//
// A PATH IS EITHER WATCHED OR ITS REFUSAL WAS ANSWERED, never silently
// neither: Add answers a refusal at once, and a path that stops being watched
// later (removed, or replaced by what the kernel would not open) is reported
// with the refusal. The caller looks at such a path on its own clock and adds
// it again.
//
// REPORTS ARE COALESCED. A path that changed any number of times since the last
// Take is in the next one once.
type PathSet struct {
	w      *Watch
	cancel context.CancelFunc
	done   chan struct{}
	ready  chan struct{}

	// mu guards everything below, and the watch's registrations. The kernel is
	// waited on without it, so Add never waits for a change.
	mu sync.Mutex
	// refresh is the watch's own Refresh, which a test stands in for: to refuse
	// a path, or to change it the moment it has been looked up.
	refresh func(path string, held *Registration) (*Registration, error)
	regs    map[string]*Registration
	// paths are the paths under each registration: one kernel watch serves
	// every path naming one file on Linux.
	paths   map[*Registration]map[string]bool
	changed map[string]error
	failed  error
}

// NewPathSet answers a PathSet with nothing added to it.
func NewPathSet() (*PathSet, error) {
	w, err := NewWatch()
	if err != nil {
		return nil, err
	}
	w.shared = true
	ctx, cancel := context.WithCancel(context.Background())
	s := &PathSet{
		w: w, cancel: cancel, done: make(chan struct{}), ready: make(chan struct{}, 1),
		refresh: w.Refresh,
		regs:    map[string]*Registration{}, paths: map[*Registration]map[string]bool{}, changed: map[string]error{},
	}
	go s.run(ctx)
	return s, nil
}

// Add watches what PATH names now, and again after a Pause. A path already
// watched keeps its registration while it names the same file. A refusal leaves
// the path unwatched and is Watch.Add's error.
func (s *PathSet) Add(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.watch(path); err != nil {
		return err
	}
	if _, reported := s.changed[path]; reported {
		// The refusal it may have been reported with is no longer true.
		s.changed[path] = nil
	}
	return nil
}

// Pause stops PATH's reports, at no cost to the kernel or the caller however
// often it changes, until Add. What changes meanwhile may never be reported, so
// the caller looks at PATH after that Add. A path not watched is left as it is.
func (s *PathSet) Pause(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	reg, held := s.regs[path]
	if !held {
		return nil
	}
	kept, err := s.w.pause(reg)
	if !kept {
		s.release(path)
	}
	return err
}

// Remove stops watching PATH, whose changes not yet taken are dropped.
func (s *PathSet) Remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop(path)
	delete(s.changed, path)
}

// Ready receives a value once something is there to Take.
func (s *PathSet) Ready() <-chan struct{} { return s.ready }

// Take answers every path changed since the last Take: nil for one that is
// still watched, and for one that no longer is, why not. Its error is the
// wait's own failure, after which nothing is watched or reported any more and
// the caller makes a new PathSet.
func (s *PathSet) Take() (map[string]error, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := s.changed
	s.changed = map[string]error{}
	return changed, s.failed
}

// Close ends every registration and returns once the wait has ended.
func (s *PathSet) Close() {
	s.cancel()
	<-s.done
	s.w.Close()
}

// run waits on the kernel until the set is closed or the wait fails.
func (s *PathSet) run(ctx context.Context) {
	defer close(s.done)
	for {
		reports, err := s.w.await(ctx)
		if ctx.Err() != nil {
			return
		}
		if s.note(reports, err) {
			select {
			case s.ready <- struct{}{}:
			default:
				// A report is already waiting to be taken: this one is in it.
			}
		}
		if err != nil {
			return
		}
	}
}

// note keeps what REPORTS say for the next Take, or the wait's failure ERR, and
// answers whether there is anything new to take.
func (s *PathSet) note(reports []report, err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		var events []Event
		if events, err = s.w.eventsOf(reports); err == nil {
			return s.keep(events)
		}
	}
	s.failed = err
	return true
}

// keep records the paths EVENTS are under, watching anew what a change of names
// replaced, and answers whether there were any.
func (s *PathSet) keep(events []Event) bool {
	kept := false
	for _, ev := range events {
		for path := range s.paths[ev.Reg] {
			kept = true
			if !ev.Names {
				s.changed[path] = nil
				continue
			}
			s.changed[path] = s.watch(path)
		}
	}
	return kept
}

// watch gives PATH a registration of what it names now, keeping the one it has
// while that is the same file. A refusal leaves it with none.
//
// THE PATH IS LOOKED UP AGAIN ONCE IT IS REGISTERED. A file replaced between
// its open and its registration would be reported by neither: the kernel reports
// a removal only to a registration that stood when it happened.
func (s *PathSet) watch(path string) error {
	held := s.regs[path]
	reg, err := s.refresh(path, held)
	for err == nil && reg != held {
		again, lookErr := s.refresh(path, reg)
		if lookErr == nil && again == reg {
			break
		}
		s.w.Drop(reg)
		reg, err = again, lookErr
		if err == nil && reg == held {
			// PATH is back at the file it had, which now carries this look's
			// hold beside its own.
			s.w.Drop(held)
		}
	}
	if err != nil {
		s.drop(path)
		return err
	}
	if reg != held {
		s.drop(path)
		s.regs[path] = reg
		if s.paths[reg] == nil {
			s.paths[reg] = map[string]bool{}
		}
		s.paths[reg][path] = true
	}
	return s.w.resume(reg)
}

// drop ends PATH's registration, if it has one.
func (s *PathSet) drop(path string) {
	if reg, held := s.regs[path]; held {
		s.release(path)
		s.w.Drop(reg)
	}
}

// release forgets which registration PATH is under.
func (s *PathSet) release(path string) {
	reg := s.regs[path]
	delete(s.regs, path)
	delete(s.paths[reg], path)
	if len(s.paths[reg]) == 0 {
		delete(s.paths, reg)
	}
}
