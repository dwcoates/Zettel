package main

// pickup_test.go — what a read leaves behind: each pickup, its file's burst, and
// its delay in the histogram. A record's time is written into it, and the store
// answers at the harness clock's.

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/tail"

	"github.com/prometheus/client_golang/prometheus"
)

// typedAt is typed with its record's time chosen.
func typedAt(n int, at time.Time) string {
	return strings.Replace(typed(n), "2026-08-29T12:00:01.000Z", at.UTC().Format("2006-01-02T15:04:05.000Z"), 1)
}

// delays reads the histogram: how many pickups it holds, and their seconds.
func (h *harness) delays(t *testing.T) (count uint64, sum float64) {
	t.Helper()
	registry := prometheus.NewRegistry()
	if err := registry.Register(h.sc.pickups.delays); err != nil {
		t.Fatalf("registering the histogram: %v", err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gathering the histogram: %v", err)
	}
	histogram := families[0].GetMetric()[0].GetHistogram()
	return histogram.GetSampleCount(), histogram.GetSampleSum()
}

func requireDelays(t *testing.T, h *harness, count uint64, sum float64) {
	t.Helper()
	gotCount, gotSum := h.delays(t)
	if gotCount != count || math.Abs(gotSum-sum) > 1e-9 {
		t.Fatalf("the histogram holds %d delay(s) of %vs in all, want %d of %vs", gotCount, gotSum, count, sum)
	}
}

// readLine has one line written now, reported and read once `delay` has passed.
func (h *harness) readLine(t *testing.T, path string, n int, delay time.Duration) {
	t.Helper()
	h.add(t, path, typedAt(n, h.clock))
	h.advance(delay)
	h.report(t, path)
	h.sc.turn()
}

func sizeOf(t *testing.T, path string) int {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	return int(info.Size())
}

func requireInts(t *testing.T, r logRecord, want map[string]int) {
	t.Helper()
	for key, value := range want {
		if got := ctxInt(t, r, key); got != value {
			t.Errorf("%s says %s = %d, want %d", r.Operation, key, got, value)
		}
	}
}

func TestOnlyAFilesFirstPickupIsInfo(t *testing.T) {
	// Arrange: a loop at rest, and a transcript it has never read.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-0", typed(0))
	h.begin(t)
	h.forget()
	path := h.transcript(t, "sess-1", typed(1))
	h.report(t, h.sc.recordsRoot(), filepath.Dir(path))
	h.settle(t)

	// Act.
	h.readLine(t, path, 2, time.Second)

	// Assert: both say what was read, up to where.
	size := sizeOf(t, path)
	first, second := h.requireOnce(t, "tail-pickup", "info"), h.requireOnce(t, "tail-pickup", "debug")
	requireInts(t, first, map[string]int{"offset": size / 2, "entries_length": 1})
	requireInts(t, second, map[string]int{"offset": size, "entries_length": 1})
	for _, r := range []logRecord{first, second} {
		if got := ctxString(t, r, "path"); got != path {
			t.Fatalf("a pickup names %s, want %s", got, path)
		}
	}
}

func TestABurstIsStatedOnceItsFileIsQuiet(t *testing.T) {
	// Arrange: two pickups, the first of them the slower.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	from := sizeOf(t, path)
	slowest := h.clock
	h.readLine(t, path, 2, 2*time.Second)
	h.readLine(t, path, 3, time.Second)

	// Act: a rescan while the file has been quiet for less than an interval, the
	// one after it, and one more.
	h.advance(h.sc.options.RescanInterval - 3*time.Second)
	h.settle(t)
	h.requireNone(t, "pickup-burst", "")
	for range 2 {
		h.advance(h.sc.options.RescanInterval)
		h.settle(t)
	}

	// Assert.
	burst := h.requireOnce(t, "pickup-burst", "info")
	requireInts(t, burst, map[string]int{
		"from_offset": from, "offset": sizeOf(t, path), "batches": 2, "repeat_count": 2, "records": 2, "slowest_ms": 2000,
	})
	at, err := time.Parse(time.RFC3339, ctxString(t, burst, "slowest_record_at"))
	if err != nil || !at.Equal(slowest) {
		t.Fatalf("the slowest pickup's record is from %v (%v), want %v", at, err, slowest)
	}
	if got := ctxString(t, burst, "path"); got != path {
		t.Fatalf("the burst names %s, want %s", got, path)
	}
}

func TestWhatEndsABurst(t *testing.T) {
	tests := []struct {
		name string
		// end is what happens after one line was read at offset from.
		end func(t *testing.T, h *harness, path string)
	}{
		{name: "the file is dropped", end: func(_ *testing.T, h *harness, path string) {
			h.sc.drop(path, h.sc.watchers[path])
		}},
		{name: "the process stops", end: func(t *testing.T, h *harness, _ string) {
			stop := make(chan os.Signal, 1)
			stop <- syscall.SIGTERM
			if err := h.sc.runUntilStopped(stop); err != nil {
				t.Fatalf("runUntilStopped: %v", err)
			}
		}},
		{name: "another file takes the name", end: func(t *testing.T, h *harness, path string) {
			h.write(t, path+".new", typed(3)+"\n")
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatalf("rename: %v", err)
			}
			h.report(t, path)
			h.sc.turn()
		}},
		{name: "the file is cut short", end: func(t *testing.T, h *harness, path string) {
			h.write(t, path, typed(3)+"\n")
			h.report(t, path)
			h.sc.turn()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			path := h.transcript(t, "sess-1", typed(1))
			h.begin(t)
			h.forget()
			from := sizeOf(t, path)
			h.readLine(t, path, 2, time.Second)
			to := sizeOf(t, path)

			// Act.
			tt.end(t, h, path)

			// Assert: it names what was read before, and nothing of what came after.
			requireInts(t, h.requireOnce(t, "pickup-burst", "info"), map[string]int{
				"from_offset": from, "offset": to, "batches": 1, "records": 1, "slowest_ms": 1000,
			})
		})
	}
}

