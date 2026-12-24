package dlog

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/repeats"
	"zettel/logging/repeats/repeatstest"
)

// foldingSurfaces are real surfaces whose records and windows keep the test's
// clock.
func foldingSurfaces(t *testing.T) (*surfaces, string, *repeatstest.Clock) {
	t.Helper()
	s, runLog := testSurfaces(t)
	clock := repeatstest.NewClock(time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local))
	s.now, s.afterFunc = clock.Now, clock.AfterFunc
	return s, runLog, clock
}

// ofOperation keeps the records of one operation: a workspace's first record
// also opens its sinks, which the run log says.
func ofOperation(records []map[string]any, operation string) []map[string]any {
	var out []map[string]any
	for _, rec := range records {
		if rec["operation"] == operation {
			out = append(out, rec)
		}
	}
	return out
}

func contextOf(rec map[string]any) map[string]any { return rec["context"].(map[string]any) }

// capturedStderr runs ACT and answers the records it left on stderr.
func capturedStderr(t *testing.T, act func()) []map[string]any {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stderr")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = saved; f.Close() }()
	act()
	return readFileRecords(t, path)
}

// unpersisted is the record an emergency record says its sink refused.
func unpersisted(t *testing.T, emergency map[string]any) map[string]any {
	t.Helper()
	text, _ := contextOf(emergency)["unpersisted_record"].(string)
	var rec map[string]any
	if err := json.Unmarshal([]byte(text), &rec); err != nil {
		t.Fatalf("emergency %v carries no record: %v", emergency, err)
	}
	return rec
}

const op = "daemon.dlog.folded"

func TestTheRunLogCountsItsRepeats(t *testing.T) {
	// Arrange
	s, runLog, clock := foldingSurfaces(t)
	log := s.Global().With(Context{KeyRequestID: "r1", "peer": "webapp"}).Measuring("took_ms")
	say := func(took int) {
		log.Info(op, "{request_id} took {took_ms} ms", Context{"took_ms": took})
	}

	// Act
	say(90)
	clock.Advance(time.Second)
	say(4)
	clock.Advance(time.Second)
	say(8)
	inside := len(ofOperation(readRecords(t, runLog), op))
	clock.Advance(repeats.Window)

	// Assert
	records := ofOperation(readRecords(t, runLog), op)
	if inside != 1 || len(records) != 2 {
		t.Fatalf("records = %d inside the window and %d after it, want 1 and 2", inside, len(records))
	}
	first, count := records[0], records[1]
	for _, key := range []string{"runtime", "level", "verbosity", "site", "template", "pid", "request_id"} {
		if first[key] == nil || count[key] != first[key] {
			t.Errorf("%s = %v, want the repeated record's %v", key, count[key], first[key])
		}
	}
	began := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	want := map[string]any{
		"peer": "webapp", "took_ms": map[string]any{"least": 4.0, "greatest": 8.0}, "repeats": 2.0,
		"first_repeat": logging.Timestamp(began.Add(time.Second)), "last_repeat": logging.Timestamp(began.Add(2 * time.Second)),
	}
	if !reflect.DeepEqual(contextOf(count), want) {
		t.Errorf("context = %v, want %v", contextOf(count), want)
	}
	if count["message"] != "r1 took 4..8 ms" || count["timestamp"] != logging.Timestamp(began.Add(repeats.Window)) {
		t.Errorf("count = %v, want its range and the window's end", count)
	}
}

func TestOneWorkspacesRecordNeverRepeatsAnothers(t *testing.T) {
	// Arrange
	s, _, clock := foldingSurfaces(t)
	dirs := []string{t.TempDir(), t.TempDir()}

	// Act: each workspace says the same, one twice.
	for _, dir := range []string{dirs[0], dirs[1], dirs[0]} {
		log, err := s.Workspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		log.Info(op, "said", nil)
	}
	clock.Advance(repeats.Window)

	// Assert
	for i, want := range []int{2, 1} {
		records := ofOperation(workspaceRecords(t, dirs[i], "daemon"), op)
		if len(records) != want {
			t.Errorf("workspace %d holds %d records, want %d", i, len(records), want)
		}
	}
}

