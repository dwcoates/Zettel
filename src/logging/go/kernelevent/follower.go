package kernelevent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"zettel/logging/shortage"
)

// ErrNothingToWatch is a Follower's error once none of its paths exists.
var ErrNothingToWatch = errors.New("kernelevent: none of the followed paths exists")

// ErrUnwatchable is Watch.Add's error for a path the kernel cannot watch
// itself, a unix socket on Darwin. Its directory reports it made or removed,
// so a Follower skips it as it skips a missing path.
var ErrUnwatchable = errors.New("kernelevent: the kernel cannot watch this kind of file")

// ErrLinkReplaced is Watch.Add's error for a symlink renamed over while the
// kernel resolved it, which Darwin refuses EINVAL. Its directory reports the
// rename, so a Follower skips it as it skips a missing path, and watches the
// new link at the change.
var ErrLinkReplaced = errors.New("kernelevent: the symlink was replaced while it was opened")

// Event is one change a Watch reports.
type Event struct {
	// Reg is the registration the change is under.
	Reg *Registration
	// Names is true for every change but a plain write to a file or its lock
	// let go: an entry made, removed or renamed in a directory, and a file
	// removed, renamed, linked or given other attributes. Only such a change
	// can make a path name something else than it did.
	Names bool
}

// Change is what one Follower.Wait reports.
type Change struct {
	// Paths are the followed paths the change is under, in the order they are
	// followed: a file written, a directory whose entries changed, and a path
	// made, removed or replaced.
	Paths []string
	// Names is true when any of it was more than a plain write to a file or
	// its lock let go, so what a path names, or which paths exist, may have
	// changed.
	Names bool
}

// Has reports whether PATH is among the change's paths.
func (c Change) Has(path string) bool { return slices.Contains(c.Paths, path) }

// Follower reports changes under a set of paths, saying which of them
// changed. Follow is it as a channel, for a caller that selects.
//
// A REGISTRATION IS KEPT FOR AS LONG AS ITS PATH NAMES THE SAME FILE. A plain
// write changes no name, so it is reported with nothing opened and nothing
// looked up. Any other change may have made, removed or replaced what a path
// names, so every path is looked up again, and only one that names another
// file is watched anew.
//
// NO CHANGE IS MISSED, for a caller that follows the directory of each path
// that may come and go. A path is looked up only while every directory
// followed is being watched (refresh), so a path made or replaced after its
// lookup is a change of its directory, and that is reported by the next Wait.
// Each is watched anew before Wait answers the change that replaced it, so a
// caller that looks after NewFollower and again after every Wait sees
// everything.
//
// A missing path, one the kernel cannot watch, and a symlink replaced while
// it was opened are passed over (skipped) until their directory changes. Once
// none of the paths can be watched, the error is ErrNothingToWatch.
//
// A HOST SHORT OF OPEN FILES DOES NOT END A FOLLOWER. A watch or a lookup a
// shortage refused (shortage.Is), the first one included, releases every
// registration, and Wait takes them all again, paced and recorded by its
// Retry, until they stand. It then answers every followed path with Names set,
// so the caller checks for whatever it missed meanwhile.
//
// A Follower is used by one goroutine at a time.
type Follower struct {
	// w is nil while a shortage refuses the watch.
	w *Watch
	// newWatch is NewWatch, and lookup is w.Refresh; a test stands in for
	// either, to refuse a take or to change a path the moment it has been
	// looked up.
	newWatch func() (*Watch, error)
	lookup   func(path string, held *Registration) (*Registration, error)
	retry    Retry
	// short is the refusal of the shortage being waited out, or nil.
	short error
	paths []string
	held  map[string]*Registration
}

// Retry paces a Follower's tries at a watch a shortage refused, and records
// them (the daemon's is hostshortage.Retry).
type Retry interface {
	// Wait records the refusal ERR and waits before the next try, answering
	// ctx's error when ctx ends first.
	Wait(ctx context.Context, err error) error
	// Recovered says a try succeeded.
	Recovered()
}

// NewFollower follows PATHS from now on, pacing and recording through RETRY
// whatever a shortage refuses. A shortage is no error of this call: the first
// Wait takes the watch.
func NewFollower(retry Retry, paths ...string) (*Follower, error) {
	return OpenFollower(NewWatch, (*Watch).Refresh, retry, paths...)
}

