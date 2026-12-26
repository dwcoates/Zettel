package main

// loop_test.go — A FILE IS READ BECAUSE IT CHANGED. The kernel here is
// fakePaths, which a subject hands the changes to, and the clock is the
// harness's: nothing waits, and a turn is taken by calling it.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"zettel/shim-claude-sidecar/internal/stale"
	"zettel/shim-claude-sidecar/internal/storeclient/settlementtest"
)

// typed is a prompt a person typed, numbered so a subject can name it in what
// the store took.
func typed(n int) string {
	return fmt.Sprintf(`{"type":"user","uuid":"loop-p%d","isSidechain":false,"entrypoint":"cli",`+
		`"timestamp":"2026-08-29T12:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"line-%d"}]}}`, n, n)
}

const (
	// boundaryLine is a compaction boundary, the one record held until another
	// follows it, and summaryLine the record that settles it.
	boundaryLine = `{"type":"system","subtype":"compact_boundary","uuid":"loop-b1","isSidechain":false,` +
		`"timestamp":"2026-08-29T12:00:02.000Z","compactMetadata":{"trigger":"manual","preTokens":435029,"postTokens":8639,"durationMs":194511}}`
	summaryLine = `{"type":"user","uuid":"loop-s1","isCompactSummary":true,"isSidechain":false,` +
		`"timestamp":"2026-08-29T12:00:02.001Z","message":{"role":"user","content":"the story so far"}}`
)

var lineName = regexp.MustCompile(`line-\d+`)

// taken is every numbered prompt the store was handed, in the order it took
// them, each once per record that carries it.
func taken(t *testing.T, store *fakeStore) []string {
	t.Helper()
	out := []string{}
	for _, batch := range store.writes {
		for _, entry := range batch.GetEntries() {
			raw, err := protojson.Marshal(entry)
			if err != nil {
				t.Fatalf("spelling a stored entry: %v", err)
			}
			names := lineName.FindAllString(string(raw), -1)
			slices.Sort(names)
			out = append(out, slices.Compact(names)...)
		}
	}
	return out
}

// requireTaken fails unless the store took exactly these prompts, in order.
func requireTaken(t *testing.T, store *fakeStore, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := taken(t, store); !slices.Equal(got, want) {
		t.Fatalf("the store took %v, want %v", got, want)
	}
}

// add appends lines to a file, each whole.
func (h *harness) add(t testing.TB, path string, lines ...string) {
	t.Helper()
	h.addRaw(t, path, strings.Join(lines, "\n")+"\n")
}

// addRaw appends exactly text.
func (h *harness) addRaw(t testing.TB, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	if _, err := file.WriteString(text); err != nil {
		t.Fatalf("appending to %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("closing %s: %v", path, err)
	}
}

// begin starts production and takes turns until none is due.
func (h *harness) begin(t testing.TB) {
	t.Helper()
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.settle(t)
}

// settle takes the turns that are due now, as Run does, and fails if they never
// end: a loop with nothing to do that finds more to do uses a whole core.
func (h *harness) settle(t testing.TB) {
	t.Helper()
	const bound = 50
	for range bound {
		h.sc.turn()
		if h.sc.untilNext() > 0 {
			return
		}
	}
	t.Fatalf("a turn was still due after %d of them", bound)
}

// forget empties what the store and the log were handed so far.
func (h *harness) forget() {
	h.store.writes, h.store.shapes, h.store.writeCalls = nil, nil, 0
	h.logs.Reset()
}

func TestAReportedFileIsReadOnTheTurnThatTakesTheReport(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()

	// Act: no time passes.
	h.add(t, path, typed(2))
	h.report(t, path)
	h.sc.turn()

	// Assert.
	requireTaken(t, h.store, "line-2")
}

func TestAFileNothingReportedIsNotRead(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	h.add(t, path, typed(2))

	// Act: every look up to the rescan.
	for range 29 {
		h.advance(lookInterval)
		h.settle(t)
	}

	// Assert: that is what makes an idle minute cost nothing.
	requireTaken(t, h.store)
}

// TestNoLineIsLostBetweenTheWatchAndTheFirstRead puts a line on each side of the
// moment a file is registered with the kernel. One before it is in the file that
// is read afterwards, and one after the read is reported.
func TestNoLineIsLostBetweenTheWatchAndTheFirstRead(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.paths.onAdd = func(added string) {
		if added == path {
			h.add(t, path, typed(2))
		}
	}

	// Act: the file grows as it is registered, and again once it was read.
	h.begin(t)
	h.add(t, path, typed(3))
	h.report(t, path)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-1", "line-2", "line-3")
}

// TestAPathIsWatchedBeforeItIsRead pins the order that makes the subject above
// true for every file: whatever the store is handed came from a file the kernel
// was already reporting.
func TestAPathIsWatchedBeforeItIsRead(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	if len(h.store.writes) != 0 {
		t.Fatal("a file was read before the kernel was asked about it")
	}

	// Act.
	h.sc.watchPaths()

	// Assert.
	if !h.paths.watching[path] {
		t.Fatalf("watching %v, want %s among them", h.paths.watching, path)
	}
}

func TestAReplacedFileIsReadFromItsStart(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()

	// Act: another file takes the name.
	h.write(t, path+".new", typed(2)+"\n"+typed(3)+"\n")
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.report(t, path)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2", "line-3")
}

func TestATruncatedFileIsReadFromItsStart(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1), typed(2))
	h.begin(t)
	h.forget()

	// Act: the same file, cut short and written again.
	h.write(t, path, typed(3)+"\n")
	h.report(t, path)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-3")
}

// TestADirectoryMadeAndFilledAtOnceIsReadWhole is a new session's first moment:
// its project directory and its transcript are both there before anything of
// either could be watched, and only the projects root is reported.
func TestADirectoryMadeAndFilledAtOnceIsReadWhole(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	projects := normalized(projectsRoot(t, h))
	h.begin(t)

	// Act.
	path := h.transcript(t, "sess-1", typed(1), typed(2))
	h.report(t, projects)
	h.sc.turn()

	// Assert: it was read on that turn, and the directory is watched for the next.
	requireTaken(t, h.store, "line-1", "line-2")
	h.settle(t)
	for _, want := range []string{path, filepath.Dir(path)} {
		if !h.paths.watching[want] {
			t.Fatalf("%s is not watched", want)
		}
	}
}

func TestASessionThatStartsIsReadOnceItsRecordIsReported(t *testing.T) {
	// Arrange: a session no identity record names, so nothing reads it.
	h := newHarness(t, &fakeStore{})
	h.inactiveTranscript(t, "sess-new", typed(1))
	h.begin(t)
	requireTaken(t, h.store)
	root := filepath.Join(h.state, "shim")

	// Act: its shim takes its lock, writes its record, and the kernel says so.
	h.activate(t, "sess-new")
	h.report(t, root)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-1")
}

func TestARotationIsFollowedOnceItsLinkIsReported(t *testing.T) {
	// Arrange: a rotated transcript no link names, beside its conversation's
	// first, in a workspace whose links directory exists already.
	h := newHarness(t, &fakeStore{})
	recordedSibling(t, h)
	h.linkVendorSession(t, bookWorkspace, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", bookOriginal)
	path := h.inactiveTranscript(t, bookRotated, caveatLine, clearLine, localLine, typed(1))
	h.begin(t)
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("the rotated transcript is read before any record names its book")
	}

	// Act: only the links directory changes.
	h.linkVendorSession(t, bookWorkspace, bookRotated, bookOriginal)
	h.report(t, filepath.Join(h.state, "shim", bookWorkspace, linksDir))
	h.settle(t)

	// Assert.
	if n := writesUnderBook(h.store, bookOriginal); n == 0 {
		t.Fatal("the rotated transcript was not read into its conversation's book")
	}
	if n := writesUnderBook(h.store, bookRotated); n != 0 {
		t.Fatalf("%d batch(es) booked it under its own id", n)
	}
}

