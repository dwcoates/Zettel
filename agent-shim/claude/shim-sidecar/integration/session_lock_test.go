package integration

import (
	"testing"
	"time"
)

// A SESSION'S START AND END COME FROM THE KERNEL. The sidecar here is a real
// process over real locks, and its rescan, which asks every lock whatever was
// reported, does not come around within a subject: what it learns, it learned
// from the lock file's own events.

// TestASessionsStartAndEndAreLearnedWithoutARescan follows one closed workspace
// through a session that resumes it and ends.
func TestASessionsStartAndEndAreLearnedWithoutARescan(t *testing.T) {
	t.Parallel()
	// Arrange: a closed workspace's transcript, and a sidecar that is done with
	// its start.
	ctx, cancel := testContext(t)
	defer cancel()
	fake := startFakeStore(t)
	tree := newVendorTree(t)
	captured := loadCapturedSession(t)
	key := liveKeyOf(captured.Session)
	tree.live.record(t, key, captured.Session)
	g := newGrowingFile(t, tree.inactiveSessionPath(captured.Slug, captured.Session))
	for _, line := range captured.Lines {
		g.AppendLine(line)
	}
	opts := defaultSidecarOptions(t, fake.Socket, tree)
	opts.RescanEvery = time.Hour
	startSidecar(t, opts)
	awaitCatchupEnd(ctx, t, opts.LogPath)
	if offered := batchesCarryingCursorFor(fake.Batches(), g.Path()); len(offered) != 0 {
		t.Fatalf("a closed workspace's transcript was read in %d batch(es)", len(offered))
	}

	// Act and Assert: the session takes its lock, and its transcript is read.
	tree.live.hold(t, key)
	awaitCursorInBatches(ctx, t, fake, g.Path(), g.Offset())

	// Act and Assert: it lets the lock go, and its conversation drains.
	tree.live.release(t, key)
	awaitLog(ctx, t, opts.LogPath, "the session's end", func(r logRecord) bool {
		return r.Operation == "watched-set" && r.Context["ended"] == float64(1)
	})
}
