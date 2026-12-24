package kernelevent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/inflight"
	"zettel/logging/clock"
)

// opFollow is the operation a follow's own records carry.
const opFollow = "daemon.kernelevent.follow"

// ErrNothingToWatch is Follow's error once none of its paths exists.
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

// Follow reports changes under PATHS on the channel it answers, until ctx
// ends or the stop it answers is called: nil once per change (changes that
// land before the reader takes one are coalesced into it), or an error once,
// after which nothing more is sent. It is a Follower, whose doc says what is
// watched and when: a path made, removed or replaced later (a log rotated, a
// database's -wal file recreated, a directory made) is watched as soon as it
// exists, given its directory is followed too, and a plain write to a file
// opens nothing.
//
// NO CHANGE IS MISSED. The first watch is registered before Follow returns,
// and whatever a change replaced is watched again before that change is
// reported, so a reader that checks its condition after Follow returns and
// again after every receive sees every change.
//
// A HOST SHORT OF OPEN FILES DOES NOT END THE FOLLOW: the Follower outlives it,
// recording each refusal on LOG at ERROR, and reports a change once its watch
// stands.
//
// The stop returns only once the watch has ended.
func Follow(ctx context.Context, log dlog.Logger, paths ...string) (<-chan error, func()) {
	return follow(ctx, clock.System{}, log, NewFollower, paths)
}

// follow is Follow on CLK, opening its follower through OPEN.
func follow(ctx context.Context, clk clock.Clock, log dlog.Logger, open func(*hostshortage.Retry, ...string) (*Follower, error), paths []string) (<-chan error, func()) {
	if log == nil {
		panic(fmt.Sprintf("kernelevent: invariant violated: the follow of %v was given no logger to record a shortage on", paths))
	}
	ctx, cancel := context.WithCancel(ctx)
	out := make(chan error, 1)
	done := make(chan struct{})
	f, err := open(hostshortage.NewRetry(clk, log, opFollow, "the watch on "+strings.Join(paths, ", ")), paths...)
	if err != nil {
		out <- err
		close(done)
		return out, cancel
	}
	inflight.Standing(func() {
		defer close(done)
		defer f.Close()
		for {
			_, err := f.Wait(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				select {
				case out <- err:
				case <-ctx.Done():
				}
				return
			}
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