// OpenFollower is NewFollower taking its watches through NEWWATCH and looking
// each path up through LOOKUP ((*Watch).Refresh in production), so a test can
// refuse either.
func OpenFollower(newWatch func() (*Watch, error), lookup func(w *Watch, path string, held *Registration) (*Registration, error), retry Retry, paths ...string) (*Follower, error) {
	if retry == nil {
		panic(fmt.Sprintf("kernelevent: invariant violated: the follower of %v was given no retry to outlive a shortage with", paths))
	}
	f := &Follower{newWatch: newWatch, retry: retry, held: map[string]*Registration{}}
	f.lookup = func(path string, held *Registration) (*Registration, error) { return lookup(f.w, path, held) }
	f.paths = unique(paths)
	err := f.take()
	if shortage.Is(err) {
		f.refuse(err)
		return f, nil
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// take makes the watch and registers every followed path.
func (f *Follower) take() error {
	w, err := f.newWatch()
	if err != nil {
		return err
	}
	f.w = w
	_, err = f.refresh()
	return err
}

// refuse records that a shortage refused ERR, and releases every
// registration, so the wait for it holds nothing of what the host is short of.
func (f *Follower) refuse(err error) {
	f.short = err
	f.Close()
}

// unique is PATHS with each named once, in order.
func unique(paths []string) []string {
	next := make([]string, 0, len(paths))
	for _, p := range paths {
		if !slices.Contains(next, p) {
			next = append(next, p)
		}
	}
	return next
}

// Follow makes PATHS what is followed. A path followed before keeps its
// registration; a change of one no longer followed is not reported. What a
// path was given before Follow took its watch is reported by no Wait, so a
// caller looks at every path after Follow returns.
func (f *Follower) Follow(paths ...string) error {
	next := unique(paths)
	for _, p := range f.paths {
		if !slices.Contains(next, p) {
			f.drop(p)
		}
	}
	f.paths = next
	if f.short != nil {
		return nil
	}
	_, err := f.refresh()
	if shortage.Is(err) {
		f.refuse(err)
		return nil
	}
	return err
}

// Wait blocks until something under the followed paths has changed since the
// last Wait, or ctx ends, and answers everything that has.
func (f *Follower) Wait(ctx context.Context) (Change, error) {
	for {
		if f.short != nil {
			if err := f.retry.Wait(ctx, f.short); err != nil {
				return Change{}, err
			}
			err := f.take()
			if shortage.Is(err) {
				f.refuse(err)
				continue
			}
			if err != nil {
				return Change{}, err
			}
			f.short = nil
			f.retry.Recovered()
			return Change{Paths: slices.Clone(f.paths), Names: true}, nil
		}
		change, err := f.changed(ctx)
		if shortage.Is(err) {
			f.refuse(err)
			continue
		}
		if err != nil || len(change.Paths) > 0 {
			return change, err
		}
		// Every event was a registration's no path holds any more.
	}
}

// changed waits for the watch's next events and answers what they change.
func (f *Follower) changed(ctx context.Context) (Change, error) {
	events, err := f.w.Wait(ctx)
	if err != nil {
		return Change{}, err
	}
	var change Change
	under := map[string]bool{}
	for _, ev := range events {
		for p, reg := range f.held {
			if reg == ev.Reg {
				under[p] = true
				change.Names = change.Names || ev.Names
			}
		}
	}
	if change.Names {
		moved, err := f.refresh()
		if err != nil {
			return Change{}, err
		}
		for _, p := range moved {
			under[p] = true
		}
	}
	for _, p := range f.paths {
		if under[p] {
			change.Paths = append(change.Paths, p)
		}
	}
	return change, nil
}

// refresh looks every path up again, watches what each names now, and answers
// the paths that name another file than they did, or none.
//
// EVERY PATH IS LOOKED UP AFTER THE LAST DIRECTORY WATCH IS TAKEN: the rounds
// go on until each has been, so a path changed between its lookup and its
// directory's watch is looked up again rather than missed.
func (f *Follower) refresh() ([]string, error) {
	var moved []string
	for i, settled := 0, 0; settled < len(f.paths); i = (i + 1) % len(f.paths) {
		p := f.paths[i]
		held := f.held[p]
		reg, err := f.lookup(p, held)
		switch {
		case skipped(err):
			reg = nil
		case err != nil:
			return nil, err
		}
		settled++
		if reg == held {
			continue
		}
		f.drop(p)
		if reg != nil {
			f.held[p] = reg
			if reg.dir {
				settled = 1
			}
		}
		if !slices.Contains(moved, p) {
			moved = append(moved, p)
		}
	}
	if len(f.held) == 0 {
		return nil, fmt.Errorf("%w: %v", ErrNothingToWatch, f.paths)
	}
	return moved, nil
}

// drop ends PATH's registration, if it has one.
func (f *Follower) drop(path string) {
	if reg, ok := f.held[path]; ok {
		delete(f.held, path)
		f.w.Drop(reg)
	}
}

// Close ends every registration.
func (f *Follower) Close() {
	if f.w != nil {
		f.w.Close()
		f.w = nil
	}
	clear(f.held)
}

// skipped reports whether a Follower passes over a path Watch.Add refused
// with ERR: one missing, unwatchable, or a symlink replaced while it was
// opened, each of which its directory reports.
func skipped(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrUnwatchable) || errors.Is(err, ErrLinkReplaced)
}