// TestAnotherFileUnderTheNameIsPickedUpForTheFirstTime: the record that says that
// a file is read at all is owed for each file, not for each name.
func TestAnotherFileUnderTheNameIsPickedUpForTheFirstTime(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	h.write(t, path+".new", typed(2)+"\n")
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatalf("rename: %v", err)
	}

	// Act.
	h.report(t, path)
	h.sc.turn()

	// Assert.
	h.requireOnce(t, "tail-pickup", "info")
}

func TestABurstOfASpoolTellsOfNoDelay(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "work\n")
	h.begin(t)
	h.forget()
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.settle(t)

	// Act.
	h.sc.pickups.stateAll()

	// Assert.
	burst := h.requireOnce(t, "pickup-burst", "info")
	requireInts(t, burst, map[string]int{"from_offset": 0, "offset": sizeOf(t, spool)})
	if _, told := burst.Context["slowest_ms"]; told {
		t.Fatalf("a spool's burst tells of a delay: %v", burst.Context)
	}
	requireDelays(t, h, 0, 0)
}

func TestWhichDelaysAreCounted(t *testing.T) {
	tests := []struct {
		name string
		// written is the record's time, from the process's first second on.
		written time.Duration
		// timestamp, when set, is what the record says instead.
		timestamp string
		healing   bool
		count     uint64
		sum       float64
	}{
		{name: "a record written since the start", written: 7 * time.Second, count: 1, sum: 3},
		{name: "one written at the very start", count: 1, sum: 10},
		{name: "one from before the start", written: -time.Millisecond},
		{name: "one read again by a re-derivation", written: 7 * time.Second, healing: true},
		{name: "one whose time is ahead of the clock", written: 11 * time.Second, count: 1},
		{name: "one whose time cannot be read", timestamp: "yesterday"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the process began ten seconds ago.
			h := newHarness(t, &fakeStore{})
			path := h.transcript(t, "sess-1", typedAt(1, h.clock.Add(-time.Hour)))
			started := h.clock
			h.begin(t)
			h.forget()
			h.advance(10 * time.Second)
			stamp := tt.timestamp
			if stamp == "" {
				stamp = started.Add(tt.written).Format(time.RFC3339Nano)
			}
			result := tail.PollResult{LastTimestamp: stamp, Next: &storev1.CursorState{FileId: "f", Offset: 5}}

			// Act.
			h.sc.notePickup(path, h.sc.watchers[path], result, h.clock, tt.healing)

			// Assert.
			requireDelays(t, h, tt.count, tt.sum)
		})
	}
}

