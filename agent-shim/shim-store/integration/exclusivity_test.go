// exclusivity_test.go — SUBJECT: one store per database, and what a killed one
// leaves behind.
//
// The kernel arbitrates both. The database's lock is held for as long as its
// store lives and released when it dies, however it dies; and a socket path
// that ACCEPTS is owned, while one that REFUSES is debris.
package integration

import (
	"testing"
)

// TestTheIncumbentStoreKeepsServingAfterARivalIsRefused gives the rival a
// socket of its own, so nothing but the database's lock can refuse it. The
// rival's process is this test's own; its incumbent is the canonical store.
func TestTheIncumbentStoreKeepsServingAfterARivalIsRefused(t *testing.T) {
	t.Parallel()
	// Arrange
	incumbent := canonicalStore(t)
	book := t.Name()
	shim := streamProducer(incumbent.client())

	// Act
	rival := startStore(t, storeOptions{dbPath: incumbent.dbPath, noWait: true})
	err := rival.awaitRefusedBoot()

	// Assert: the rival is refused by the lock, says so once, and exits non-zero...
	if err == nil {
		t.Fatalf("the second store exited cleanly; want a non-zero exit\nstderr:\n%s", rival.stderrText())
	}
	rival.onlyRecord("store.lock", "error")
	rival.onlyRecord("exit", "error")
	if rival.socketExists() {
		t.Errorf("the refused store left a socket at %q", rival.socket)
	}
	// ...and the incumbent still writes and reads the database.
	ctx := callContext(t)
	shim.write(ctx, t, shim.responseEntry(book, "after the rival"))
	page := openSession(ctx, t, incumbent.client(), book, nil).GetPage()
	assertTexts(t, "the incumbent's book", pageTexts(page), []string{"after the rival"})
}

// TestAStoreReclaimsTheSocketAKilledPredecessorLeftBehind starts two stores in
// turn, because the successor's boot over what a crash left is its subject.
func TestAStoreReclaimsTheSocketAKilledPredecessorLeftBehind(t *testing.T) {
	// Arrange: one batch of a line and the cursor that read it, and a reader
	// holding that line's pointer. SIGKILL leaves the socket file on disk,
	// which is the only way a real store ever meets a stale one.
	store := startStore(t, storeOptions{})
	ctx := callContext(t)
	sidecar := fileProducer(store.client())
	cursor := cursorState("16777232:424242", "/transcripts/live.jsonl", 65536, []byte(`{"partial":`))
	sidecar.writeWithCursor(ctx, t, cursor, sidecar.responseEntry("main", "L1"))
	knownThrough := openSession(ctx, t, store.client(), "main", nil).GetPage().GetLines()[0].GetAt()

	// Act
	store.restartAfterKill()

	// Assert: the successor reclaimed the path,
	reclaimed := map[any]bool{}
	for _, rec := range store.ownRecords("store.listen.reclaim") {
		reclaimed[rec.Context["socket"]] = rec.Level == "warn"
	}
	if !reclaimed[store.socket] {
		t.Errorf("the successor's store.listen.reclaim warnings name %v, want %q among them", reclaimed, store.socket)
	}
	// serves both halves of the committed batch,
	ctx = callContext(t)
	cli := store.client()
	assertTexts(t, "the book after a killed predecessor", pageTexts(openSession(ctx, t, cli, "main", nil).GetPage()), []string{"L1"})
	got := sidecarCursors(ctx, t, cli)
	if len(got) != 1 {
		t.Fatalf("the successor holds %d cursors, want 1: %v", len(got), got)
	}
	if got[0].GetFileId() != cursor.GetFileId() || got[0].GetOffset() != cursor.GetOffset() || string(got[0].GetCarry()) != string(cursor.GetCarry()) {
		t.Errorf("the cursor survived as %v, want %v", got[0], cursor)
	}
	// and still knows the pointer the reader held from before the crash: it
	// catches up on nothing, and the tail delivers the next line.
	reopened := openSession(ctx, t, cli, "main", knownThrough)
	assertTexts(t, "the catch-up page", pageTexts(reopened.GetPage()), []string{})
	if reopened.GetPage().GetFloor() == nil {
		t.Errorf("the catch-up page's boundary = %v, want the floor", reopened.GetPage().GetBoundary())
	}
	stream := watchBook(ctx, t, cli, reopened.GetWatch())
	shim := streamProducer(cli)
	shim.write(ctx, t, shim.responseEntry("main", "L2"))
	assertTexts(t, "the tail after a killed predecessor", stream.next(t, 1), []string{"L2"})
}
