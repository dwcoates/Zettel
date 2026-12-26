// concurrency_test.go — SUBJECT: many producers writing at once.
//
// One store process serves every live producer on one pooled connection, which
// is why the DSN carries _txlock=immediate: a write batch READS (the ledger
// probe, the write ordinal) before it inserts, and a DEFERRED transaction would
// take a WAL read snapshot and then try to upgrade — which SQLite answers with
// SQLITE_BUSY_SNAPSHOT immediately, never running the busy handler.
package integration

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	storev1 "zettel/proto/store/v1"
)

const (
	// concurrentWriters is deliberately above the pool's idle size so writers
	// genuinely contend rather than serializing on one connection.
	concurrentWriters = 8
	// linesPerWriter keeps each writer's batch small so the interleaving is
	// fine-grained.
	linesPerWriter = 4
)

func TestAWatcherReceivesEveryConcurrentlyWrittenLine(t *testing.T) {
	t.Parallel()
	// Arrange: a live watcher, and writers on connections of their own. Their
	// planes alternate, because the two real producers are a stream writer and
	// a file writer sharing one upsert-key space.
	store := canonicalStore(t)
	ctx := callContext(t)
	cli := store.client()
	book := t.Name()
	shim := streamProducer(cli)
	shim.write(ctx, t, shim.responseEntry(book, "seed"))
	stream := watchBook(ctx, t, cli, openSession(ctx, t, cli, book, nil).GetWatch())
	producers := make([]*producer, concurrentWriters)
	var want []string
	for w := range producers {
		producers[w] = streamProducer(store.client())
		if w%2 == 1 {
			producers[w] = fileProducer(store.client())
		}
		for i := range linesPerWriter {
			want = append(want, fmt.Sprintf("w%d-l%d", w, i))
		}
	}

	// Act: returning only once every writer has been acknowledged.
	var writing sync.WaitGroup
	for w, p := range producers {
		writing.Add(1)
		go func() {
			defer writing.Done()
			for i := range linesPerWriter {
				entry := p.responseEntry(book, want[w*linesPerWriter+i])
				if err := p.attempt(ctx, &storev1.EntryBatch{Entries: []*storev1.StoreEntry{entry}}); err != nil {
					t.Errorf("writer %d line %d: %v", w, i, err)
					return
				}
			}
		}()
	}
	writing.Wait()
	shim.write(ctx, t, shim.responseEntry(book, "sentinel"))

	// Assert: each line exactly once, so the sentinel is the frame right after
	// them, and each writer's in its own order.
	got := stream.next(t, len(want)+1)
	if last := got[len(want)]; last != "sentinel" {
		t.Errorf("the frame after the %d lines = %q, want the sentinel: a line was delivered twice", len(want), last)
	}
	for w := range producers {
		mine := slices.DeleteFunc(slices.Clone(got), func(label string) bool {
			return !slices.Contains(want[w*linesPerWriter:(w+1)*linesPerWriter], label)
		})
		assertTexts(t, fmt.Sprintf("writer %d's lines", w), mine, want[w*linesPerWriter:(w+1)*linesPerWriter])
	}
}
