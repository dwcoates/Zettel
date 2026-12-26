// bashwatch_test.go — SUBJECT: WatchBashRun, the one stream in this service
// with a NATURAL END.
//
// A detached shell run's output is ONE rendered-tail row every write
// supersedes (owner ruling 2026-09-23: output beyond what is rendered is not
// stored), beside its start and its terminal. WatchBashRun is the one read
// path through which those rows reach a consumer: every stored row in the
// run's own first-insert order, then every write as it lands, ending after the
// terminal. A book never ends; a run does, and the store says so by closing
// the stream.
package integration

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

func TestWatchBashRunStreamsEveryTailUpdateOfALiveRun(t *testing.T) {
	t.Parallel()
	// Arrange: the run is open when the watch opens. Its rows are keyed the way
	// the real producers key them; the store never parses a key.
	store := canonicalStore(t)
	ctx := callContext(t)
	cli := store.client()
	sidecar := fileProducer(cli)
	run := t.Name()
	row := func(write, key string, frame *conversationv1.AgentBash) *storev1.StoreEntry {
		return sidecar.agentEntry("w-"+run+"-"+write, "bash:"+run+":"+key, bashRun(run, frame))
	}
	sidecar.write(ctx, t, row("start", "start", bashStart("make test", 1000)), row("t0", "tail", bashTail("chunk-0")))
	stream := watchBashRun(ctx, t, cli, run)
	assertTexts(t, "the replay", stream.next(t, 2), []string{"start:make test", "tail:chunk-0"})

	// Act: the spool grows twice, then the run ends.
	sidecar.write(ctx, t, row("t1", "tail", bashTail("chunk-0chunk-1")))
	sidecar.write(ctx, t, row("t2", "tail", bashTail("chunk-0chunk-1chunk-2")))
	sidecar.write(ctx, t, row("term", "terminal", bashSuccess("make test", 0)))

	// Assert: every supersession reaches the live watcher, then it ENDS.
	live, err := stream.awaitEnd(t)
	if err != nil {
		t.Fatalf("the run's stream ended with an error after %q: %v", live, err)
	}
	assertTexts(t, "the live tail", live, []string{"tail:chunk-0chunk-1", "tail:chunk-0chunk-1chunk-2", "success"})
}