func TestTwoWorkspacesInTheRunLogAreNeverFoldedTogether(t *testing.T) {
	// Arrange: records that landed centrally still name their workspace.
	s, runLog, _ := foldingSurfaces(t)

	// Act
	for _, id := range []string{"w1", "w2"} {
		s.Global().With(Context{KeyWorkspaceID: id}).Info(op, "said", nil)
	}

	// Assert
	if got := len(ofOperation(readRecords(t, runLog), op)); got != 2 {
		t.Errorf("records = %d, want one of each workspace", got)
	}
}

// clientSaid is a client's record, told apart from another's by CTX.
func clientSaid(kind string, ctx Context) ClientRecord {
	return ClientRecord{ClientKind: kind, Level: LevelInfo, Operation: op, Message: "drew", Site: "0123456789ab", Template: "drew", Context: ctx}
}

func TestTwoClientsRecordsAreNeverFoldedTogether(t *testing.T) {
	tests := []struct {
		name, kind, tells string
	}{
		{"two pages", RuntimeWebapp, "connection_id"},
		{"two sidecars", RuntimeSidecar, "pid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _, clock := foldingSurfaces(t)
			dir := t.TempDir()

			// Act: the first client says it three times, the second once.
			for _, who := range []string{"a", "b", "a", "a"} {
				if err := s.ClientLog(dir, clientSaid(tt.kind, Context{tt.tells: who})); err != nil {
					t.Fatal(err)
				}
			}
			clock.Advance(repeats.Window)

			// Assert
			records := workspaceRecords(t, dir, tt.kind)
			var got []string
			for _, rec := range records {
				line := contextOf(rec)[tt.tells].(string)
				if n, counted := contextOf(rec)["repeats"]; counted {
					line += " x" + strings.Repeat("|", int(n.(float64)))
				}
				got = append(got, line)
			}
			if want := []string{"a", "b", "a x||"}; !reflect.DeepEqual(got, want) {
				t.Errorf("records = %v, want %v", got, want)
			}
			if records[2]["runtime"] != tt.kind || records[2]["message"] != "drew" || records[2]["pid"] != nil {
				t.Errorf("count = %v, want the client's own identity", records[2])
			}
		})
	}
}

func TestAClientsOwnCountIsWrittenWhole(t *testing.T) {
	// Arrange
	s, _, _ := foldingSurfaces(t)
	dir := t.TempDir()
	count := clientSaid(RuntimeSidecar, Context{"repeats": 4, "first_repeat": "a", "last_repeat": "b"})

	// Act
	for range 2 {
		if err := s.ClientLog(dir, count); err != nil {
			t.Fatal(err)
		}
	}

	// Assert
	if got := len(workspaceRecords(t, dir, "sidecar")); got != 2 {
		t.Errorf("records = %d, want each count written", got)
	}
}

func TestAClientRecordItsSinkRefusedIsWrittenWhenSentAgain(t *testing.T) {
	// Arrange
	s, _, _ := foldingSurfaces(t)
	dir := t.TempDir()
	if err := s.ClientLog(dir, clientSaid(RuntimeWebapp, Context{"connection_id": "a"})); err != nil {
		t.Fatal(err)
	}
	_, sk, err := s.resolve(dir, "webapp")
	if err != nil {
		t.Fatal(err)
	}
	record := clientSaid(RuntimeWebapp, Context{"connection_id": "b"})
	sk.mu.Lock()
	sk.closed = true
	sk.mu.Unlock()

	// Act
	refusal := s.ClientLog(dir, record)
	sk.mu.Lock()
	sk.closed = false
	sk.mu.Unlock()
	again := s.ClientLog(dir, record)

	// Assert
	if !errors.Is(refusal, ErrSinkClosed) || again != nil {
		t.Fatalf("ClientLog = %v then %v, want the refusal, then none", refusal, again)
	}
	if got := len(workspaceRecords(t, dir, "webapp")); got != 2 {
		t.Errorf("records = %d, want the one sent again written", got)
	}
}

