package kernelevent

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/dlog"
)

// ErrFollowFailed is Await's error when the change report itself failed,
// never the condition it was waiting for.
var ErrFollowFailed = errors.New("kernelevent: following the paths failed")

// Await returns nil once READY answers true. It asks at once, then again
// after every change the kernel reports under PATHS (Follow), so it misses no
// change made after it was called. It ends with READY's own error, with CTX's
// when CTX ends first, and with ErrFollowFailed when PATHS cannot be followed.
//
// A host short of open files does not end the wait: Follow records the
// shortage on LOG and watches again.
//
// READY says what the wait is for. It runs on the caller's goroutine, never
// twice at once.
func Await(ctx context.Context, log dlog.Logger, ready func() (bool, error), paths ...string) error {
	changes, stop := Follow(ctx, log, paths...)
	defer stop()
	for {
		if done, err := ready(); done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-changes:
			if err != nil {
				return fmt.Errorf("%w: %w", ErrFollowFailed, err)
			}
		}
	}
}
