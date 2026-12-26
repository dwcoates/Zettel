// openwatch_test.go — SUBJECT: the open/watch bifurcation.
//
// The open answers a page AND the address of the tail that follows it; the
// watch is a PURE tail pinned exactly after the page's newest item, so nothing
// is missed and nothing is doubled at the handoff.
package integration

import "testing"

// TestWriteRacingBetweenOpenAndWatchIsDeliveredExactlyOnce is the invariant at
// its hard edge: a line written after the page was read but before the watch
// was dialed belongs to the stream, exactly once.
func TestWriteRacingBetweenOpenAndWatchIsDeliveredExactlyOnce(t *testing.T) {
	t.Parallel()
	// Arrange.
	store := canonicalStore(t)
	ctx := callContext(t)
	cli := store.client()
	shim := streamProducer(cli)
	book := t.Name()
	shim.write(ctx, t, shim.responseEntry(book, "A"))
	opened := openSession(ctx, t, cli, book, nil)

	// Act: one write lands before the watch, one after it.
	shim.write(ctx, t, shim.responseEntry(book, "B"))
	stream := watchBook(ctx, t, cli, opened.GetWatch())
	shim.write(ctx, t, shim.responseEntry(book, "C"))
	shim.write(ctx, t, shim.responseEntry(book, "sentinel"))

	// Assert: the page holds A alone, and the tail is B then C, once each: the
	// sentinel is the very next frame.
	assertTexts(t, "the page", pageTexts(opened.GetPage()), []string{"A"})
	assertTexts(t, "the tail across the handoff", stream.next(t, 3), []string{"B", "C", "sentinel"})
}