func TestATranscriptWithNoCWDIsReadOnceTheRecordWithOneIsReported(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.unresolvableTranscript(t, "90000000-0000-4000-8000-000000000008")
	h.begin(t)
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("a transcript with no cwd is read with no workspace to attribute it to")
	}

	// Act.
	h.add(t, path, `{"cwd":"/work/repo","type":"user"}`, typed(1))
	h.report(t, path)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-1")
	if len(h.sc.awaitingCWD) != 0 {
		t.Fatalf("still waiting for a cwd in %v", h.sc.awaitingCWD)
	}
}

// TestASubagentsTranscriptIsReadOnceItsMetaFileIsThere covers both reports the
// meta file can arrive as, neither of which warns anybody.
func TestASubagentsTranscriptIsReadOnceItsMetaFileIsThere(t *testing.T) {
	tests := []struct {
		name   string
		report func(path string) string
	}{
		{name: "the directory is reported", report: filepath.Dir},
		{name: "the meta file is reported, as one half written before", report: func(path string) string {
			return strings.TrimSuffix(path, ".jsonl") + ".meta.json"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the transcript is found with a meta file that says nothing
			// yet.
			h := newHarness(t, &fakeStore{})
			h.transcript(t, "sess-1", promptLine)
			h.subagentTranscript(t, "sess-1", "a0", promptLine)
			h.begin(t)
			dir := filepath.Join(h.rootA, "projects", "proj", "sess-1", "subagents")
			path, meta := filepath.Join(dir, "agent-a1.jsonl"), filepath.Join(dir, "agent-a1.meta.json")
			h.write(t, meta, "")
			h.write(t, path, typed(1)+"\n")
			h.report(t, normalized(dir))
			h.settle(t)
			h.store.writes = nil

			// Act.
			h.write(t, meta, `{"agentType":"general-purpose","description":"probe","toolUseId":"toolu_a1","spawnDepth":1}`)
			h.report(t, tt.report(normalized(path)))
			h.settle(t)

			// Assert.
			requireTaken(t, h.store, "line-1")
			for _, level := range []string{"warn", "error"} {
				h.requireNone(t, "discover-meta", level)
			}
		})
	}
}

func TestASubagentStillWithoutItsMetaFileIsStatedAtTheNextLook(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-1", promptLine)
	h.subagentTranscript(t, "sess-1", "a0", promptLine)
	h.begin(t)
	dir := filepath.Join(h.rootA, "projects", "proj", "sess-1", "subagents")
	h.write(t, filepath.Join(dir, "agent-a1.jsonl"), typed(1)+"\n")
	h.report(t, normalized(dir))
	h.settle(t)
	h.requireNone(t, "discover-meta", "warn")

	// Act.
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	h.requireOnce(t, "discover-meta", "warn")
}

func TestASpoolIsReadOnTheTurnThatClaimsIt(t *testing.T) {
	// Arrange: a spool nobody claims, so nothing reads it.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "work\n")
	h.begin(t)
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("an unclaimed spool is read")
	}

	// Act.
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.turn()

	// Assert.
	if len(tailsOf(h.store)) == 0 {
		t.Fatal("the claimed spool's output did not reach the store on the turn after its claim")
	}
}

func TestAClaimedSpoolThatCannotBeExaminedIsStated(t *testing.T) {
	// Arrange: a spool in a directory that may not be searched.
	h := newHarness(t, &fakeStore{})
	h.begin(t)
	spool := filepath.Join(h.base, "closed", "b1.output")
	h.write(t, spool, "")
	h.unlistable(t, filepath.Dir(spool))

	// Act.
	h.sc.offerSpool("b1", spool)

	// Assert.
	if rec := h.requireOnce(t, "spool-claim", "warn"); !strings.Contains(rec.Message, "could not be read") {
		t.Fatalf("the record says %q, want that the spool could not be examined", rec.Message)
	}
	if len(h.sc.offered) != 0 {
		t.Fatalf("offered = %v, want nothing", h.sc.offered)
	}
}

func TestAClaimedSpoolThatIsNotThereIsNotOffered(t *testing.T) {
	for name, output := range map[string]string{
		"nothing is at the path":  filepath.Join("nowhere", "b1.output"),
		"its directory is a file": filepath.Join("plain", "b1.output"),
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			h.begin(t)
			h.write(t, filepath.Join(h.base, "plain"), "")

			// Act.
			h.sc.offerSpool("b1", filepath.Join(h.base, output))

			// Assert: it is found as it is made, so nothing is said.
			h.requireNone(t, "spool-claim", "warn")
			if len(h.sc.offered) != 0 {
				t.Fatalf("offered = %v, want nothing", h.sc.offered)
			}
		})
	}
}

func TestANotifiedShellEndsOnTheTurnThatReportsIt(t *testing.T) {
	// Arrange: a detached shell's spool, read to its end.
	h := newHarness(t, &fakeStore{})
	h.spoolFile(t, "b1", "work\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", true, "/workspace", "workspace-id", "session-1", noLaunch)
	h.begin(t)
	h.forget()

	// Act: the notification comes, and the spool is never written again.
	h.sc.ShellConcluded("b1", "completed", h.clock.UnixMilli())
	h.settle(t)

	// Assert.
	ended := false
	for _, batch := range h.store.writes {
		for _, entry := range batch.GetEntries() {
			if _, terminal := settlementtest.EndedBy(entry); terminal {
				ended = true
			}
		}
	}
	if !ended {
		t.Fatal("the notified run's terminal was not written until something else read its spool")
	}
}

// slowStore makes every write take a fixed time of the harness's clock.
func slowStore(h *harness, took time.Duration) {
	h.store.onWrite = func() { h.advance(took) }
}

// TestABurstIsReadAtOnceAndThenSpaced pins the bound on a file written without
// rest: its first line is read at once, and the rest no sooner than writeSpacing
// times as long as the write took.
func TestABurstIsReadAtOnceAndThenSpaced(t *testing.T) {
	// Arrange.
	const took = 10 * time.Millisecond
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	slowStore(h, took)

	// Act: a line is read, and the writer goes on.
	h.add(t, path, typed(2))
	h.report(t, path)
	h.sc.turn()
	requireTaken(t, h.store, "line-2")
	h.add(t, path, typed(3), typed(4))

	// Assert: the writer wakes nobody meanwhile, and the file is due then.
	if h.paths.watching[path] {
		t.Fatal("a file that waits its turn is still reported")
	}
	if got := h.sc.untilNext(); got != writeSpacing*took {
		t.Fatalf("the next turn is due in %s, want %s", got, writeSpacing*took)
	}
	h.advance(writeSpacing*took - time.Nanosecond)
	h.sc.turn()
	requireTaken(t, h.store, "line-2")
	h.advance(time.Nanosecond)
	h.sc.turn()
	requireTaken(t, h.store, "line-2", "line-3", "line-4")
}

// TestASlowWriteHoldsTheNextLineBackNoLongerThanTheLook pins the ceiling: a
// store busy with others answers one batch after five seconds, and the line
// after that batch is not held back for twenty.
func TestASlowWriteHoldsTheNextLineBackNoLongerThanTheLook(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	slowStore(h, 5*time.Second)
	h.add(t, path, typed(2))
	h.report(t, path)
	h.settle(t)
	h.add(t, path, typed(3))

	// Act.
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2", "line-3")
}