// TestWhatAReplacedWatchReadsAgainIsNoDelay asserts that the turn an outage has
// read again is timed for what was not read before, and for nothing else.
func TestWhatAReplacedWatchReadsAgainIsNoDelay(t *testing.T) {
	tests := []struct {
		name string
		// next writes something new, two seconds before it is read.
		next func(t *testing.T, h *harness, path string)
	}{
		{name: "and the next line is one", next: func(t *testing.T, h *harness, path string) {
			h.add(t, path, typedAt(3, h.clock))
		}},
		{name: "and so is what a file that was cut short holds", next: func(t *testing.T, h *harness, path string) {
			h.write(t, path, typedAt(4, h.clock)+"\n")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a line read a second after it was written.
			h := newHarness(t, &fakeStore{})
			path := h.transcript(t, "sess-1", typedAt(1, h.clock.Add(-time.Hour)))
			h.begin(t)
			h.readLine(t, path, 2, time.Second)
			requireDelays(t, h, 1, 1)

			// Act: the line is read again a minute later.
			h.advance(time.Minute)
			h.outage(t)
			if at, end := h.sc.watchers[path].tailer.Offset(), fileSizeOf(t, path); at >= end {
				t.Fatalf("precondition: the watch resumes at %d of %d, so nothing is read again", at, end)
			}
			h.readAll()

			// Assert.
			requireDelays(t, h, 1, 1)
			tt.next(t, h, path)
			h.advance(2 * time.Second)
			h.report(t, path)
			h.sc.turn()
			requireDelays(t, h, 2, 3)
		})
	}
}

func TestADelayIsFromTheRecordToTheStoresAnswer(t *testing.T) {
	// Arrange: the store takes half a second over the batch.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typedAt(1, h.clock.Add(-time.Hour)))
	h.begin(t)
	h.store.onWrite = func() { h.advance(500 * time.Millisecond) }

	// Act.
	h.readLine(t, path, 2, time.Second)

	// Assert.
	requireDelays(t, h, 1, 1.5)
}

func TestABatchTheStoreRefusedIsNoPickup(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typedAt(1, h.clock.Add(-time.Hour)))
	h.begin(t)
	h.forget()
	h.store.writeFail = "disk full"

	// Act.
	h.readLine(t, path, 2, time.Second)
	h.sc.pickups.stateAll()

	// Assert: the failure is stated as it always was, and nothing was read.
	h.requireOnce(t, "store-write", "error")
	h.requireNone(t, "tail-pickup", "")
	h.requireNone(t, "pickup-burst", "")
	requireDelays(t, h, 0, 0)
}

// TestTheBootWalksPickupsAreTallied: during startup catch-up a pickup and a burst
// are leveled to debug and counted, and the first burst after it is news.
func TestTheBootWalksPickupsAreTallied(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.transcript(t, "sess-2", typed(1))
	h.sc.log.BeginCatchup(catchupOperations...)

	// Act.
	h.begin(t)

	// Assert.
	h.requireNone(t, "tail-pickup", "info")
	h.requireNone(t, "pickup-burst", "info")
	tallied := map[string]int{}
	for _, r := range h.opsAt(t, "catchup-summary", "info") {
		tallied[ctxString(t, r, "reason")] = ctxInt(t, r, "repeat_count")
	}
	if tallied["tail-pickup"] != 2 || tallied["pickup-burst"] != 2 {
		t.Fatalf("catch-up tallied %v, want both files' pickups and bursts", tallied)
	}
	h.readLine(t, path, 2, time.Second)
	h.sc.pickups.stateAll()
	h.requireOnce(t, "pickup-burst", "info")
}

func TestStatingAPathWithNoBurstStatesNothing(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})

	// Act.
	h.sc.pickups.state(filepath.Join(h.rootA, "never-read"))

	// Assert.
	h.requireNone(t, "pickup-burst", "")
}
