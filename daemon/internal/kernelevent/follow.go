package kernelevent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"zettel/daemon/internal/clock"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/inflight"
)

// opFollow is the operation a follow's own records carry.
const opFollow = "daemon.kernelevent.follow"

// ErrNothingToWatch is Follow's error once none of its paths exists.
var ErrNothingToWatch = errors.New("kernelevent: none of the followed paths exists")

// ErrUnwatchable is Watch.Add's error for a path the kernel cannot watch
// itself, a unix socket on Darwin. Its directory reports it made or removed,
// so Follow skips it as it skips a missing path.
var ErrUnwatchable = errors.New("kernelevent: the kernel cannot watch this kind of file")

// ErrLinkReplaced is Watch.Add's error for a symlink renamed over while the
// kernel resolved it, which Darwin refuses EINVAL. Its directory reports the
// rename, so Follow skips it as it skips a missing path, and watches the new
// link at the change.
var ErrLinkReplaced = errors.New("kernelevent: the symlink was replaced while it was opened")

// Follow reports changes under PATHS on the channel it answers, until ctx
// ends or the stop it answers is called: nil once per change (changes that
// land before the reader takes one are coalesced into it), or an error once,
// after which nothing more is sent.
//
// EVERY PATH IS RE-WATCHED AFTER EACH CHANGE, so a path made, removed or
// replaced later (a log rotated, a database's -wal file recreated, a
// directory made) is watched as soon as it exists. A missing path, and a
// symlink replaced while it was opened, is skipped, so a caller following a
// path that may come and go follows its directory too; once none of PATHS
// can be watched the error is ErrNothingToWatch.
//
// NO CHANGE IS MISSED. The first watch is registered before Follow returns,
// and each later one before the change that preceded it is reported, so a
// reader that checks its condition after Follow returns and again after
// every receive sees every change.
//
// A HOST SHORT OF OPEN FILES DOES NOT END THE FOLLOW. Each re-watch opens its
// paths again, so one ENFILE used to end the follow, and with it its reader,
// for good (2026-12-23 21:36:00, the selection follower). A watch a shortage
// refused (hostshortage.Is), the first one included, is recorded on LOG at
// ERROR and taken again until it stands, and is then reported as a change, so
// the reader checks for whatever it missed meanwhile. Every other failure is
// the error above.
//
// The stop returns only once the watch has ended.
func Follow(ctx context.Context, log dlog.Logger, paths ...string) (<-chan error, func()) {
	return follow(ctx, clock.System{}, log, watchExisting, paths)
}

// follow is Follow on CLK, taking every watch through WATCH.
func follow(ctx context.Context, clk clock.Clock, log dlog.Logger, watch func([]string) (*Watch, error), paths []string) (<-chan error, func()) {
	if log == nil {
		panic(fmt.Sprintf("kernelevent: invariant violated: the follow of %v was given no logger to record a shortage on", paths))
	}
	ctx, cancel := context.WithCancel(ctx)
	out := make(chan error, 1)
	done := make(chan struct{})
	w, err := watch(paths)
	if err != nil && !hostshortage.Is(err) {
		out <- err
		close(done)
		return out, cancel
	}
	inflight.Standing(func() {
		defer close(done)
		retry := hostshortage.NewRetry(clk, log, opFollow, "the watch on "+strings.Join(paths, ", "))
		for {
			// A first watch the shortage refused has nothing to wait on yet.
			if err == nil {
				err = w.Wait(ctx)
				w.Close()
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					w, err = watch(paths)
				}
			}
			for hostshortage.Is(err) {
				if retry.Wait(ctx, err) != nil {
					return
				}
				w, err = watch(paths)
			}
			if err != nil {
				select {
				case out <- err:
				case <-ctx.Done():
				}
				return
			}
			retry.Recovered()
			select {
			case out <- nil:
			default:
				// A change is already waiting to be read: this one is in it.
			}
		}
	})
	return out, func() {
		cancel()
		<-done
	}
}

// watchExisting watches every one of PATHS that exists.
func watchExisting(paths []string) (*Watch, error) {
	w, err := NewWatch()
	if err != nil {
		return nil, err
	}
	watched := 0
	for _, p := range paths {
		err := w.Add(p)
		if skipped(err) {
			continue
		}
		if err != nil {
			w.Close()
			return nil, err
		}
		watched++
	}
	if watched == 0 {
		w.Close()
		return nil, fmt.Errorf("%w: %v", ErrNothingToWatch, paths)
	}
	return w, nil
}

// skipped reports whether watchExisting passes over a path Watch.Add refused
// with ERR: one missing, unwatchable, or a symlink replaced while it was
// opened, each of which its directory reports.
func skipped(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrUnwatchable) || errors.Is(err, ErrLinkReplaced)
}

// Source starts one followed report of changes: Follow's shape, which
// wsm.DB.Changes shares.
type Source func(ctx context.Context) (<-chan error, func())

// FollowPaths is Follow as a Source.
func FollowPaths(log dlog.Logger, paths ...string) Source {
	return func(ctx context.Context) (<-chan error, func()) { return Follow(ctx, log, paths...) }
}

// Merge reports every change any of SOURCES reports, on Follow's terms: nil
// once per change (coalesced), or the first error any source reports, after
// which nothing more is sent. Every source is started before Merge returns,
// and the stop returns once every one has stopped.
func Merge(ctx context.Context, sources ...Source) (<-chan error, func()) {
	ctx, cancel := context.WithCancel(ctx)
	out := make(chan error, 1)
	stops := make([]func(), 0, len(sources))
	done := make(chan struct{}, len(sources))
	for _, src := range sources {
		changes, stop := src(ctx)
		stops = append(stops, stop)
		inflight.Standing(func() {
			defer func() { done <- struct{}{} }()
			for {
				select {
				case <-ctx.Done():
					return
				case err := <-changes:
					if err != nil {
						select {
						case out <- err:
						case <-ctx.Done():
						}
						cancel()
						return
					}
					select {
					case out <- nil:
					default:
					}
				}
			}
		})
	}
	return out, func() {
		cancel()
		for range sources {
			<-done
		}
		for _, stop := range stops {
			stop()
		}
	}
}