func TestRest(t *testing.T) {
	tests := []struct {
		name string
		took time.Duration
		want time.Duration
	}{
		{name: "no time at all", took: 0, want: 0},
		{name: "a quick piece of work", took: 10 * time.Millisecond, want: 40 * time.Millisecond},
		{name: "the longest that is rested from in full", took: lookInterval / writeSpacing, want: lookInterval},
		{name: "a slow one", took: 5 * time.Second, want: lookInterval},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := rest(tt.took)

			// Assert.
			if got != tt.want {
				t.Fatalf("rest(%s) = %s, want %s", tt.took, got, tt.want)
			}
		})
	}
}

func TestAFileThatWaitedItsTurnIsReportedAgain(t *testing.T) {
	// Arrange: a burst is over, with nothing written during its last wait.
	const took = 10 * time.Millisecond
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	slowStore(h, took)
	h.add(t, path, typed(2))
	h.report(t, path)
	h.settle(t)
	h.advance(writeSpacing * took)

	// Act.
	h.settle(t)

	// Assert: it is reported, and nothing more is due of it.
	if !h.paths.watching[path] {
		t.Fatal("the file's reports were never taken up again")
	}
	if at, reads := h.sc.watchers[path].due(); reads {
		t.Fatalf("the file is still due at %s with nothing to read", at)
	}
}

func TestOneFilesBurstHoldsNoOtherBack(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	busy := h.transcript(t, "sess-busy", typed(1))
	quiet := h.transcript(t, "sess-quiet", typed(2))
	h.begin(t)
	slowStore(h, 10*time.Millisecond)
	h.add(t, busy, typed(3))
	h.report(t, busy)
	h.settle(t)
	h.forget()

	// Act.
	h.add(t, quiet, typed(4))
	h.report(t, quiet)
	h.sc.turn()

	// Assert.
	requireTaken(t, h.store, "line-4")
}

func TestTheFileReadLongestAgoIsReadFirst(t *testing.T) {
	// Arrange: two files, the one whose name sorts first read last.
	h := newHarness(t, &fakeStore{})
	a := h.transcript(t, "sess-a", typed(1))
	b := h.transcript(t, "sess-b", typed(2))
	h.begin(t)
	h.add(t, a, typed(3))
	h.report(t, a)
	h.settle(t)
	h.forget()

	// Act.
	h.add(t, a, typed(4))
	h.add(t, b, typed(5))
	h.report(t, a, b)
	h.sc.turn()

	// Assert.
	requireTaken(t, h.store, "line-5", "line-4")
}

func TestAReportEndsTheWalksTurn(t *testing.T) {
	// Arrange: three files never read, and a report already waiting.
	h := newHarness(t, &fakeStore{})
	for i, session := range []string{"s1", "s2", "s3"} {
		h.transcript(t, session, typed(i+1))
	}
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.watchPaths()
	h.report(t, normalized(filepath.Join(h.rootA, "projects")))

	// Act.
	h.readTurn()

	// Assert: one batch, so a machine that is never quiet still gets on with it.
	if got := len(h.store.writes); got != 1 {
		t.Fatalf("the walk wrote %d batch(es) with a report waiting, want exactly one", got)
	}
}

// heldBoundary arranges a transcript whose last record is held for one that has
// not been written.
func heldBoundary(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1), boundaryLine)
	h.begin(t)
	if h.sc.watchers[path].redeliverAt.IsZero() {
		t.Fatal("the boundary is not held; the subject needs it to be")
	}
	h.forget()
	return h, path
}

// TestAHeldRecordWaitsForWhatFollowsIt pins both ends of a hold: the record that
// settles it has it read at once, and one lookInterval without any has it read
// as it stands.
func TestAHeldRecordWaitsForWhatFollowsIt(t *testing.T) {
	tests := []struct {
		name      string
		act       func(t *testing.T, h *harness, path string)
		wantWrite bool
	}{
		{name: "nothing happens", act: func(t *testing.T, h *harness, _ string) { h.settle(t) }},
		{name: "the file is reported with nothing new in it", act: func(t *testing.T, h *harness, path string) {
			h.report(t, path)
			h.settle(t)
		}},
		{name: "half a record follows", act: func(t *testing.T, h *harness, path string) {
			h.addRaw(t, path, summaryLine[:20])
			h.report(t, path)
			h.settle(t)
		}},
		{name: "the record that settles it follows", wantWrite: true, act: func(t *testing.T, h *harness, path string) {
			h.add(t, path, summaryLine)
			h.report(t, path)
			h.settle(t)
		}},
		{name: "just short of a second passes", act: func(t *testing.T, h *harness, _ string) {
			h.advance(lookInterval - time.Nanosecond)
			h.settle(t)
		}},
		{name: "a second passes", wantWrite: true, act: func(t *testing.T, h *harness, _ string) {
			h.advance(lookInterval)
			h.settle(t)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h, path := heldBoundary(t)

			// Act.
			tt.act(t, h, path)

			// Assert.
			if got := len(h.store.writes) > 0; got != tt.wantWrite {
				t.Fatalf("the held record was written = %v, want %v", got, tt.wantWrite)
			}
			if held := !h.sc.watchers[path].redeliverAt.IsZero(); held == tt.wantWrite {
				t.Fatalf("the record is still held = %v after it was written = %v", held, tt.wantWrite)
			}
		})
	}
}

func TestARefusedPathIsReadAtEveryLook(t *testing.T) {
	// Arrange: the kernel will not watch the file.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.paths.refuse[path] = syscall.EMFILE
	h.begin(t)
	requireTaken(t, h.store, "line-1")

	// Act.
	h.add(t, path, typed(2))
	h.settle(t)
	requireTaken(t, h.store, "line-1")
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-1", "line-2")
	h.requireOnce(t, "path-watch", "error")
}

func TestARefusedDirectoryIsLookedAtByItsMtime(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	projects := normalized(projectsRoot(t, h))
	h.paths.refuse[projects] = syscall.EMFILE
	h.begin(t)

	// Act.
	h.transcript(t, "sess-1", typed(1))
	bumpProjectDir(t, projects)
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-1")
}

func TestWithNoKernelWatchAtAllEverythingIsLookedAt(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.openFails = syscall.ENFILE
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)

	// Act: a line while there is none, and one after the kernel answers again.
	h.add(t, path, typed(2))
	h.advance(lookInterval)
	h.settle(t)
	requireTaken(t, h.store, "line-1", "line-2")
	h.openFails = nil
	h.advance(lookInterval)
	h.settle(t)
	h.add(t, path, typed(3))
	h.report(t, path)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-1", "line-2", "line-3")
	h.requireOnce(t, "path-watch", "error")
}

func TestAPathTheKernelGaveUpIsLookedAtUntilItIsWatchedAgain(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()

	// Act: the file was replaced and could not be opened again.
	h.gaveUp(path, syscall.EMFILE)
	h.settle(t)
	h.add(t, path, typed(2))
	h.advance(lookInterval)
	h.settle(t)

	// Assert: it was read then, and is watched from then on.
	requireTaken(t, h.store, "line-2")
	h.requireOnce(t, "path-watch", "error")
	if !h.paths.watching[path] {
		t.Fatal("the path is not watched again")
	}
}