func TestWarningsAndErrorsAreEachWritten(t *testing.T) {
	// Arrange
	s, runLog, clock := foldingSurfaces(t)
	dir := t.TempDir()
	log, err := s.Workspace(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	for range 2 {
		log.Warn(op, "said", nil)
		s.Global().Error(op, "said", nil)
	}

	// Assert
	if got := len(ofOperation(workspaceRecords(t, dir, "daemon"), op)); got != 2 {
		t.Errorf("workspace warnings = %d, want 2", got)
	}
	if got := len(ofOperation(readRecords(t, runLog), op)); got != 2 {
		t.Errorf("run log errors = %d, want 2", got)
	}
	if clock.Pending() != 0 {
		t.Errorf("%d windows open, want none", clock.Pending())
	}
}

func TestNoCountGoesWithTheDaemonOrTheWorkspace(t *testing.T) {
	tests := []struct {
		name  string
		letGo func(s *surfaces, dir string) error
		// central says the run log is let go of too.
		central bool
	}{
		{"the daemon shuts down or hands over", func(s *surfaces, _ string) error { return s.Close() }, true},
		{"the workspace is evicted", func(s *surfaces, dir string) error { return s.Evict(dir) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, runLog, clock := foldingSurfaces(t)
			dir := t.TempDir()
			log, err := s.Workspace(dir)
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				log.Info(op, "said", nil)
				s.Global().Info(op, "said", nil)
				if err := s.ClientLog(dir, clientSaid(RuntimeWebapp, nil)); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			stderr := capturedStderr(t, func() {
				if err := tt.letGo(s, dir); err != nil {
					t.Fatal(err)
				}
			})

			// Assert
			logs := map[string][]map[string]any{
				"daemon": ofOperation(workspaceRecords(t, dir, "daemon"), op),
				"webapp": workspaceRecords(t, dir, "webapp"),
			}
			if tt.central {
				logs["run"] = ofOperation(readRecords(t, runLog), op)
			}
			for name, records := range logs {
				if len(records) != 2 || contextOf(records[1])["repeats"] != 2.0 {
					t.Errorf("%s log = %v, want the record and its count", name, records)
				}
			}
			if len(stderr) != 0 {
				t.Errorf("stderr = %v, want nothing refused", stderr)
			}
			if tt.central && clock.Pending() != 0 {
				t.Errorf("%d windows still open", clock.Pending())
			}
		})
	}
}

// smallSink is a folding sink of S that rolls at CAPBYTES.
func smallSink(t *testing.T, s *surfaces, capBytes int64) *sink {
	t.Helper()
	dir, id := newWorkspace(t)
	sk, err := openSinkSized(s.logsDir, dir, id, "daemon", "", true, capBytes, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sk.close() })
	sk.foldRepeats(s)
	return sk
}

