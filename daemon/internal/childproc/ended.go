package childproc

import (
	"context"
	"time"
)

// NoteEnd notes when ctx ends, so a child cut short by it can say how long
// ending it took: the figure a caller's stop bound is sized from. since may be
// called once, and only after ctx has ended; unwatch releases the watch.
func NoteEnd(ctx context.Context) (since func() time.Duration, unwatch func() bool) {
	ended := make(chan time.Time, 1)
	unwatch = context.AfterFunc(ctx, func() { ended <- time.Now() })
	return func() time.Duration { return time.Since(<-ended) }, unwatch
}