// TestTheRescanTellsOnAnUnreportedChange pins the check on the events: a line
// the kernel said nothing of is read by the rescan, and the silence is warned of
// a second later, once, unless the report comes after all.
func TestTheRescanTellsOnAnUnreportedChange(t *testing.T) {
	tests := []struct {
		name string
		late bool // the report comes, after the rescan found the change
		want int
	}{
		{name: "the report never comes", want: 1},
		{name: "the report was only on its way", late: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			path := h.transcript(t, "sess-1", typed(1))
			h.begin(t)
			h.forget()
			h.add(t, path, typed(2))

			// Act.
			h.advance(h.sc.options.RescanInterval)
			h.settle(t)
			requireTaken(t, h.store, "line-2")
			h.requireNone(t, "path-watch", "warn")
			if tt.late {
				h.report(t, path)
				h.settle(t)
			}
			for range 2 {
				h.advance(lookInterval)
				h.settle(t)
			}

			// Assert.
			warned := h.opsAt(t, "path-watch", "warn")
			if len(warned) != tt.want {
				t.Fatalf("path-watch warnings = %+v, want %d", warned, tt.want)
			}
			if tt.want == 1 && ctxString(t, warned[0], "path") != path {
				t.Fatalf("the warning names %q, want %q", ctxString(t, warned[0], "path"), path)
			}
			if !h.paths.watching[path] {
				t.Fatal("the path is not watched any more")
			}
		})
	}
}

// TestAPausedPathsMissedChangeIsStatedOnceItCouldBeReported: a path is paused
// between two reads of a burst, so its silence then is not the kernel's.
func TestAPausedPathsMissedChangeIsStatedOnceItCouldBeReported(t *testing.T) {
	// Arrange: a change the rescan found, on a path paused since.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.sc.missed[path] = h.clock
	h.sc.paths.pause(path)
	h.advance(lookInterval)

	// Act: a look while it is paused, and one after.
	h.settle(t)
	h.requireNone(t, "path-watch", "warn")
	h.sc.paths.resume(path)
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	h.requireOnce(t, "path-watch", "warn")
}

// TestAFileReadToCheckItsReportsIsNotPaused: a report still on its way would be
// dropped by the pause (inotify), and the kernel blamed for it.
func TestAFileReadToCheckItsReportsIsNotPaused(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	slowStore(h, 10*time.Millisecond)
	h.add(t, path, typed(2))

	// Act.
	h.advance(h.sc.options.RescanInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
	if !h.paths.watching[path] {
		t.Fatal("the file's reports are paused while the kernel is asked for one")
	}
}

// TestAFileWhoseReportIsAwaitedIsNotPaused: a long read asks about the reports
// with its first batch, and its later batches must not drop the answer.
func TestAFileWhoseReportIsAwaitedIsNotPaused(t *testing.T) {
	// Arrange: a change the rescan found, whose report is on its way.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	slowStore(h, 10*time.Millisecond)
	h.sc.missed[path] = h.clock
	h.add(t, path, typed(2))

	// Act: the rest of the file is read.
	h.sc.noteChange(path, false)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
	if !h.paths.watching[path] {
		t.Fatal("the file's reports are paused while one is awaited")
	}
}

func TestTheRescanTellsOnAnUnreportedFile(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	projects := projectsRoot(t, h)
	first := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	h.transcript(t, "sess-2", typed(2))
	bumpProjectDir(t, filepath.Join(projects, "proj"))

	// Act.
	h.advance(h.sc.options.RescanInterval)
	h.settle(t)
	requireTaken(t, h.store, "line-2")
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	rec := h.requireOnce(t, "path-watch", "warn")
	if got, want := ctxString(t, rec, "path"), filepath.Dir(first); got != want {
		t.Fatalf("the warning names %q, want the directory %q", got, want)
	}
}

func TestAQuietRescanTellsOnNothing(t *testing.T) {
	// Arrange: every kind of file a rescan checks, each reported when it changed:
	// a held record's redelivery moves a cursor with nothing written.
	h, path := heldBoundary(t)
	h.spoolFile(t, "b1", "work\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.settle(t)
	h.add(t, path, typed(2))
	h.report(t, path)
	h.settle(t)

	// Act: three rescans, with every look between them.
	for range 91 {
		h.advance(lookInterval)
		h.settle(t)
	}

	// Assert.
	h.requireNone(t, "path-watch", "warn")
}

// TestAReportIsReadBetweenTheRescansSteps pins what keeps a rescan of seconds
// from holding a line back: whatever is reported while it runs is read before
// its next step, not after its last.
func TestAReportIsReadBetweenTheRescansSteps(t *testing.T) {
	// Arrange: a line is reported as the rescan begins, and each write it leads
	// to has the next file's line reported.
	h := newHarness(t, &fakeStore{})
	h.sc.watchChunk = 1
	paths := []string{
		h.transcript(t, "sess-1", typed(1)),
		h.transcript(t, "sess-2", typed(2)),
		h.transcript(t, "sess-3", typed(3)),
	}
	h.begin(t)
	h.forget()
	next := 0
	writeNext := func() {
		if next < len(paths) {
			h.add(t, paths[next], typed(11+next))
			h.report(t, paths[next])
			next++
		}
	}
	h.store.onWrite = writeNext
	writeNext()

	// Act: the rescan alone, not the turn's own reading.
	h.sc.rescan()

	// Assert.
	requireTaken(t, h.store, "line-11", "line-12", "line-13")
}

func TestARescanEndsWhereAReportFindsTheStoreGone(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.add(t, path, typed(2))
	h.report(t, path)
	h.store.writeFail = "disk full"

	// Act.
	h.sc.rescan()

	// Assert: production is suspended, and nothing was built after that.
	if h.sc.cursors != nil {
		t.Fatal("production goes on after a write the store refused")
	}
	if len(h.sc.watchers) != 0 {
		t.Fatalf("%d file(s) are watched with no cursors behind them", len(h.sc.watchers))
	}
}

func TestASuspendedLoopWaitsForItsNextAttempt(t *testing.T) {
	// Arrange: the store goes away under a write.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.store.writeFail, h.store.cursorsFail = "disk full", "disk full"
	h.add(t, path, typed(2))
	h.report(t, path)

	// Act.
	h.settle(t)

	// Assert: one attempt was made at once, and the next waits its rung.
	if got := h.sc.untilNext(); got != recoverBackoffMin {
		t.Fatalf("the next turn is due in %s, want the ladder's first rung %s", got, recoverBackoffMin)
	}
	h.store.writeFail, h.store.cursorsFail = "", ""
	h.store.writes = nil
	h.advance(recoverBackoffMin)
	h.settle(t)
	if got := taken(t, h.store); !slices.Contains(got, "line-2") {
		t.Fatalf("the store took %v after it came back, want line-2 among it", got)
	}
}

// TestAStoreThatRefusesEveryWriteIsRetriedOnTheLadder is a store whose disk is
// full: it answers its cursors every time, so only a write it accepts says that
// it is back.
func TestAStoreThatRefusesEveryWriteIsRetriedOnTheLadder(t *testing.T) {
	tests := []struct {
		name string
		// arrange leaves "line-2" for the store to refuse.
		arrange func(t *testing.T, h *harness)
	}{
		{name: "from boot", arrange: func(t *testing.T, h *harness) {
			h.transcript(t, "sess-1", typed(2))
			// The process was built on the machine's clock.
			h.sc.nextAttemptAt = h.clock
		}},
		{name: "in steady state", arrange: func(t *testing.T, h *harness) {
			path := h.transcript(t, "sess-1", typed(1))
			h.begin(t)
			h.add(t, path, typed(2))
			h.report(t, path)
		}},
		{name: "a file being re-derived", arrange: func(t *testing.T, h *harness) {
			healingTranscript(t, h, "sess-1", typed(2))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			tt.arrange(t, h)
			h.forget()
			h.store.writeFail = "disk full"

			// Act: one attempt at once, and then one a rung.
			h.settle(t)
			for rung := recoverBackoffMin; rung < recoverBackoffMax; rung = nextBackoff(rung, recoverBackoffMin, recoverBackoffMax) {
				if got := h.sc.untilNext(); got != rung {
					t.Fatalf("the next attempt is due in %s, want %s", got, rung)
				}
				h.advance(rung)
				before := h.store.writeCalls
				h.settle(t)
				if got := h.store.writeCalls - before; got != 1 {
					t.Fatalf("the attempt offered the store %d batch(es), want the one it refuses", got)
				}
			}

			// Assert: it is one outage, still open, and it ends when the store takes
			// the line.
			if got := h.sc.untilNext(); got != recoverBackoffMax {
				t.Fatalf("the next attempt is due in %s, want the ceiling %s", got, recoverBackoffMax)
			}
			if got := h.opsAt(t, "production-suspended", "warn"); len(got) > 1 {
				t.Fatalf("one outage was stated %d times", len(got))
			}
			h.requireOnce(t, "recover-cursors", "error")
			h.requireNone(t, "production-resumed", "")
			h.store.writeFail, h.store.writes = "", nil
			h.advance(recoverBackoffMax)
			h.settle(t)
			if got := taken(t, h.store); !slices.Contains(got, "line-2") {
				t.Fatalf("the store took %v once it accepted writes, want line-2 among it", got)
			}
			h.requireOnce(t, "production-resumed", "info")
		})
	}
}

// TestARefusedReDerivationClimbsTheLadder: its next step is spaced by how long
// the last one took, so a turn comes to rest before the store is offered the
// batch again.
func TestARefusedReDerivationClimbsTheLadder(t *testing.T) {
	// Arrange: every write takes a while, and is refused.
	h := newHarness(t, &fakeStore{writeFail: "disk full"})
	h.store.onWrite = func() { h.advance(100 * time.Millisecond) }
	healingTranscript(t, h, "sess-1", typed(2))
	began := h.clock

	// Act.
	h.settle(t)
	for h.clock.Sub(began) < time.Minute {
		h.advance(h.sc.untilNext())
		h.settle(t)
	}

	// Assert: a minute holds the two first attempts, the six rungs below the
	// ceiling (15.75s) and four at it.
	if got := h.store.writeCalls; got < 3 || got > 13 {
		t.Fatalf("the store was offered the batch %d times in a minute, want the ladder's dozen", got)
	}
	h.requireOnce(t, "production-suspended", "warn")
	h.requireNone(t, "production-resumed", "")
	h.store.writeFail = ""
	h.advance(recoverBackoffMax)
	h.settle(t)
	h.advance(time.Second)
	h.settle(t)
	h.requireOnce(t, "production-resumed", "info")
}

func TestAnOutageAfterAnAcceptedWriteIsANewOne(t *testing.T) {
	// Arrange: the store refuses one write and takes the retry.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	refuse := func(line int) {
		h.store.writeFail = "disk full"
		h.add(t, path, typed(line))
		h.report(t, path)
		h.sc.turn()
	}
	refuse(2)
	h.store.writeFail = ""
	h.settle(t)

	// Act.
	refuse(3)

	// Assert: it is stated, and retried at once.
	if got := h.opsAt(t, "production-suspended", "warn"); len(got) != 2 {
		t.Fatalf("two outages were stated %d times, want twice", len(got))
	}
	if got := h.sc.untilNext(); got != 0 {
		t.Fatalf("the first attempt of a new outage is due in %s, want at once", got)
	}
}

func TestAnOutageStandsWhileAnythingIsStillOwedToTheStore(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness, w *watched)
		want    bool
	}{
		{name: "nothing is owed", arrange: func(*harness, *watched) {}, want: false},
		{name: "a file is still to be read", arrange: func(_ *harness, w *watched) { w.changed = true }, want: true},
		{name: "a write failed and nothing is due", arrange: func(h *harness, _ *watched) { h.sc.writeRefused = true }, want: true},
		{name: "production is suspended", arrange: func(h *harness, _ *watched) {
			h.sc.cursors, h.sc.nextAttemptAt = nil, h.clock.Add(time.Minute)
		}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a cycle at rest that recovered its cursors in an outage.
			h := newHarness(t, &fakeStore{})
			path := h.transcript(t, "sess-1", typed(1))
			h.begin(t)
			h.sc.outageOpen = true
			tt.arrange(h, h.sc.watchers[path])

			// Act.
			h.sc.noteAtRest()

			// Assert.
			if h.sc.outageOpen != tt.want {
				t.Fatalf("the outage is open = %t, want %t", h.sc.outageOpen, tt.want)
			}
		})
	}
}