func TestARollingSinkWritesItsCountsFirst(t *testing.T) {
	tests := []struct {
		name string
		roll func(t *testing.T, sk *sink, log Logger)
	}{
		{"at the cap", func(_ *testing.T, sk *sink, log Logger) {
			log.Info(op, "said something else {padding}", Context{"padding": strings.Repeat("x", int(sk.cap))})
		}},
		{"by its age", func(t *testing.T, sk *sink, _ Logger) {
			old := time.Now().Add(-2 * logging.DefaultRetention)
			if err := os.Chtimes(sk.target, old, old); err != nil {
				t.Fatal(err)
			}
			if out, err := sk.expire(time.Now()); err != nil || !out.rolled {
				t.Fatalf("expire = %+v, %v; want it rolled", out, err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _, clock := foldingSurfaces(t)
			sk := smallSink(t, s, 4096)
			log := &logger{s: s, dest: sk, runtime: RuntimeDaemon}
			log.Info(op, "said", nil)
			log.Info(op, "said", nil)

			// Act
			tt.roll(t, sk, log)

			// Assert
			retired := readFileRecords(t, sk.target+".1")
			if len(retired) != 2 || contextOf(retired[1])["repeats"] != 1.0 {
				t.Errorf("the retired file holds %v, want the record and its count", retired)
			}
			log.Info(op, "said", nil)
			current := readFileRecords(t, sk.target)
			if len(current) == 0 || current[len(current)-1]["message"] != "said" {
				t.Errorf("the fresh file holds %v, want the next such record in full", current)
			}
			if clock.Pending() != 0 {
				t.Errorf("%d windows still open", clock.Pending())
			}
		})
	}
}

func TestACountItsSinkRefusesIsSaidOnStderr(t *testing.T) {
	poison := func(sk *sink) { sk.mu.Lock(); sk.poisonLocked(errors.New("disk full")); sk.mu.Unlock() }
	tests := []struct {
		name  string
		act   func(sk *sink, clock *repeatstest.Clock)
		cause string
	}{
		{"when its window ends", func(sk *sink, clock *repeatstest.Clock) { poison(sk); clock.Advance(repeats.Window) }, "disk full"},
		{"when the sink closes", func(sk *sink, _ *repeatstest.Clock) { poison(sk); sk.close() }, "disk full"},
		{"when the file itself refuses it", func(sk *sink, clock *repeatstest.Clock) {
			sk.file.File().Close()
			clock.Advance(repeats.Window)
		}, "file already closed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _, clock := foldingSurfaces(t)
			sk := smallSink(t, s, 1<<20)
			log := &logger{s: s, dest: sk, runtime: RuntimeDaemon}
			log.Info(op, "said", nil)
			log.Info(op, "said", nil)

			// Act
			stderr := capturedStderr(t, func() { tt.act(sk, clock) })

			// Assert
			if len(stderr) != 1 || !strings.Contains(contextOf(stderr[0])["cause"].(string), tt.cause) {
				t.Fatalf("stderr = %v, want one refusal for %q", stderr, tt.cause)
			}
			if rec := unpersisted(t, stderr[0]); contextOf(rec)["repeats"] != 1.0 {
				t.Errorf("refused record = %v, want the count", rec)
			}
		})
	}
}

func TestACountTheRunLogRefusesIsSaidOnStderr(t *testing.T) {
	// Arrange
	s, _, clock := foldingSurfaces(t)
	s.Global().Info(op, "said", nil)
	s.Global().Info(op, "said", nil)
	if err := s.runLog.file.File().Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	stderr := capturedStderr(t, func() { clock.Advance(repeats.Window) })

	// Assert
	if len(stderr) != 1 || !strings.Contains(contextOf(stderr[0])["cause"].(string), ErrPoisoned.Error()) {
		t.Fatalf("stderr = %v, want one refusal by the run log", stderr)
	}
	if rec := unpersisted(t, stderr[0]); contextOf(rec)["repeats"] != 1.0 {
		t.Errorf("refused record = %v, want the count", rec)
	}
}

func TestTheDaemonsRecordLikeARefusedOneIsWritten(t *testing.T) {
	// Arrange
	s, _, _ := foldingSurfaces(t)
	sk := smallSink(t, s, 1<<20)
	log := &logger{s: s, dest: sk, runtime: RuntimeDaemon}
	sk.closed = true

	// Act
	stderr := capturedStderr(t, func() { log.Info(op, "said", nil) })
	sk.closed = false
	log.Info(op, "said", nil)

	// Assert
	if len(stderr) != 1 {
		t.Errorf("stderr = %v, want the refused record", stderr)
	}
	if got := len(readFileRecords(t, sk.target)); got != 1 {
		t.Errorf("records = %d, want the one the sink took", got)
	}
}

func TestOnlyTheFilesTheDaemonAloneWritesFold(t *testing.T) {
	// Arrange
	s, _, _ := foldingSurfaces(t)
	dir := t.TempDir()

	for _, tt := range []struct {
		name  string
		folds bool
	}{
		{"daemon", true}, {"webapp", true}, {"sidecar", true}, {"shim", false},
		{"daemon.warn", false}, {"webapp.warn", false}, {"sidecar.warn", false}, {"shim.warn", false},
	} {
		// Act
		_, sk, err := s.resolve(dir, tt.name)
		if err != nil {
			t.Fatal(err)
		}

		// Assert
		if folds := sk.folder() != nil; folds != tt.folds {
			t.Errorf("%s folds = %v, want %v", tt.name, folds, tt.folds)
		}
	}
	if s.runLog.open(LevelInfo).folder() == nil || s.runLog.open(LevelError).folder() != nil {
		t.Error("the run log must fold, and its warnings file must not")
	}
}

func TestTheMirrorShowsTheCountAndNotTheRepeats(t *testing.T) {
	// Arrange
	var terminal strings.Builder
	s, err := openSurfaces(filepath.Join(t.TempDir(), "daemon.run.log"), LevelDebug, io.Writer(&terminal))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		s.Global().Info(op, "said", nil)
	}

	// Act: the close writes the count, and drains the mirror.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Assert
	if got := strings.Count(terminal.String(), "\n"); got != 2 || !strings.Contains(terminal.String(), `"repeats":2`) {
		t.Errorf("terminal = %q, want the record and its count", terminal.String())
	}
}
