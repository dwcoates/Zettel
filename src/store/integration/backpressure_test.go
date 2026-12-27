// backpressure_test.go — SUBJECT: a subscriber that stops reading its socket.
//
// The fan-out never blocks the store's writer: a watcher that falls behind its
// bounded buffer is ENDED, never silently shorted. Losing a frame in silence
// would leave a reader permanently out of step with no way to know it.
package integration

import (
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect"

	storev1 "zettel/proto/store/v1"
)

// smallWatchBuffer is deliberately far below the production default so the
// overrun is reachable from a test without writing a production-sized burst.
const smallWatchBuffer = 16

// TestSlowWatcherExceedingTheBufferIsEndedWithAnError runs a store of its own:
// the buffer is an option the whole process boots with.
func TestSlowWatcherExceedingTheBufferIsEndedWithAnError(t *testing.T) {
	// Arrange: a watcher that never reads, and far more frames than it buffers.
	store := startStore(t, storeOptions{watchBuffer: smallWatchBuffer})
	ctx := callContext(t)
	cli := store.client()
	shim := streamProducer(cli)
	shim.write(ctx, t, shim.responseEntry("main", "seed"))
	stream := watchBook(ctx, t, cli, openSession(ctx, t, cli, "main", nil).GetWatch())

	// Act.
	entries := make([]*storev1.StoreEntry, 0, smallWatchBuffer*40)
	for i := range cap(entries) {
		entries = append(entries, shim.responseEntry("main", fmt.Sprintf("burst-%d", i)))
	}
	shim.write(ctx, t, entries...)

	// Assert: the stream ends loudly, and the store said so in its log.
	if _, err := stream.awaitEnd(t); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("the overrun stream ended with %v, want a Connect %v error", err, connect.CodeResourceExhausted)
	}
	rec := store.onlyRecord("store.fanout.overflow", "warn")
	if rec.Context["book_agent_id"] != "main" {
		t.Errorf("the overflow record names book %v, want main", rec.Context["book_agent_id"])
	}
	if hash, ok := rec.Context["watch_token_hash"].(string); !ok || hash == "" {
		t.Errorf("the overflow record carries no watch_token_hash: %v", rec.Context)
	}
	if !strings.Contains(rec.Message, "dropped=") {
		t.Errorf("the overflow record does not say how much was dropped: %q", rec.Message)
	}
}