func TestAVanishedFileIsTriedOnceASecond(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.gaveUp(path, fs.ErrNotExist)

	// Act: the loop comes to rest without it, and it comes back.
	h.settle(t)
	h.advance(lookInterval)
	h.settle(t)
	h.requireOnce(t, "file-vanished", "info")
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.add(t, path, typed(2))
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
}

// TestAnUnparkedFileIsReadOnTheTurnThatUnparksIt: the read that parked the file
// used its report up, and the link that un-parks it is a report of another path.
func TestAFileThatStaysGoneIsNoLongerTried(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.gaveUp(path, fs.ErrNotExist)
	h.settle(t)

	// Act: it is tried twice.
	for range 2 {
		h.advance(lookInterval)
		h.settle(t)
	}

	// Assert: nothing is due before the rescan, and it is stated once.
	if _, watched := h.sc.watchers[path]; watched || !h.sc.nextLook.IsZero() {
		t.Fatalf("watched = %v, next look %s, want neither", watched, h.sc.nextLook)
	}
	if got, want := h.sc.untilNext(), h.sc.nextRescan.Sub(h.clock); got != want {
		t.Fatalf("the next turn is due in %s, want the rescan's %s", got, want)
	}
	h.requireOnce(t, "file-vanished", "info")
	h.requireOnce(t, "watch-vanished", "debug")

	// Act: it comes back, with a line more.
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.add(t, path, typed(2))
	h.report(t, filepath.Dir(path))
	h.settle(t)

	// Assert.
	if got := taken(t, h.store); !slices.Contains(got, "line-2") {
		t.Fatalf("the store took %v, want the new line among them", got)
	}
}

// TestAFileThatReturnsIsFoundWhoeverFoundItGone: its directory is not looked at
// while it is away, so only whoever found it gone can have its name forgotten.
func TestAFileThatReturnsIsFoundWhoeverFoundItGone(t *testing.T) {
	const cwdless = "90000000-0000-4000-8000-000000000009"
	tests := []struct {
		name string
		// arrange answers a file the loop knows of. gone has it found missing.
		arrange func(t *testing.T, h *harness) string
		gone    func(t *testing.T, h *harness, path string)
	}{
		{
			name:    "a transcript that has no cwd yet",
			arrange: func(t *testing.T, h *harness) string { return h.unresolvableTranscript(t, cwdless) },
			gone: func(t *testing.T, h *harness, path string) {
				h.report(t, path)
				h.settle(t)
				h.requireOnce(t, "resolve-transcript-workspace", "info")
			},
		},
		{
			name:    "a transcript whose session has ended",
			arrange: func(t *testing.T, h *harness) string { return h.transcript(t, "sess-1", typed(1)) },
			gone: func(t *testing.T, h *harness, _ string) {
				h.release(t, workspaceKeyOf("sess-1"))
				h.report(t, h.lockPath("sess-1"))
			},
		},
		{
			name:    "a spool that was not claimed yet",
			arrange: func(t *testing.T, h *harness) string { return h.spoolFile(t, "b1", "work\n") },
			gone: func(_ *testing.T, h *harness, _ string) {
				h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
			},
		},
		{
			name: "a spool whose run was concluded lost",
			arrange: func(t *testing.T, h *harness) string {
				h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
				return h.spoolFile(t, "b1", "work\n")
			},
			gone: func(_ *testing.T, h *harness, path string) {
				h.sc.lostEntries([]stale.Lost{{Work: stale.Work{Path: path, TaskID: "b1"}, Reason: stale.ReasonFileVanished}})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			path := tt.arrange(t, h)
			h.begin(t)
			h.forget()
			if err := os.Rename(path, path+".away"); err != nil {
				t.Fatalf("rename: %v", err)
			}
			tt.gone(t, h, path)
			h.settle(t)
			if _, watched := h.sc.watchers[path]; watched {
				t.Fatal("the file is still watched, so this arrangement proves nothing")
			}

			// Act: it comes back, and its directory is first looked at then.
			if err := os.Rename(path+".away", path); err != nil {
				t.Fatalf("rename: %v", err)
			}
			h.add(t, path, `{"cwd":"/work/repo","type":"user"}`)
			h.report(t, filepath.Dir(path))
			h.settle(t)

			// Assert.
			if _, watched := h.sc.watchers[path]; !watched {
				t.Fatal("the file is not read before the next rescan")
			}
			h.requireNone(t, "path-watch", "warn")
		})
	}
}

// TestALostRunsFileThatIsBackIsOffered: it came back after it was last tried, and
// its directory was looked at while it was still watched.
func TestALostRunsFileThatIsBackIsOffered(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	spool := h.spoolFile(t, "b1", "work\n")
	h.begin(t)

	// Act.
	h.sc.lostEntries([]stale.Lost{{Work: stale.Work{Path: spool, TaskID: "b1"}, Reason: stale.ReasonFileVanished}})
	dropped := h.sc.watchers[spool] == nil
	h.settle(t)

	// Assert.
	if !dropped {
		t.Fatal("the lost run's tailer was kept")
	}
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("the file that is back is not read before the next rescan")
	}
}

func TestALostRunsFileThatCannotBeExaminedIsStated(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "work\n")
	h.unlistable(t, filepath.Dir(spool))

	// Act.
	h.sc.lostEntries([]stale.Lost{{Work: stale.Work{Path: spool, TaskID: "b1"}, Reason: stale.ReasonFileVanished}})

	// Assert.
	if got := ctxString(t, h.requireOnce(t, "lost-terminal-tailer-dropped", "warn"), "path"); got != spool {
		t.Fatalf("the record names %q, want %q", got, spool)
	}
	if len(h.sc.offered) != 0 {
		t.Fatalf("offered = %v, want nothing", h.sc.offered)
	}
}

// TestALinkThatLeadsNowhereBlamesNobody: every rescan offers it, finds its file
// gone and forgets it, and the directory it lies in never changes.
func TestALinkThatLeadsNowhereBlamesNobody(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := os.Symlink(path+".away", path); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	h.begin(t)
	if len(h.opsAt(t, "watch-vanished", "debug")) == 0 {
		t.Fatal("the link was not found gone, so this arrangement proves nothing")
	}

	// Act: two rescans, each with the look that would tell on what it found.
	for range 2 {
		h.advance(h.sc.options.RescanInterval)
		h.settle(t)
		h.advance(lookInterval)
		h.settle(t)
	}

	// Assert.
	h.requireNone(t, "path-watch", "warn")
}

func TestAGoneFileAnOpenRunWaitsOnIsStillTried(t *testing.T) {
	// Arrange: a claimed spool of a run that has not ended.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "work\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.begin(t)
	if err := os.Remove(spool); err != nil {
		t.Fatalf("remove: %v", err)
	}
	h.gaveUp(spool, fs.ErrNotExist)
	h.settle(t)

	// Act.
	for range 2 {
		h.advance(lookInterval)
		h.settle(t)
	}

	// Assert: only its reader can spell the run's end.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("the reader of a run that is still open was dropped")
	}
}

func TestAnUnparkedFileIsReadOnTheTurnThatUnparksIt(t *testing.T) {
	tests := []struct {
		name string
		// parked is how long the file stays parked.
		parked time.Duration
	}{
		{name: "the link lands at once"},
		{name: "the link lands after a rescan", parked: DefaultRescanInterval},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the store refuses a rotated transcript's lines as another
			// book's. Its workspace's links directory is there already.
			h := newHarness(t, &fakeStore{})
			h.linkVendorSession(t, bookWorkspace, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", bookOriginal)
			path := h.transcript(t, bookRotated, typed(1))
			h.begin(t)
			h.forget()
			h.store.writeFail = "would move the row from book " + bookOriginal + " to " + bookRotated
			h.store.writeInvalidField = "batch.entries[0].upsert_key"
			h.add(t, path, typed(2))
			h.report(t, path)
			h.sc.turn()
			if !h.sc.parked[path] {
				t.Fatal("precondition: the refusal did not park the file")
			}
			h.forget()
			h.store.writeFail, h.store.writeInvalidField = "", ""
			if tt.parked > 0 {
				h.advance(tt.parked)
				h.settle(t)
				requireTaken(t, h.store)
			}

			// Act: the shim's link lands, and nothing else changes.
			h.mintIdentity(t, bookWorkspace, bookOriginal)
			h.linkVendorSession(t, bookWorkspace, bookRotated, bookOriginal)
			h.report(t, filepath.Join(h.state, "shim", bookWorkspace, linksDir))
			h.settle(t)

			// Assert: it is read, and the kernel, which reported the bytes before
			// the file was parked, is not blamed for them.
			h.requireOnce(t, "identity-remap", "warn")
			requireTaken(t, h.store, "line-2")
			h.advance(h.sc.options.RescanInterval)
			h.settle(t)
			h.advance(lookInterval)
			h.settle(t)
			h.requireNone(t, "path-watch", "warn")
		})
	}
}

// TestADirectoryThatCouldNotBeReadIsLookedAtAgain: its one report is used up by
// the enumeration that failed, as every open does on a host out of descriptors.
func TestADirectoryThatCouldNotBeReadIsLookedAtAgain(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	dir := filepath.Dir(h.transcript(t, "sess-1", typed(1)))
	h.begin(t)
	h.forget()
	h.transcript(t, "sess-2", typed(2))
	h.unlistable(t, dir)
	h.report(t, dir)
	h.settle(t)
	requireTaken(t, h.store)

	// Act: it can be read again, and the kernel has nothing more to say.
	h.listable(t, dir)
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
}

// TestARescanFindingWhatAFailedLookOwesBlamesNobody: the kernel did report the
// directory, and it is still to be looked at when the rescan reads it.
func TestARescanFindingWhatAFailedLookOwesBlamesNobody(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	dir := filepath.Dir(h.transcript(t, "sess-1", typed(1)))
	h.begin(t)
	h.forget()
	h.transcript(t, "sess-2", typed(2))
	h.unlistable(t, dir)
	h.report(t, dir)
	h.settle(t)
	h.listable(t, dir)

	// Act: the rescan is due before the next look at everything.
	h.advance(h.sc.options.RescanInterval)
	h.settle(t)
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
	h.requireNone(t, "path-watch", "warn")
}

// TestAFileFoundBeforeARescanThatCouldNotReadItsDirectoryIsKept: the rescan
// answers the directory as it last knew it, without the file.
func TestAFileFoundBeforeARescanThatCouldNotReadItsDirectoryIsKept(t *testing.T) {
	// Arrange: a session's transcript is found before its record is.
	h := newHarness(t, &fakeStore{})
	dir := filepath.Dir(h.transcript(t, "sess-1", typed(1)))
	h.begin(t)
	h.inactiveTranscript(t, "sess-new", typed(2))
	h.report(t, dir)
	h.settle(t)
	h.forget()
	h.unlistable(t, dir)
	h.advance(h.sc.options.RescanInterval)
	h.settle(t)
	h.listable(t, dir)

	// Act.
	h.activate(t, "sess-new")
	h.report(t, filepath.Join(h.state, "shim"))
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
}

func TestIdentityRecordsThatCouldNotBeReadAreLookedAtAgain(t *testing.T) {
	tests := []struct {
		name string
		// refused is what cannot be read, below the new session's directory of
		// records, stated the operation and level that say so, and ended what
		// says it is over.
		refused       string
		stated, level string
		ended         string
	}{
		{name: "the root of them", refused: "..", stated: "identity-refresh", level: "error", ended: "the identity-record directories can be listed again"},
		{name: "the session's directory", refused: ".", stated: "identity-refresh", level: "warn", ended: "this directory of identity records can be read again"},
		{name: "the session's record", refused: "agent-id.json", stated: "identity-record", level: "warn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a session starts while its record cannot be read.
			h := newHarness(t, &fakeStore{})
			h.transcript(t, "sess-1", typed(1))
			h.inactiveTranscript(t, "sess-new", typed(2))
			h.begin(t)
			h.forget()
			root := filepath.Join(h.state, "shim")
			own := filepath.Join(root, h.activate(t, "sess-new"))
			refused := filepath.Join(own, tt.refused)
			h.unlistable(t, refused)
			h.report(t, root)
			h.settle(t)
			for range 2 {
				h.advance(lookInterval)
				h.settle(t)
			}
			requireTaken(t, h.store)

			// Act: it can be read again, and the kernel has nothing more to say.
			h.listable(t, refused)
			h.advance(lookInterval)
			h.settle(t)

			// Assert: the session is read, and its own directory is watched.
			requireTaken(t, h.store, "line-2")
			if !h.paths.watching[own] {
				t.Fatalf("%s is not watched", own)
			}
			// The refusal is on record once, however often it was met, and so is
			// its end.
			h.requireOnce(t, tt.stated, tt.level)
			ended := 0
			for _, r := range h.opsAt(t, tt.stated, "info") {
				if r.Message == tt.ended {
					ended++
				}
			}
			if tt.ended != "" && ended != 1 {
				t.Fatalf("the refusal's end is on record %d time(s), want once", ended)
			}
		})
	}
}

// unlistable has a directory or file refuse to be read, though it is there, until
// listable.
func (h *harness) unlistable(t testing.TB, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0o000 directory, so the refusal this subject needs cannot be staged")
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func (h *harness) listable(t testing.TB, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
}

func TestAParkedFileIsNeitherReadNorWatched(t *testing.T) {
	// Arrange: the store refuses the file's bytes for good.
	h := newHarness(t, &fakeStore{writeFail: "bad entry", writeInvalidField: "entries[0]"})
	path := h.transcript(t, "sess-1", typed(1))

	// Act.
	h.begin(t)
	calls := h.store.writeCalls
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	if calls != 1 || h.store.writeCalls != calls {
		t.Fatalf("the store was asked %d time(s) and then %d, want once", calls, h.store.writeCalls)
	}
	if _, watched := h.paths.watching[path]; watched {
		t.Fatal("a parked file is still watched")
	}
}

func TestTheNextTurnIsTheEarliestThingDue(t *testing.T) {
	at := func(h *harness, d time.Duration) time.Time { return h.clock.Add(d) }
	tests := []struct {
		name    string
		arrange func(h *harness, w *watched)
		want    time.Duration
	}{
		{name: "nothing is pending", arrange: func(*harness, *watched) {}, want: DefaultRescanInterval - 100*time.Millisecond},
		{name: "a look", arrange: func(h *harness, _ *watched) { h.sc.nextLook = at(h, 4*time.Millisecond) }, want: 4 * time.Millisecond},
		{name: "a lock to be asked about", arrange: func(h *harness, _ *watched) { h.sc.activeMoved = true }, want: 0},
		{name: "the rescan", arrange: func(h *harness, _ *watched) { h.sc.nextRescan = at(h, 5*time.Millisecond) }, want: 5 * time.Millisecond},
		{name: "the LOST sweep", arrange: func(h *harness, _ *watched) { h.sc.nextSweep = at(h, 6*time.Millisecond) }, want: 6 * time.Millisecond},
		{name: "a changed file", arrange: func(_ *harness, w *watched) { w.changed = true }, want: 0},
		{name: "a changed file held back", arrange: func(h *harness, w *watched) {
			w.changed, w.notBefore = true, at(h, 7*time.Millisecond)
		}, want: 7 * time.Millisecond},
		{name: "a held record", arrange: func(h *harness, w *watched) { w.redeliverAt = at(h, 8*time.Millisecond) }, want: 8 * time.Millisecond},
		{name: "a re-derivation held back", arrange: func(h *harness, w *watched) {
			w.changed, w.heal, h.sc.healNotBefore = true, &healState{}, at(h, 9*time.Millisecond)
		}, want: 9 * time.Millisecond},
		{name: "a changed directory held back", arrange: func(h *harness, _ *watched) {
			h.sc.dirs["/d"], h.sc.dirsNotBefore = true, at(h, 10*time.Millisecond)
		}, want: 10 * time.Millisecond},
		{name: "a changed record directory held back", arrange: func(h *harness, _ *watched) {
			h.sc.records["/r"], h.sc.recordsNotBefore = true, at(h, 11*time.Millisecond)
		}, want: 11 * time.Millisecond},
		{name: "an offered path", arrange: func(h *harness, _ *watched) { h.sc.offered["/p"] = true }, want: 0},
		{name: "a hold to decide again", arrange: func(h *harness, _ *watched) { h.sc.holdsMoved = true }, want: 0},
		{name: "a suspended loop's attempt", arrange: func(h *harness, _ *watched) {
			h.sc.cursors, h.sc.nextAttemptAt = nil, at(h, 12*time.Millisecond)
		}, want: 12 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a loop at rest, 100ms after its rescan.
			h := newHarness(t, &fakeStore{})
			path := h.transcript(t, "sess-1", typed(1))
			h.begin(t)
			h.advance(100 * time.Millisecond)
			tt.arrange(h, h.sc.watchers[path])

			// Act.
			got := h.sc.untilNext()

			// Assert.
			if got != tt.want {
				t.Fatalf("untilNext() = %s, want %s", got, tt.want)
			}
		})
	}
}

// TestTheLookIsArmedByWhatNeedsIt pins every reason there is for one, and that
// with none of them nothing is due before the rescan.
func TestTheLookIsArmedByWhatNeedsIt(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		want    bool
	}{
		{name: "nothing", arrange: func(*testing.T, *harness) {}},
		{name: "a path the kernel refused", want: true, arrange: func(t *testing.T, h *harness) {
			h.gaveUp(h.lockDir, syscall.EMFILE)
			h.sc.takeReports()
		}},
		{name: "a directory that could not be read", want: true, arrange: func(_ *testing.T, h *harness) { h.sc.again["/d"] = true }},
		{name: "a change nothing reported", want: true, arrange: func(_ *testing.T, h *harness) { h.sc.missed["/f"] = h.clock }},
		{name: "a transcript held as it was found", want: true, arrange: func(t *testing.T, h *harness) {
			path := filepath.Join(h.rootA, "projects", "proj", "sess-1", "subagents", "agent-a1.jsonl")
			h.write(t, path, typed(1)+"\n")
			h.sc.disc.LookAt(normalized(path))
		}},
		{name: "a rotation hold whose evidence could not be read", want: true, arrange: func(_ *testing.T, h *harness) { h.sc.rotationUnread["/t"] = true }},
		{name: "an identity record that could not be read", want: true, arrange: func(t *testing.T, h *harness) {
			h.unlistable(t, h.sc.recordsRoot())
			h.sc.identity.Reread(h.sc.recordsRoot())
		}},
		{name: "backfill requests that could not be read", want: true, arrange: func(_ *testing.T, h *harness) { h.sc.backfillFailure = "refused" }},
		{name: "a lock that could not be asked about", want: true, arrange: func(_ *testing.T, h *harness) {
			h.sc.lockFailures[h.lockPath("session-1")] = "refused"
		}},
		{name: "a lock still held when it was reported", want: true, arrange: func(_ *testing.T, h *harness) {
			h.sc.locks[h.lockPath("session-1")].doubted = true
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a loop at rest.
			h := newHarness(t, &fakeStore{})
			h.begin(t)
			tt.arrange(t, h)

			// Act.
			h.sc.armLook()
			first := h.sc.nextLook
			h.advance(lookInterval / 2)
			h.sc.armLook()

			// Assert: once armed it stays where it was.
			want := time.Time{}
			if tt.want {
				want = h.clock.Add(lookInterval / 2)
			}
			if !first.Equal(want) || !h.sc.nextLook.Equal(want) {
				t.Fatalf("the look is due at %v and then %v, want %v both times", first, h.sc.nextLook, want)
			}
		})
	}
}

func TestTheLookIsOffOnceNothingNeedsIt(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.begin(t)
	h.sc.nextLook = h.clock.Add(lookInterval)

	// Act.
	h.sc.armLook()

	// Assert.
	if !h.sc.nextLook.IsZero() {
		t.Fatalf("the look is due at %s, want none", h.sc.nextLook)
	}
	if got := h.sc.untilNext(); got != h.sc.options.RescanInterval {
		t.Fatalf("the next turn is due in %s, want the rescan's %s", got, h.sc.options.RescanInterval)
	}
}

// TestAFileOnItsWayToANewNameIsNoLoss: a watched file is gone and back within the
// second, and nobody is told that it vanished.
func TestAFileOnItsWayToANewNameIsNoLoss(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	h.forget()
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.gaveUp(path, fs.ErrNotExist)
	h.settle(t)

	// Act.
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.add(t, path, typed(2))
	h.report(t, filepath.Dir(path))
	h.advance(lookInterval)
	h.settle(t)

	// Assert.
	requireTaken(t, h.store, "line-2")
	h.requireNone(t, "file-vanished", "")
	if !h.paths.watching[path] {
		t.Fatal("the file is not watched again")
	}
}

func TestADirectoryThatIsGoneIsForgottenOnceReported(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	dir := filepath.Dir(h.inactiveTranscript(t, "sess-1", typed(1)))
	h.begin(t)
	if !h.sc.disc.IsCandidate(dir) {
		t.Fatal("the directory is no candidate, so this arrangement proves nothing")
	}

	// Act: no time passes.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing %s: %v", dir, err)
	}
	h.gaveUp(dir, fs.ErrNotExist)
	h.settle(t)

	// Assert.
	if h.sc.disc.IsCandidate(dir) {
		t.Fatal("a directory that is gone is still a candidate")
	}
}

func TestAReportWakesTheLoop(t *testing.T) {
	// Arrange: a loop at rest, whose clock never moves.
	store := &fakeStore{}
	h := newHarness(t, store)
	path := h.transcript(t, "sess-1", typed(1))
	h.begin(t)
	timers := h.drivesRPCs(t)
	wrote := make(chan struct{}, 1)
	store.onWrite = func() { wrote <- struct{}{} }
	stop := make(chan os.Signal, 1)
	returned := make(chan error, 1)
	go func() { returned <- h.sc.Run(stop) }()
	timers.AwaitArmed(h.sc.options.RescanInterval)

	// Act.
	h.add(t, path, typed(2))
	h.report(t, path)

	// Assert.
	select {
	case <-wrote:
	case err := <-returned:
		t.Fatalf("Run returned %v before it read the reported file", err)
	case <-time.After(2 * time.Second):
		t.Fatal("the reported file was not read within 2s; nothing but the report could have woken the loop")
	}
	stop <- syscall.SIGTERM
	if err := <-returned; err != nil {
		t.Fatalf("Run returned %v, want a clean shutdown", err)
	}
	if !h.paths.closed {
		t.Fatal("the kernel's path set was left open")
	}
}

func TestTheIdentityRecordDirectoriesThatCannotBeListedAreStated(t *testing.T) {
	// Arrange: the root of the records is a file.
	h := newHarness(t, &fakeStore{})
	h.begin(t)
	h.sc.options.StateDir = filepath.Join(h.base, "other")
	h.write(t, filepath.Join(h.sc.options.StateDir, "shim"), "")
	before := slices.Clone(h.sc.recordDirs)

	// Act.
	h.sc.listRecordDirs()

	// Assert: what was known stays watched.
	h.requireOnce(t, "identity-refresh", "error")
	if !slices.Equal(h.sc.recordDirs, before) {
		t.Fatalf("recordDirs = %v, want %v", h.sc.recordDirs, before)
	}
}

func TestTheIdentityRecordDirectories(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		want    []string // below <state>/shim
	}{
		{name: "none yet", arrange: func(t *testing.T, h *harness) {
			if err := os.RemoveAll(filepath.Join(h.state, "shim")); err != nil {
				t.Fatalf("removing the records: %v", err)
			}
		}, want: []string{"."}},
		{name: "a workspace that never rotated", arrange: func(*testing.T, *harness) {},
			want: []string{".", workspaceKeyOf("session-1")}},
		{name: "a workspace with links, and a stray file", arrange: func(t *testing.T, h *harness) {
			h.linkVendorSession(t, workspaceKeyOf("session-1"), bookRotated, "session-1")
			h.write(t, filepath.Join(h.state, "shim", "stray"), "")
		}, want: []string{".", workspaceKeyOf("session-1"), filepath.Join(workspaceKeyOf("session-1"), linksDir)}},
		{name: "a workspace whose links cannot be examined", arrange: func(t *testing.T, h *harness) {
			h.unlistable(t, filepath.Join(h.state, "shim", workspaceKeyOf("session-1")))
		}, want: []string{".", workspaceKeyOf("session-1"), filepath.Join(workspaceKeyOf("session-1"), linksDir)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			tt.arrange(t, h)

			// Act.
			h.sc.listRecordDirs()

			// Assert: each is one, and is known for one when it is reported.
			got := []string{}
			for _, dir := range h.sc.recordDirs {
				if !h.sc.isRecordDir(dir) {
					t.Errorf("isRecordDir(%s) = false for a directory it listed", dir)
				}
				rel, err := filepath.Rel(filepath.Join(h.state, "shim"), dir)
				if err != nil {
					t.Fatalf("naming %s: %v", dir, err)
				}
				got = append(got, rel)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("recordDirs = %v, want %v", got, tt.want)
			}
		})
	}
}
