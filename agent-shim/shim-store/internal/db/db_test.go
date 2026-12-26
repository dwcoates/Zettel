package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite/lib"
	"modernc.org/sqlite/vfs"

	"zettel/logging/repeats/repeatstest"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-store/internal/logging"
)

func TestMain(m *testing.M) {
	if path := os.Getenv(readDatabaseStandIn); path != "" {
		os.Exit(runReadDatabaseStandIn(path))
	}
	// Nothing in this package reaches a vendor, and the flag says so out loud
	// for every helper that checks it.
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	if err := os.Unsetenv(EnvSlowQueryMs); err != nil {
		panic(err)
	}
	// Every database this package's tests open on a FILE through Open skips
	// SQLite's forced flushes: it is thrown away with the test.
	if err := os.Setenv(EnvTestUnsyncedWrites, "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// ---- harness ----

// sink captures both logging destinations so a test can assert the record a
// branch was required to emit. An ERROR record no test expects fails the test
// it was written in (newSink).
type sink struct {
	file   logFile
	stderr bytes.Buffer
	// expectedErrors is a part of the message of every error record the test
	// provokes on purpose.
	expectedErrors []string
}

// logFile is the durable log a test reads. A repeated record is a line of its
// own in it (repeatstest.Capture), so what is recorded twice reads as twice.
type logFile struct {
	repeatstest.Capture
	// forgotten is how many lines Forget put behind the test: no assertion of
	// it reads them again, and their error records still have to be expected.
	forgotten int
}

// Forget puts every line so far behind the test.
func (f *logFile) Forget() { f.forgotten = len(f.Lines()) }

// String answers the lines written since Forget.
func (f *logFile) String() string { return strings.Join(f.Lines()[f.forgotten:], "") }

// expectError declares that the test provokes an error record mentioning
// SUBSTRING. assertLogged at "error" declares the record it asserts.
func (s *sink) expectError(substring string) {
	s.expectedErrors = append(s.expectedErrors, substring)
}

// forget drops everything recorded so far, so a test asserts only what its own
// act wrote.
func (s *sink) forget() { s.file.Forget() }

// assertNoUnexpectedError fails the test for every error record it did not
// expect: a store that succeeds and still records an error is lying in one of
// the two.
func (s *sink) assertNoUnexpectedError(t *testing.T) {
	t.Helper()
	for _, record := range decodeRecords(t, strings.Join(s.file.Lines(), "")) {
		message, _ := record["message"].(string)
		if record["level"] == "error" && !slices.ContainsFunc(s.expectedErrors, func(part string) bool { return strings.Contains(message, part) }) {
			t.Errorf("an error record nothing expected: %s", message)
		}
	}
}

func (s *sink) records(t *testing.T) []map[string]any {
	t.Helper()
	return decodeRecords(t, s.file.String())
}

// decodeRecords decodes the canonical JSONL a logger wrote.
func decodeRecords(t *testing.T, log string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %v: %q", err, line)
		}
		out = append(out, record)
	}
	return out
}

// assertLogged fails unless some record at `level` mentions `substring`.
func (s *sink) assertLogged(t *testing.T, level, substring string) {
	t.Helper()
	if level == "error" {
		s.expectError(substring)
	}
	for _, record := range s.records(t) {
		if record["level"] == level && strings.Contains(record["message"].(string), substring) {
			return
		}
	}
	t.Fatalf("no %s record mentioning %q; log was:\n%s", level, substring, s.file.String())
}

// assertLoggedAt is assertLogged for a record whose operation is asserted too:
// the name an operator's query finds it by.
func (s *sink) assertLoggedAt(t *testing.T, operation, level, substring string) {
	t.Helper()
	s.assertLogged(t, level, substring)
	for _, record := range s.records(t) {
		if message, _ := record["message"].(string); record["level"] == level && strings.Contains(message, substring) && record["operation"] != operation {
			t.Errorf("the record %q is of operation %v, want %s", message, record["operation"], operation)
		}
	}
}

// assertOnlyError fails unless the log holds exactly one error record and it
// mentions every part.
func (s *sink) assertOnlyError(t *testing.T, parts ...string) {
	t.Helper()
	said := recordsAtLevel(t, s, "error")
	if len(said) != 1 {
		t.Errorf("error records = %q, want exactly one", said)
		return
	}
	s.expectError(said[0])
	for _, part := range parts {
		if !strings.Contains(said[0], part) {
			t.Errorf("the error record = %q, want it to mention %q", said[0], part)
		}
	}
}

// recordsAtLevel returns every message logged at `level`, for an assertion
// about what was NOT said.
func recordsAtLevel(t *testing.T, s *sink, level string) []string {
	t.Helper()
	var out []string
	for _, record := range s.records(t) {
		if record["level"] == level {
			message, _ := record["message"].(string)
			out = append(out, message)
		}
	}
	return out
}

// assertTracedRefusal is the assertion for a REFUSED REQUEST: this layer traces
// it at verbose with its statement and table, and writes NO normal-level record
// for it, because the single normal-level record belongs to the server — the
// only layer that knows the rpc, the request id and the producer the refusal
// belongs to. Two normal-level records on one refusal is what "logged exactly
// once" exists to prevent.
func (s *sink) assertTracedRefusal(t *testing.T, substring string) {
	t.Helper()
	traced := false
	for _, record := range s.records(t) {
		message, _ := record["message"].(string)
		if !strings.Contains(message, substring) {
			continue
		}
		if record["verbosity"] == "verbose" {
			traced = true
			continue
		}
		t.Fatalf("a refused request wrote a normal-level record; the server owns that record: %v\nlog was:\n%s", record, s.file.String())
	}
	if !traced {
		t.Fatalf("no verbose trace mentioning %q; log was:\n%s", substring, s.file.String())
	}
}

// assertContext fails unless some record carries key=value in its context.
func (s *sink) assertContext(t *testing.T, key string, value any) {
	t.Helper()
	for _, record := range s.records(t) {
		context, _ := record["context"].(map[string]any)
		if got, ok := context[key]; ok && got == value {
			return
		}
	}
	t.Fatalf("no record with context %s=%v; log was:\n%s", key, value, s.file.String())
}

// newSink is a logger over a fresh sink, whose unexpected error records fail
// the test once everything the test opened over it has closed.
func newSink(t *testing.T) (*sink, *logging.Logger) {
	t.Helper()
	s := &sink{}
	t.Cleanup(func() { s.assertNoUnexpectedError(t) })
	return s, logging.New(&s.file, &s.stderr, true)
}

// newStore opens a fresh IN-MEMORY store (openInMemory) with a frozen clock,
// so a test can assert an exact instant without waiting for one. A test whose
// subject is the file -- the WAL, the checkpoint, a reader overlapping a
// writer, the connections' pragmas -- uses newFileStore.
func newStore(t *testing.T) (*DB, *sink) {
	t.Helper()
	s, log := newSink(t)
	return memoryStore(t, log, Options{Now: func() int64 { return testNow }}), s
}

// newFileStore opens a fresh store on a real FILE in the test's temp dir,
// with a frozen clock and SQLite's forced flushes off.
func newFileStore(t *testing.T) (*DB, *sink) {
	t.Helper()
	s, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")
	d, err := OpenWithOptions(path, log, Options{Now: func() int64 { return testNow }, unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	closeAtEnd(t, d)
	return d, s
}

// newDurableFileStore is newFileStore with SQLite's forced flushes left at
// the production setting, for a test whose subject is the connections' pragmas.
func newDurableFileStore(t *testing.T) (*DB, *sink) {
	t.Helper()
	s, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")
	d, err := OpenWithOptions(path, log, Options{Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	closeAtEnd(t, d)
	return d, s
}

// memoryStore opens a fresh in-memory store with the caller's options and
// closes it at the end of the test.
func memoryStore(t *testing.T, log *logging.Logger, opts Options) *DB {
	t.Helper()
	d, err := openInMemory(log, opts)
	if err != nil {
		t.Fatalf("openInMemory: %v", err)
	}
	closeAtEnd(t, d)
	return d
}

// closeAtEnd closes a store at the end of its test, and fails the test when a
// read still holds its lease on the read pool then: a lease nobody gives back
// would hold up every later swap of the file for its whole bound.
func closeAtEnd(t *testing.T, d *DB) {
	t.Helper()
	t.Cleanup(func() {
		if out := d.read.leases(); out != 0 {
			t.Errorf("%d leases on the read pool were never given back", out)
		}
		d.Close() //nolint:errcheck // best-effort test teardown
	})
}

const testNow int64 = 1_700_000_000_000

// newStoreWithClock opens a fresh in-memory store whose clock is the caller's, so
// a test can advance it between writes and assert an ORDER rather than an
// instant.
func newStoreWithClock(t *testing.T, now func() int64) *DB {
	t.Helper()
	_, log := newSink(t)
	return memoryStore(t, log, Options{Now: now})
}

func ctx() context.Context { return context.Background() }

// ---- entry builders ----

func streamPlane() *storev1.Plane {
	return &storev1.Plane{Plane: &storev1.Plane_Stream{Stream: &storev1.PlaneStream{}}}
}

func agentUpdateEntry(writeID, upsertKey string, update *storev1.StoreAgentUpdate) *storev1.StoreEntry {
	return &storev1.StoreEntry{
		Plane:     streamPlane(),
		WriteId:   writeID,
		UpsertKey: upsertKey,
		Entry:     &storev1.StoreEntry_AgentUpdate{AgentUpdate: update},
	}
}

func pageEntry(writeID, upsertKey, book string, item *storev1.StoreAgentItem) *storev1.StoreEntry {
	return agentUpdateEntry(writeID, upsertKey, &storev1.StoreAgentUpdate{
		AgentInfo: &storev1.StoreAgentUpdate_ServeableFrame{ServeableFrame: &storev1.StorePageLine{
			Book:      &storev1.StorePageLine_PageAgentId{PageAgentId: &conversationv1.AgentId{Value: book}},
			AgentItem: item,
		}},
	})
}

// stampedTurn stamps an entry with the turn it was produced within — present
// with an empty value when turn is "", so a refusal of that can be exercised.
func stampedTurn(entry *storev1.StoreEntry, turn string) *storev1.StoreEntry {
	entry.Turn = &conversationv1.TurnId{Value: turn}
	return entry
}

func frameItem(frame *conversationv1.AgentFrame) *storev1.StoreAgentItem {
	return &storev1.StoreAgentItem{Item: &storev1.StoreAgentItem_AgentFrame{AgentFrame: frame}}
}

func peerItem(agentID string) *storev1.StoreAgentItem {
	return &storev1.StoreAgentItem{Item: &storev1.StoreAgentItem_PeerMessage{PeerMessage: &conversationv1.PeerMessage{
		Agent:  &conversationv1.AgentId{Value: agentID},
		Sender: "Explore",
		Body:   "hi",
		Id:     "u1",
	}}}
}

// promptSaying is a prompt to an agent, of its own turn and in its own words.
func promptSaying(agentID, turn, text string) *storev1.StoreAgentItem {
	item := promptItem(agentID)
	item.GetAgentPrompt().Id = &conversationv1.TurnId{Value: turn}
	item.GetAgentPrompt().Said = &conversationv1.UserSaid{Content: &conversationv1.UserContent{Blocks: []*conversationv1.UserContentBlock{{
		Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: text}},
	}}}}
	return item
}

func promptItem(agentID string) *storev1.StoreAgentItem {
	return &storev1.StoreAgentItem{Item: &storev1.StoreAgentItem_AgentPrompt{AgentPrompt: &conversationv1.AgentPrompt{
		Id:    &conversationv1.TurnId{Value: "turn-1"},
		Agent: &conversationv1.AgentId{Value: agentID},
	}}}
}

func activityFrame(agentID, activityID string, item any) *conversationv1.AgentFrame {
	activity := &conversationv1.AgentActivity{ActivityId: &conversationv1.AgentActivityId{Value: activityID}}
	switch typed := item.(type) {
	case *conversationv1.AgentSubagent:
		activity.Item = &conversationv1.AgentActivity_Subagent{Subagent: typed}
	case *conversationv1.AgentBash:
		activity.Item = &conversationv1.AgentActivity_Bash{Bash: typed}
	case *conversationv1.AgentResponse:
		activity.Item = &conversationv1.AgentActivity_Response{Response: typed}
	case *conversationv1.AgentThinking:
		activity.Item = &conversationv1.AgentActivity_Thinking{Thinking: typed}
	case *conversationv1.AgentHook:
		activity.Item = &conversationv1.AgentActivity_Hook{Hook: typed}
	case *conversationv1.AgentWrite:
		activity.Item = &conversationv1.AgentActivity_Write{Write: typed}
	case *conversationv1.AgentSendMessage:
		activity.Item = &conversationv1.AgentActivity_SendMessage{SendMessage: typed}
	case *conversationv1.AgentUnmodeled:
		activity.Item = &conversationv1.AgentActivity_Unmodeled{Unmodeled: typed}
	default:
		panic("unsupported activity item in test fixture")
	}
	return &conversationv1.AgentFrame{
		AgentId: &conversationv1.AgentId{Value: agentID},
		Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{
			Update: &conversationv1.AgentUpdate_Activity{Activity: activity},
		}},
	}
}

// prose is the ordinary, non-terminal update every "just a page line" fixture
// uses.
func prose() *conversationv1.AgentResponse {
	return &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: &conversationv1.AgentResponseStart{}}}
}

// proseSaying is a SETTLED response whose markdown is the row's content, so a
// test can tell one write of a unit from a later write of the same unit.
func proseSaying(markdown string) *conversationv1.AgentResponse {
	return &conversationv1.AgentResponse{
		Result: &conversationv1.AgentResponse_Success{
			Success: &conversationv1.AgentResponseSuccess{
				Prose:      &conversationv1.AgentResponseProse{Markdown: markdown},
				Authorship: &conversationv1.AgentResponseSuccess_FromModel{FromModel: &conversationv1.AgentResponseFromModel{}},
			},
		},
	}
}

// proseSettledAt is a SETTLED response carrying its settle instant, so a test
// can assert the instant survives the store's write → read round trip. atMs of
// 0 leaves settled_at UNSET, the genuine "the producer observed no instant"
// case the daemon legitimately falls back to Now() for.
func proseSettledAt(markdown string, atMs int64) *conversationv1.AgentResponse {
	success := &conversationv1.AgentResponseSuccess{
		Prose:      &conversationv1.AgentResponseProse{Markdown: markdown},
		Authorship: &conversationv1.AgentResponseSuccess_FromModel{FromModel: &conversationv1.AgentResponseFromModel{}},
	}
	if atMs != 0 {
		success.SettledAt = &conversationv1.AgentActivitySettledAt{AtMs: atMs}
	}
	return &conversationv1.AgentResponse{
		Result: &conversationv1.AgentResponse_Success{Success: success},
	}
}

func successFrame(agentID string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{
		AgentId: &conversationv1.AgentId{Value: agentID},
		Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{
			Outcome: &conversationv1.AgentSuccess_Completed{Completed: &conversationv1.AgentCompleted{}},
		}},
	}
}

func failureFrame(agentID string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{
		AgentId: &conversationv1.AgentId{Value: agentID},
		Result: &conversationv1.AgentFrame_Failure{Failure: &conversationv1.AgentFailure{
			Failure: &conversationv1.AgentFailure_ExecutionError{ExecutionError: &conversationv1.AgentExecutionError{}},
		}},
	}
}

func subagentStart(createdAgentID string) *conversationv1.AgentSubagent {
	return subagentStartAt(createdAgentID, 42)
}

// subagentStartAt is subagentStart with the PRODUCER's start instant chosen by
// the caller — the shim's Date.now() on the stream plane, the vendor's
// transcript timestamp on the file plane, and 0 when that timestamp was missing
// or unparseable.
func subagentStartAt(createdAgentID string, atMs int64) *conversationv1.AgentSubagent {
	return &conversationv1.AgentSubagent{Result: &conversationv1.AgentSubagent_Start{Start: &conversationv1.AgentSubagentStart{
		CreatedAgentId: &conversationv1.AgentId{Value: createdAgentID},
		Prompt: &conversationv1.AgentSubagentPrompt{
			Text:      "do the thing",
			Isolation: &conversationv1.AgentSubagentPrompt_Worktree{Worktree: &conversationv1.AgentSubagentIsolationWorktree{}},
		},
		StartedAt: &conversationv1.AgentActivityStartedAt{AtMs: atMs},
	}}}
}

func detachedFrame(agentID string, work *conversationv1.AgentDetachedWork) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{
		AgentId: &conversationv1.AgentId{Value: agentID},
		Result:  &conversationv1.AgentFrame_DetachedWork{DetachedWork: work},
	}
}

func batch(entries ...*storev1.StoreEntry) *storev1.EntryBatch {
	return &storev1.EntryBatch{Entries: entries}
}

// testConversionVersion is the conversion version a file-plane fixture is
// stamped with, as the sidecar stamps every entry it writes.
const testConversionVersion = 1

// fileVersion is StoreEntry.conversion_version for a file-plane fixture.
func fileVersion() *uint32 {
	v := uint32(testConversionVersion)
	return &v
}

// currentConversion is the conversion a cursor advance states when its file
// is read under the current version with nothing to re-derive.
func currentConversion() *storev1.CursorConversion {
	return &storev1.CursorConversion{
		Version: testConversionVersion,
		State:   &storev1.CursorConversion_Current{Current: &storev1.CursorConversionCurrent{}},
	}
}

// writeOK writes a batch that must succeed.
func writeOK(t *testing.T, d *DB, entries ...*storev1.StoreEntry) WriteResult {
	t.Helper()
	result, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(entries...), nil)
	if err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
	return result
}

// scalar reads one value straight out of the database, so a test asserts what
// was STORED rather than what a read path chose to report.
func scalar[T any](t *testing.T, d *DB, query string, args ...any) T {
	t.Helper()
	var value T
	if err := d.sql.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

// fileIdentity is the inode a path names, so a test can tell a file that was
// UNLINKED and recreated from one that was edited in place. Content and mtime
// cannot: a recreated database and a dropped-and-recreated one look identical
// by both.
func fileIdentity(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("stat %q carries no inode", path)
	}
	return uint64(stat.Ino)
}

// ---- schema ----

func TestOpenCreatesTheSchemaOnAFreshDatabase(t *testing.T) {
	// Arrange
	_, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	_, tables, err := d.inspectSchema(ctx())
	if err != nil {
		t.Fatalf("inspectSchema: %v", err)
	}
	if !slicesEqual(tables, schemaTables) {
		t.Fatalf("tables = %v, want %v", tables, schemaTables)
	}
	if got := scalar[int](t, d, `SELECT version FROM schema_meta`); got != SchemaVersion {
		t.Fatalf("schema version = %d, want %d", got, SchemaVersion)
	}
}

func TestOpenCreatesTheDirectoryItsDatabaseLivesIn(t *testing.T) {
	// Arrange: a path whose parent does not exist. Nothing upstream may create
	// it, because that would move an unwritable --db ahead of the pprof surface.
	_, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store", "events.db")

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("stat %q = %v, want the database created under a directory Open made", path, statErr)
	}
}

func TestOpenRefusesADatabaseDirectoryItCannotCreate(t *testing.T) {
	// Arrange: a FILE where the database's parent directory must be.
	s, log := newSink(t)
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("a file, not a directory"), 0o600); err != nil {
		t.Fatalf("staging the blocker: %v", err)
	}

	// Act
	d, err := OpenWithOptions(filepath.Join(blocker, "events.db"), log, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // the open should not have succeeded
		t.Fatal("OpenWithOptions = nil, want the unwritable database directory refused")
	}
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("error = %v, want an ErrStorage", err)
	}
	s.assertLogged(t, "error", "creating the database directory failed")
}

func TestOpenRecordsAFirstCreateWithoutWarning(t *testing.T) {
	// Arrange: an empty database, which is what every fresh store starts from.
	s, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert: creating a schema where there was none is not a degraded state.
	for _, record := range s.records(t) {
		if record["level"] == "warn" {
			t.Fatalf("a first create logged a warning: %v", record)
		}
	}
}

func TestOpenStartsAnewBesideADatabaseOfANewerVersion(t *testing.T) {
	// Arrange: a store with a row in it, re-stamped at a version ABOVE this
	// binary's — a database only a newer store could have written.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	writeOK(t, first, pageEntry("w1", "u1", "agent-1", frameItem(activityFrame("agent-1", "act-1", prose()))))
	if _, err := first.sql.Exec(`UPDATE schema_meta SET version = 99`); err != nil {
		t.Fatalf("restamp: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert: the new database is empty and the stamp is this binary's.
	if got := scalar[int](t, second, `SELECT COUNT(*) FROM entry`); got != 0 {
		t.Fatalf("entry rows in the new database = %d, want 0", got)
	}
	if got := scalar[int](t, second, `SELECT version FROM schema_meta`); got != SchemaVersion {
		t.Fatalf("schema version = %d, want %d", got, SchemaVersion)
	}
	s.assertLogged(t, "error", "it is set aside as ")
}

func TestOpenRecordsASupersededSchemaVersionAtInfo(t *testing.T) {
	// Arrange: a database stamped one version BELOW this binary's, which is
	// what every deploy that bumped the schema meets. Recreating it is the
	// store's documented convention (nuked, never migrated), so the record
	// carries the fact and not a fault.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(fmt.Sprintf(`UPDATE schema_meta SET version = %d`, SchemaVersion-1)); err != nil {
		t.Fatalf("restamp: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	s.assertLoggedAt(t, "store.db.schema", "info", "the on-disk schema is a superseded version")
	if warned := recordsAtLevel(t, s, "warn"); len(warned) != 0 {
		t.Fatalf("a superseded schema logged %d warning(s), want none: %v", len(warned), warned)
	}
	if failed := recordsAtLevel(t, s, "error"); len(failed) != 0 {
		t.Fatalf("a superseded schema logged %d error(s), want none: %v", len(failed), failed)
	}
}

func TestOpenRecreatesAVersionSevenDatabaseWithTheVendorTaskTable(t *testing.T) {
	// Arrange: the shape version 7 shipped — every table but vendor_task, and
	// its stamp. The locator pairing is a shape change, so such a database is
	// nuked and recreated rather than altered.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(`DROP TABLE vendor_task; UPDATE schema_meta SET version = 7`); err != nil {
		t.Fatalf("reshaping to version 7: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	s.assertLogged(t, "info", "found version=7")
	if got := scalar[int](t, second, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'vendor_task'`); got != 1 {
		t.Fatalf("vendor_task tables = %d, want 1 after the recreate", got)
	}
}

func TestOpenNamesBothVersionsWhenItReplacesASupersededSchema(t *testing.T) {
	// Arrange: the operator's question at a nuke is "from what, to what". The
	// live record said neither until it did (found version=5, want version=6).
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(fmt.Sprintf(`UPDATE schema_meta SET version = %d`, SchemaVersion-1)); err != nil {
		t.Fatalf("restamp: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	s.assertLogged(t, "info", fmt.Sprintf("found version=%d", SchemaVersion-1))
	s.assertLogged(t, "info", fmt.Sprintf("want version=%d", SchemaVersion))
}

func TestOpenReportsADatabaseCarryingNoSchemaStampAsAnError(t *testing.T) {
	// Arrange: tables, but no `schema_meta` — version 0. That is somebody
	// else's file at the store's path, never a version of ours this binary
	// superseded, so it is set aside loudly rather than deleted as a routine bump.
	path := filepath.Join(t.TempDir(), "store.db")
	staged, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("staging a foreign database: %v", err)
	}
	if _, err := staged.Exec(`CREATE TABLE somebody_elses (id INTEGER)`); err != nil {
		t.Fatalf("staging a foreign table: %v", err)
	}
	staged.Close() //nolint:errcheck // staged and done
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	s.assertLoggedAt(t, "store.db.schema", "error", "was not created by this binary")
}

func TestOpenRemovesTheFileOfASupersededDatabase(t *testing.T) {
	// Arrange: a superseded shape is DISCARDED BY UNLINK, never emptied in place.
	// DROP TABLE walks every page of what it discards, and on a multi-gigabyte
	// events.db that is minutes of boot with no socket — long enough that a
	// deploy waiting on the socket gives up and leaves the stack half-bounced.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(`UPDATE schema_meta SET version = ?`, SchemaVersion-1); err != nil {
		t.Fatalf("restamp: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below
	before := fileIdentity(t, path)

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert: a DIFFERENT file stands where the old one did.
	if after := fileIdentity(t, path); after == before {
		t.Fatalf("the superseded database file survived the nuke (identity %v unchanged), want it removed and recreated", after)
	}
	s.assertLogged(t, "info", "the on-disk schema is a superseded version")
}

// TestOpenReplacesABulkyDatabaseOnASmallCPUBudget: a deploy waits on the store's
// socket, which opens only after the database does. On 2026-09-09 the store met
// an 11.5 GB events.db at a superseded version and spent minutes emptying it
// with DROP TABLE, so the deploy gave up on it.
//
// THE BUDGET IS THE OPEN'S OWN CPU, never its wall clock, which measures the
// host as much as the open.
func TestOpenReplacesABulkyDatabaseOnASmallCPUBudget(t *testing.T) {
	for _, tt := range []struct {
		name    string
		version int
		// aside is where the staged file is afterwards, empty when it is deleted.
		aside       string
		level, says string
	}{
		{name: "a superseded one is deleted", version: SchemaVersion - 1, level: "info", says: "the on-disk schema is a superseded version"},
		{name: "a newer build's is set aside", version: SchemaVersion + 1, aside: asideAtTestNow, level: "error", says: "it is set aside as "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path, size := bulkyDatabase(t, tt.version)
			before := fileIdentity(t, path)
			s, log := newSink(t)
			started := processCPU(t)

			// Act
			d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})
			spent := processCPU(t) - started

			// Assert: the file was replaced rather than emptied, on little CPU.
			if err != nil {
				t.Fatalf("OpenWithOptions: %v", err)
			}
			defer d.Close() //nolint:errcheck // test teardown
			if after := fileIdentity(t, path); after == before {
				t.Fatalf("the open emptied the %d MiB database in place, want the file replaced", size>>20)
			}
			if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry`); got != 0 {
				t.Fatalf("entry rows = %d, want an empty store", got)
			}
			// One set aside is the staged file itself under another name, never a copy.
			if tt.aside != "" && fileIdentity(t, path+tt.aside) != before {
				t.Fatalf("the file at %q is not the staged one, want it given that name", path+tt.aside)
			}
			// The race detector's own work is no measure of the open's (see
			// racedetector_on_test.go), so the budget alone is left out under it.
			const budget = 500 * time.Millisecond
			if !raceEnabled && spent > budget {
				t.Fatalf("opening over a %d MiB database spent %v of CPU, want under %v", size>>20, spent, budget)
			}
			s.assertLogged(t, tt.level, tt.says)
		})
	}
}

// bulkyDatabase stages 64 MiB of rows at a schema version, under a table and an
// index this binary never made.
func bulkyDatabase(t *testing.T, version int) (path string, size int64) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "store.db")
	staged, err := sql.Open("sqlite", "file:"+path+"?_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatalf("staging a bulky database: %v", err)
	}
	if _, err := staged.Exec(fmt.Sprintf(`CREATE TABLE schema_meta (version INTEGER NOT NULL);
	  INSERT INTO schema_meta(version) VALUES (%d);
	  CREATE TABLE ancient_messages (session_id TEXT, seq INTEGER, payload BLOB);
	  CREATE INDEX ancient_by_session ON ancient_messages(session_id, seq);
	  WITH RECURSIVE n(seq) AS (SELECT 0 UNION ALL SELECT seq + 1 FROM n WHERE seq < 63)
	  INSERT INTO ancient_messages SELECT 's' || seq, seq, zeroblob(1048576) FROM n;`, version)); err != nil {
		t.Fatalf("staging a bulky schema: %v", err)
	}
	if err := staged.Close(); err != nil {
		t.Fatalf("closing the staged database: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat the staged database: %v", err)
	}
	if info.Size() < 64<<20 {
		t.Fatalf("staged %d bytes, want at least 64 MiB to discard", info.Size())
	}
	return path, info.Size()
}

// processCPU is the CPU this test process has used, user and system together.
// No test of the package runs in parallel with another, so a difference of two
// reads is what ran between them.
func processCPU(t *testing.T) time.Duration {
	t.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		t.Fatalf("getrusage: %v", err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func TestOpenRemovesTheWalSiblingsOfASupersededDatabase(t *testing.T) {
	// Arrange: a -wal or -shm left beside a recreated database belongs to the
	// file that was just discarded, and SQLite meeting it on the next open is
	// how a "fresh" store comes up carrying fragments of the one it replaced.
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(`UPDATE schema_meta SET version = ?`, SchemaVersion-1); err != nil {
		t.Fatalf("restamp: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below
	for _, sibling := range []string{path + "-wal", path + "-shm"} {
		if err := os.WriteFile(sibling, []byte("stale sibling bytes"), 0o600); err != nil {
			t.Fatalf("staging %q: %v", sibling, err)
		}
	}

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert: a live store writes its own -wal, so the assertion is on the
	// STAGED bytes rather than on the paths existing at all.
	for _, sibling := range []string{path + "-wal", path + "-shm"} {
		data, readErr := os.ReadFile(sibling)
		if readErr != nil {
			continue
		}
		if string(data) == "stale sibling bytes" {
			t.Errorf("the nuke left the stale sibling %q behind", sibling)
		}
	}
	s.assertLogged(t, "info", "the on-disk schema is a superseded version")
}

// failFirstOpen makes Open's first attempt fail with err.
func failFirstOpen(t *testing.T, err error) {
	t.Helper()
	previous := openFirst
	t.Cleanup(func() { openFirst = previous })
	openFirst = func(poolDSNs, string, *logging.Logger, Options, func() int64) (*DB, error) { return nil, err }
}

func TestOpenSurfacesAFailureToTakeTheDatabaseOutOfItsWay(t *testing.T) {
	for _, tt := range []struct {
		name    string
		version int
		says    string
	}{
		{"deleting a superseded one", SchemaVersion - 1, "removing the superseded database failed"},
		{"setting a newer one aside", SchemaVersion + 1, "so the store does not start"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a database this binary must replace, in a directory nothing
			// may be unlinked from. A store that cannot clear the path has no
			// database at all, so the boot fails rather than continuing over it.
			path := closedStore(t)
			before := filesBeside(t, path)
			failFirstOpen(t, &schemaMismatchError{version: tt.version, tables: schemaTables})
			if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
				t.Fatalf("chmod: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })

			// Act
			s, err := refusedOpen(t, path)

			// Assert
			if !errors.Is(err, ErrStorage) || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("error = %v, want an ErrStorage for what the directory refused", err)
			}
			s.assertLogged(t, "error", tt.says)
			if after := filesBeside(t, path); !maps.Equal(after, before) {
				t.Fatalf("the files are no longer what they were: %d, want %d", len(after), len(before))
			}
		})
	}
}

func TestOpenStartsAnewBesideADatabaseWhoseTableSetDiffers(t *testing.T) {
	// Arrange: the right stamp on a shape this binary did not create.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(`DROP TABLE detached_work`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	_, tables, err := second.inspectSchema(ctx())
	if err != nil {
		t.Fatalf("inspectSchema: %v", err)
	}
	if !slicesEqual(tables, schemaTables) {
		t.Fatalf("tables = %v, want %v", tables, schemaTables)
	}
	s.assertLogged(t, "error", "it is set aside as ")
}

// TestOpenKeepsADatabaseHoldingATableItDoesNotKnow is a failed deploy's
// rollback: a later build added a table in place, and this one is put back onto
// the database.
func TestOpenKeepsADatabaseHoldingATableItDoesNotKnow(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	writeOK(t, first, pageEntry("w1", "u1", "agent-1", frameItem(activityFrame("agent-1", "act-1", prose()))))
	if _, err := first.sql.Exec(`CREATE TABLE added_later (id INTEGER); INSERT INTO added_later VALUES (7)`); err != nil {
		t.Fatalf("adding a later build's table: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below
	before := fileIdentity(t, path)

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	if after := fileIdentity(t, path); after != before {
		t.Fatalf("file identity = %v, want %v: the database was recreated", after, before)
	}
	if rows, later := scalar[int](t, second, `SELECT COUNT(*) FROM entry`), scalar[int](t, second, `SELECT id FROM added_later`); rows != 1 || later != 7 {
		t.Fatalf("entry rows = %d and the later table holds %d, want 1 and 7", rows, later)
	}
	s.assertLogged(t, "info", "unknown_tables=[added_later]")
	if loud := append(recordsAtLevel(t, s, "warn"), recordsAtLevel(t, s, "error")...); len(loud) != 0 {
		t.Fatalf("keeping the database logged %v, want nothing above info", loud)
	}
}

func TestOpenStartsAnewBesideADatabaseMissingATableThoughItHoldsAnUnknownOne(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(`DROP TABLE detached_work; CREATE TABLE added_later (id INTEGER)`); err != nil {
		t.Fatalf("reshaping: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below
	before := fileIdentity(t, path)

	// Act
	s, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	if after := fileIdentity(t, path); after == before {
		t.Fatal("a database missing a table was kept")
	}
	s.assertLogged(t, "error", "it is set aside as ")
}

func TestCompareTables(t *testing.T) {
	without := func(name string) []string {
		var out []string
		for _, table := range schemaTables {
			if table != name {
				out = append(out, table)
			}
		}
		return out
	}
	tests := []struct {
		name             string
		onDisk           []string
		missing, unknown []string
	}{
		{"every table", schemaTables, nil, nil},
		{"an in-place table not added yet", without("cursor_conversion"), nil, nil},
		{"a table this build cannot serve without", without("entry"), []string{"entry"}, nil},
		{"a table this build does not know", append(without(""), "added_later"), nil, []string{"added_later"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			missing, unknown := compareTables(tc.onDisk)

			// Assert
			if !slicesEqual(missing, tc.missing) || !slicesEqual(unknown, tc.unknown) {
				t.Fatalf("compareTables = missing %v, unknown %v; want %v and %v", missing, unknown, tc.missing, tc.unknown)
			}
		})
	}
}

func TestOpenLeavesAMatchingDatabaseUntouched(t *testing.T) {
	// Arrange: a row in every table a client reads back after a restart: a
	// prompted agent, a spawned one still live, a live detached run and a
	// concluded one, residue and its shape, a locator, a shell claim, and a
	// cursor with its carry.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	seeded := batch(
		stampedTurn(pageEntry("w1", "u1", "agent-1", promptItem("agent-1")), "turn-1"),
		pageEntry("w2", "u2", "agent-1", frameItem(activityFrame("agent-1", "act-1", subagentStart("agent-2")))),
		pageEntry("w3", "u3", "agent-1", frameItem(detachedFrame("agent-1", detachedBashRun("run-live", "act-live")))),
		pageEntry("w4", "u4", "agent-1", frameItem(detachedFrame("agent-1", detachedBashRun("run-done", "act-done")))),
		bashEntry("w5", "bash:act-done:terminal", "act-done", bashSuccess()),
		unservedEntry("w6", "u6", &storev1.StoreUnservedItem{UnservedItem: &storev1.StoreUnservedItem_VendorSpecific{VendorSpecific: &storev1.StoreVendorSpecific{Kind: "hook", Raw: rawRecord("hook")}}}),
	)
	seeded.AgentLocators = []*storev1.AgentLocator{{VendorTaskId: "task-1", Agent: &conversationv1.AgentId{Value: "agent-2"}}}
	seeded.CursorAdvance = &storev1.CursorState{FileId: "12:34", Path: "/t/a.jsonl", Offset: 42, Carry: []byte("half a li"), Conversion: currentConversion()}
	seeded.ShellRunClaims = []*storev1.ShellRunClaim{runClaim("task-2", "act-live")}
	shapes := []*storev1.ShapeObservation{observation("h1", "hook", "{a:string}", "{}", 1000)}
	if _, err := first.WriteBatch(ctx(), "producer", WriteInteractive, seeded, shapes); err != nil {
		t.Fatalf("seeding the database: %v", err)
	}
	before := storedRows(t, first)
	for _, table := range []string{"agent", "cursor", "cursor_conversion", "detached_work", "entry", "entry_place", "residue_shapes", "shell_run_claim", "turn_prompt", "vendor_task", "write_ledger"} {
		if len(before[table]) == 0 {
			t.Fatalf("the seeding left %q empty, so nothing here would notice it being emptied", table)
		}
	}
	first.Close() //nolint:errcheck // reopened below

	// Act
	_, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert: every row of every table is exactly as the first life left it.
	after := storedRows(t, second)
	for _, table := range schemaTables {
		if !slicesEqual(after[table], before[table]) {
			t.Errorf("table %q = %v after the reopen, want %v", table, after[table], before[table])
		}
	}
}

// storedRows is every row of every table of the database, by table, each row
// as one string holding every column.
func storedRows(t *testing.T, d *DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range schemaTables {
		rows, err := d.sql.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
		if err != nil {
			t.Fatalf("reading table %q: %v", table, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatalf("columns of %q: %v", table, err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			into := make([]any, len(columns))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatalf("scanning a row of %q: %v", table, err)
			}
			out[table] = append(out[table], fmt.Sprintf("%v", values))
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatalf("reading the rows of %q: %v", table, err)
		}
	}
	return out
}

func TestOpenLeavesTheFileOfAMatchingDatabaseInPlace(t *testing.T) {
	// Arrange: the nuke unlinks. A database this binary DID create must never
	// meet it, so the file a matching reopen serves is the same file.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below
	before := fileIdentity(t, path)

	// Act
	_, reopenLog := newSink(t)
	second, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close() //nolint:errcheck // test teardown

	// Assert
	if after := fileIdentity(t, path); after != before {
		t.Fatalf("file identity = %v, want the matching database's own file %v left in place", after, before)
	}
}

// ---- the lineage indexes are built in place ----

// lineageIndexNames lists the lineage indexes present on disk, sorted.
func lineageIndexNames(t *testing.T, d *DB) []string {
	t.Helper()
	present, err := d.indexNames(ctx())
	if err != nil {
		t.Fatalf("indexNames: %v", err)
	}
	var out []string
	for _, index := range lineageIndexes {
		if contains(present, index.name) {
			out = append(out, index.name)
		}
	}
	return out
}

// wantLineageIndexNames is every lineage index, in declaration order.
func wantLineageIndexNames() []string {
	var out []string
	for _, index := range lineageIndexes {
		out = append(out, index.name)
	}
	return out
}

// preIndexDatabase writes a database carrying SchemaVersion's tables and one
// entry row but NONE of the lineage indexes — the shape the owner's events.db
// had before they were added — and returns its path, closed.
func preIndexDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	writeOK(t, d, pageEntry("w1", "u1", "agent-1", frameItem(activityFrame("agent-1", "act-1", prose()))))
	for _, index := range lineageIndexes {
		if _, err := d.sql.Exec(`DROP INDEX ` + index.name); err != nil {
			t.Fatalf("dropping %s: %v", index.name, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return path
}

func TestOpenCreatesTheLineageIndexesOnAFreshDatabase(t *testing.T) {
	// Arrange
	_, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if got, want := lineageIndexNames(t, d), wantLineageIndexNames(); !slicesEqual(got, want) {
		t.Fatalf("lineage indexes = %v, want %v", got, want)
	}
}

func TestOpenBuildsTheMissingLineageIndexesOnAPreExistingDatabase(t *testing.T) {
	// Arrange
	path := preIndexDatabase(t)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if got, want := lineageIndexNames(t, d), wantLineageIndexNames(); !slicesEqual(got, want) {
		t.Fatalf("lineage indexes = %v, want %v", got, want)
	}
}

func TestOpenKeepsTheRowsOfADatabaseItBuildsIndexesOn(t *testing.T) {
	// Arrange: the build is IN PLACE — the owner's record is never discarded
	// to add a lookup structure.
	path := preIndexDatabase(t)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry`); got != 1 {
		t.Fatalf("entry rows = %d, want the pre-existing 1", got)
	}
}

func TestOpenKeepsTheFileOfADatabaseItBuildsIndexesOn(t *testing.T) {
	// Arrange: the nuke unlinks, so an unchanged file identity is what proves
	// the build never reached it.
	path := preIndexDatabase(t)
	before := fileIdentity(t, path)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if after := fileIdentity(t, path); after != before {
		t.Fatalf("file identity = %v, want the pre-existing database's own file %v", after, before)
	}
}

func TestOpenRecordsTheLineageIndexesItBuiltInPlace(t *testing.T) {
	// Arrange
	path := preIndexDatabase(t)
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	s.assertLogged(t, "info", "built the missing lineage indexes in place indexes=[agent_spawned_by_agent agent_spawned_by_workflow workflow_spawner_agent detached_work_owner_agent]")
}

func TestOpenBuildsNothingOnADatabaseThatAlreadyCarriesTheLineageIndexes(t *testing.T) {
	// Arrange: the migration is idempotent — a second open of a database the
	// first open already indexed builds nothing.
	path := preIndexDatabase(t)
	_, firstLog := newSink(t)
	first, err := OpenWithOptions(path, firstLog, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first reopen: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	for _, message := range recordsAtLevel(t, s, "info") {
		if strings.Contains(message, "built the missing lineage indexes") {
			t.Fatalf("a database already carrying every lineage index was rebuilt: %q", message)
		}
	}
	s.assertLogged(t, "debug", "every lineage index is present")
}

// squattedIndexDatabase is preIndexDatabase with a VIEW holding the name of one
// lineage index: SQLite refuses `CREATE INDEX IF NOT EXISTS` over a name a view
// already owns, and a view is not a table, so the table set still matches and
// the open reaches the in-place build.
func squattedIndexDatabase(t *testing.T) string {
	t.Helper()
	path := preIndexDatabase(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	defer raw.Close() //nolint:errcheck // test teardown
	if _, err := raw.Exec(`CREATE VIEW agent_spawned_by_agent AS SELECT 1`); err != nil {
		t.Fatalf("creating the squatting view: %v", err)
	}
	return path
}

func TestOpenRecordsAFailedLineageIndexBuildThroughItsLogger(t *testing.T) {
	// Arrange
	path := squattedIndexDatabase(t)
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // test teardown
		t.Fatal("OpenWithOptions succeeded over an index build that cannot succeed")
	}
	s.assertLogged(t, "error", "building the missing lineage indexes in place failed")
}

func TestOpenReportsAFailedLineageIndexBuildAsAStorageFailure(t *testing.T) {
	// Arrange
	path := squattedIndexDatabase(t)
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // test teardown
		t.Fatal("OpenWithOptions succeeded over an index build that cannot succeed")
	}
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("err = %v, want ErrStorage", err)
	}
	s.assertLogged(t, "error", "building the missing lineage indexes in place failed")
}

func TestOpenNeverNukesADatabaseWhoseLineageIndexBuildFailed(t *testing.T) {
	// Arrange: the database is one this binary created, carrying its rows, and
	// an index is an optimization — its failure must not discard the record.
	path := squattedIndexDatabase(t)
	before := fileIdentity(t, path)
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // test teardown
		t.Fatal("OpenWithOptions succeeded over an index build that cannot succeed")
	}
	if after := fileIdentity(t, path); after != before {
		t.Fatalf("file identity = %v, want the database's own file %v left in place", after, before)
	}
	s.assertLogged(t, "error", "building the missing lineage indexes in place failed")
}

func TestOpenRefusesAMalformedSlowQueryThreshold(t *testing.T) {
	// Arrange
	t.Setenv(EnvSlowQueryMs, "not-a-number")
	s, log := newSink(t)

	// Act
	_, err := Open(filepath.Join(t.TempDir(), "store.db"), log)

	// Assert
	if err == nil {
		t.Fatal("Open accepted a malformed threshold")
	}
	s.assertLogged(t, "error", "slow-query threshold rejected")
}

func TestCloseReportsADoubleCloseAsAStorageFailure(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	if err := d.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}

	// Act
	err := d.Close()

	// Assert: SQLite tolerates the second close, so the contract this test
	// pins is that a close which DOES fail is reported, never swallowed.
	if err != nil {
		s.assertLogged(t, "error", "closing SQLite database failed")
	}
}

func TestOpenStartsAnewBesideAFileThatIsNotADatabaseAtAll(t *testing.T) {
	// Arrange: a truncated copy, a half-written file, somebody's notes. A --db
	// path this binary cannot read is the SAME situation as a schema it did not
	// create, and refusing to boot would wedge the service on bytes nobody can
	// read.
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.WriteFile(path, []byte("this is not a SQLite database"), 0o600); err != nil {
		t.Fatalf("stage garbage: %v", err)
	}
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err != nil {
		t.Fatalf("OpenWithOptions over a garbage file = %v, want the file removed and recreated", err)
	}
	defer d.Close() //nolint:errcheck // test teardown
	if got := scalar[int](t, d, `SELECT version FROM schema_meta`); got != SchemaVersion {
		t.Fatalf("schema version = %d, want %d", got, SchemaVersion)
	}
	s.assertLogged(t, "error", "it is set aside as ")
}

func TestSettingAnUnreadableDatabaseAsideIsOneErrorRecordNamingTheCauseAndTheFile(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.WriteFile(path, []byte("this is not a SQLite database"), 0o600); err != nil {
		t.Fatalf("stage garbage: %v", err)
	}
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err != nil {
		t.Fatalf("OpenWithOptions = %v, want the file removed and recreated", err)
	}
	defer d.Close() //nolint:errcheck // test teardown
	s.assertOnlyError(t, "it is set aside as ")
	var errored []map[string]any
	for _, record := range s.records(t) {
		if record["operation"] == "store.db.schema" && record["level"] == "error" {
			errored = append(errored, record)
		}
	}
	if len(errored) != 1 {
		t.Fatalf("store.db.schema error records = %d, want exactly one: %v", len(errored), errored)
	}
	context, _ := errored[0]["context"].(map[string]any)
	if cause, _ := context["error"].(string); cause == "" || context["db"] != path {
		t.Fatalf("the nuke record's context = %v, want the cause and db %q", context, path)
	}
}

// closedStore is the path of a store that holds one entry and is closed.
func closedStore(t *testing.T) string {
	t.Helper()
	d, _ := newFileStore(t)
	writeOne(t, d, "a")
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return d.path
}

// refusedOpen opens a store that must not open, and answers what it logged.
func refusedOpen(t *testing.T, path string) (*sink, error) {
	t.Helper()
	s, log := newSink(t)
	d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err == nil {
		d.Close() //nolint:errcheck // it should not have opened
		t.Fatal("the store opened, want a refusal")
	}
	return s, err
}

// filesBeside is every file in the directory of path, with what is in it.
func filesBeside(t *testing.T, path string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(path), entry.Name()))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		files[entry.Name()] = string(body)
	}
	return files
}

// realFailure answers the error SQLite itself gives for one kind of failure,
// made without using anything up.
func realFailure(t *testing.T, kind string) error {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "other.db")
	open := func(name string) *sql.DB {
		pool, err := sql.Open("sqlite", "file:"+name)
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { pool.Close() }) //nolint:errcheck // test teardown
		return pool
	}
	exec := func(pool *sql.DB, statement string) error {
		_, err := pool.Exec(statement)
		return err
	}
	must := func(pool *sql.DB, statement string) {
		if err := exec(pool, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const table = `CREATE TABLE t (a); INSERT INTO t VALUES (zeroblob(9000))`
	switch kind {
	case "a lock held elsewhere":
		holder := open(path)
		must(holder, table)
		must(holder, `BEGIN EXCLUSIVE`)
		return exec(open(path+"?_pragma=busy_timeout(0)"), `INSERT INTO t VALUES (1)`)
	case "a full disk":
		pool := open(path)
		must(pool, table)
		must(pool, `PRAGMA max_page_count=1`)
		return exec(pool, `INSERT INTO t VALUES (zeroblob(100000))`)
	case "an I/O error":
		// A directory has a size and cannot be read.
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		name, files, err := vfs.New(os.DirFS(dir))
		if err != nil {
			t.Fatalf("vfs.New: %v", err)
		}
		t.Cleanup(func() { files.Close() }) //nolint:errcheck // test teardown
		return exec(open("other.db?vfs="+name), `SELECT * FROM t`)
	case "a file that cannot be opened":
		return exec(open(filepath.Join(dir, "missing", "other.db")), `CREATE TABLE t (a)`)
	case "a file that may not be written":
		must(open(path), table)
		return exec(open(path+"?mode=ro"), `INSERT INTO t VALUES (1)`)
	case "a wrong statement":
		return exec(open(path), `SELECT nothing FROM nowhere`)
	case "no database":
		if err := os.WriteFile(path, []byte(strings.Repeat("no database at all ", 100)), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		return exec(open(path), `CREATE TABLE t (a)`)
	case "a damaged database":
		pool := open(path)
		must(pool, table)
		if err := pool.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		overwrite(t, path, 4096, strings.Repeat("\xff", 4096))
		return exec(open(path), `INSERT INTO t VALUES (1)`)
	}
	t.Fatalf("no failure of kind %q", kind)
	return nil
}

// overwrite puts body into a file at an offset and answers what was there.
func overwrite(t *testing.T, path string, at int64, body string) string {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	defer f.Close() //nolint:errcheck // the writes are checked
	before := make([]byte, len(body))
	if _, err := f.ReadAt(before, at); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if _, err := f.WriteAt([]byte(body), at); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	return string(before)
}

func TestOnlyADamagedOrForeignFileIsUnreadable(t *testing.T) {
	for _, tt := range []struct {
		kind       string
		code       int
		unreadable bool
	}{
		{"a lock held elsewhere", sqlite3.SQLITE_BUSY, false},
		{"a full disk", sqlite3.SQLITE_FULL, false},
		{"an I/O error", sqlite3.SQLITE_IOERR, false},
		{"a file that cannot be opened", sqlite3.SQLITE_CANTOPEN, false},
		{"a file that may not be written", sqlite3.SQLITE_READONLY, false},
		{"a wrong statement", sqlite3.SQLITE_ERROR, false},
		{"no database", sqlite3.SQLITE_NOTADB, true},
		{"a damaged database", sqlite3.SQLITE_CORRUPT, true},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			// Arrange
			err := storagef(realFailure(t, tt.kind), "wrapped")

			// Act
			code, failed := sqliteCode(err)

			// Assert
			if !failed || code != tt.code {
				t.Errorf("sqliteCode(%v) = %d, %t; want %d", err, code, failed, tt.code)
			}
			if got := unreadableDatabase(err); got != tt.unreadable {
				t.Errorf("unreadableDatabase(%v) = %t, want %t", err, got, tt.unreadable)
			}
		})
	}
	if code, failed := sqliteCode(errors.New("not SQLite's")); failed || code != 0 {
		t.Errorf("sqliteCode of another error = %d, %t; want none", code, failed)
	}
}

// A full disk or another process's lock says nothing about the records in the
// file, so the start fails and the next one finds them all.
func TestAStartThatFailsForAnotherReasonThanTheFileChangesNothing(t *testing.T) {
	sqlites := func(kind string) func(*testing.T) error {
		return func(t *testing.T) error { return realFailure(t, kind) }
	}
	other := func(err error) func(*testing.T) error { return func(*testing.T) error { return err } }
	for _, tt := range []struct {
		name string
		fail func(*testing.T) error
	}{
		{"a full disk", sqlites("a full disk")},
		{"a read error", sqlites("an I/O error")},
		{"a write error", other(&os.PathError{Op: "write", Path: "store.db", Err: syscall.EIO})},
		{"a lock held elsewhere", sqlites("a lock held elsewhere")},
		{"a file that may not be written", sqlites("a file that may not be written")},
		{"permission denied", other(&os.PathError{Op: "open", Path: "store.db", Err: syscall.EACCES})},
		{"a file that cannot be opened", sqlites("a file that cannot be opened")},
		{"too many open files", other(&os.PathError{Op: "open", Path: "store.db", Err: syscall.EMFILE})},
		{"a cancelled open", other(context.Canceled)},
		{"a cause nobody thought of", other(errors.New("something else"))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the store before this one was killed, so its log is there.
			path := closedStore(t)
			for _, sibling := range []string{"-wal", "-shm"} {
				if err := os.WriteFile(path+sibling, []byte("the killed store's "+sibling), 0o600); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
			}
			before := filesBeside(t, path)
			failure := storagef(tt.fail(t), "opening the database")
			failFirstOpen(t, failure)

			// Act
			s, err := refusedOpen(t, path)

			// Assert
			if !errors.Is(err, failure) {
				t.Errorf("Open = %v, want %v", err, failure)
			}
			if after := filesBeside(t, path); !maps.Equal(after, before) {
				t.Error("the files are no longer what they were, byte for byte")
			}
			s.assertOnlyError(t, "left as they are", failure.Error())
		})
	}
}

// SQLite reports a read that the drive failed inside a statement as damage, so its
// first word moves nothing.
func TestDamageIsBelievedOnlyWhenReadAndSaidAgain(t *testing.T) {
	damaged := realFailure(t, "a damaged database")
	locked := realFailure(t, "a lock held elsewhere")
	for _, tt := range []struct {
		name string
		// second is what the second try fails with, and nil opens the store.
		second error
		// mode is the database's while the store starts.
		mode  os.FileMode
		tries int
		cause error
		says  string
	}{
		{"opened at the second try", nil, 0o600, 2, nil, "a read of it failed in passing"},
		{"another failure at the second try", locked, 0o600, 2, locked, "left as they are, because nothing says"},
		{"files that cannot be read", damaged, 0, 1, os.ErrPermission, "because reading them fails"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := closedStore(t)
			before := filesBeside(t, path)
			tries := 0
			previous := openFirst
			t.Cleanup(func() { openFirst = previous })
			openFirst = func(dsns poolDSNs, path string, log *logging.Logger, opts Options, clock func() int64) (*DB, error) {
				tries++
				switch {
				case tries == 1:
					return nil, damaged
				case tt.second != nil:
					return nil, tt.second
				}
				return openAt(dsns, path, log, opts, clock)
			}
			if err := os.Chmod(path, tt.mode); err != nil {
				t.Fatalf("Chmod: %v", err)
			}
			s, log := newSink(t)

			// Act
			d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})

			// Assert
			if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
				t.Fatalf("Chmod: %v", chmodErr)
			}
			if !errors.Is(err, tt.cause) || (err == nil) != (tt.cause == nil) || tries != tt.tries {
				t.Fatalf("Open = %v after %d tries, want %v after %d", err, tries, tt.cause, tt.tries)
			}
			if err == nil {
				if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry`); got != 1 {
					t.Errorf("the store serves %d entries, want the one it had", got)
				}
				if err := d.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
			}
			after := filesBeside(t, path)
			if err != nil && !maps.Equal(after, before) {
				t.Error("the files are no longer what they were, byte for byte")
			}
			if len(after) != len(before) {
				t.Errorf("%d files, want the %d there were: nothing is set aside", len(after), len(before))
			}
			s.assertOnlyError(t, tt.says)
			// What the first try said stays on record, whatever the second one does.
			s.assertLogged(t, "info", damaged.Error())
		})
	}
}

func TestOpenRefusesASymbolicLinkToAFileItCannotRead(t *testing.T) {
	// Arrange
	target := filepath.Join(t.TempDir(), "notes")
	if err := os.WriteFile(target, []byte("this is not a SQLite database"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	before := filesBeside(t, path)

	// Act
	s, err := refusedOpen(t, path)

	// Assert
	if !unreadableDatabase(err) {
		t.Errorf("Open = %v, want SQLite's word on the file", err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("Lstat = %v, %v; want the link still there", info, err)
	}
	if after := filesBeside(t, path); !maps.Equal(after, before) {
		t.Error("the files are no longer what they were, byte for byte")
	}
	s.assertOnlyError(t, "is not a regular file")
}

// versionThatCannotBeRead replaces the version by a value longer than SQLite
// lets any be, so reading it is what fails.
const versionThatCannotBeRead = `DROP TABLE schema_meta; CREATE TABLE schema_meta (size); INSERT INTO schema_meta VALUES (4000000000);
 ALTER TABLE schema_meta ADD COLUMN version AS (zeroblob(size))`

func TestAStartThatCannotReadTheVersionChangesNothing(t *testing.T) {
	// Arrange
	path := closedStore(t)
	pool, err := openPool("file:"+path, 1, "the database to change")
	if err != nil {
		t.Fatalf("openPool: %v", err)
	}
	if _, err := pool.Exec(versionThatCannotBeRead); err != nil {
		t.Fatalf("changing the version: %v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	before := filesBeside(t, path)

	// Act
	s, err := refusedOpen(t, path)

	// Assert
	if code, _ := sqliteCode(err); code != sqlite3.SQLITE_TOOBIG {
		t.Errorf("Open = %v, want the failure of the read", err)
	}
	if after := filesBeside(t, path); !maps.Equal(after, before) {
		t.Error("the files are no longer what they were, byte for byte")
	}
	s.assertOnlyError(t, "reading the schema's version")
}

func TestInspectSchemaTellsAStrangeVersionFromOneItCannotRead(t *testing.T) {
	for _, tt := range []struct {
		name string
		meta string
		want int
		code int
	}{
		{"a version", `UPDATE schema_meta SET version = 5`, 5, 0},
		{"a table without a version", `DROP TABLE schema_meta; CREATE TABLE schema_meta (other)`, 0, 0},
		{"a version that is no number", `DROP TABLE schema_meta; CREATE TABLE schema_meta (version); INSERT INTO schema_meta VALUES ('eight')`, 0, 0},
		{"no row", `DELETE FROM schema_meta`, 0, 0},
		{"a version whose reading fails", versionThatCannotBeRead, 0, sqlite3.SQLITE_TOOBIG},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			if _, err := d.sql.Exec(tt.meta); err != nil {
				t.Fatalf("%s: %v", tt.meta, err)
			}

			// Act
			version, _, err := d.inspectSchema(ctx())

			// Assert
			if code, _ := sqliteCode(err); code != tt.code || version != tt.want || (err == nil) != (tt.code == 0) {
				t.Fatalf("inspectSchema = version %d, %v; want version %d and SQLite's code %d", version, err, tt.want, tt.code)
			}
		})
	}
}

func TestOpenRefusesADirectoryAtTheDatabasePathAndLeavesItIntact(t *testing.T) {
	// Arrange: somebody's directory, with something in it, sits at --db.
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("stage a directory: %v", err)
	}
	witness := filepath.Join(path, "somebody-elses-file")
	if err := os.WriteFile(witness, []byte("do not delete me"), 0o600); err != nil {
		t.Fatalf("stage the directory's contents: %v", err)
	}
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // test teardown
		t.Fatal("OpenWithOptions over a directory succeeded, want a refusal")
	}
	if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() {
		t.Fatalf("the directory at the path is gone or replaced: %v", statErr)
	}
	if _, statErr := os.Stat(witness); statErr != nil {
		t.Fatalf("the directory's contents were removed: %v", statErr)
	}
	s.assertOnlyError(t, "left as they are, because nothing says")
}

func TestOpenRemovesTheWalSiblingsOfAnUnreadableDatabase(t *testing.T) {
	// Arrange: SQLite opening a fresh database beside a stale WAL is how a
	// "recreated" store comes up carrying fragments of the one it replaced.
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.WriteFile(name, []byte("garbage"), 0o600); err != nil {
			t.Fatalf("stage %q: %v", name, err)
		}
	}
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert: whatever WAL files exist now are this database's own, not the
	// staged bytes.
	if data, readErr := os.ReadFile(path + "-wal"); readErr == nil && string(data) == "garbage" {
		t.Fatal("the stale -wal survived the recreate")
	}
	if data, readErr := os.ReadFile(path + "-shm"); readErr == nil && string(data) == "garbage" {
		t.Fatal("the stale -shm survived the recreate")
	}
	s.assertOnlyError(t, "it is set aside as ")
}

// TestRemoveDatabaseFilesTakesTheWalSiblingsToo is about the removal alone:
// over a whole open SQLite clears a stale WAL beside an empty database itself,
// so what the store removed cannot be told from the outside.
func TestRemoveDatabaseFilesTakesTheWalSiblingsToo(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.WriteFile(name, []byte("stale"), 0o600); err != nil {
			t.Fatalf("stage %q: %v", name, err)
		}
	}

	// Act
	err := removeDatabaseFiles(path)

	// Assert
	if err != nil {
		t.Fatalf("removeDatabaseFiles: %v", err)
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading the directory: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("left behind = %v, want the database and both its siblings removed", left)
	}
}

func TestOpenStillFailsWhenTheRecreateItselfCannotSucceed(t *testing.T) {
	// Arrange: the nuke happens ONCE. A second failure after a clean recreate is
	// a real problem — an unwritable directory, a full disk — and is returned
	// rather than retried forever.
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
		t.Fatalf("stage garbage: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	s, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // test teardown
		t.Fatal("OpenWithOptions succeeded on a read-only directory holding a garbage file")
	}
	s.assertOnlyError(t, "so the store does not start")
}

func TestOpenStatesTheFailureToRecreateAfterTheSupersededFileIsGone(t *testing.T) {
	// Arrange: a superseded database that is removed successfully, and a
	// recreate that then fails. At that point there is no database at all, so
	// the failure is stated here rather than left to whatever the caller does
	// with the error.
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	first, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if _, err := first.sql.Exec(fmt.Sprintf(`UPDATE schema_meta SET version = %d`, SchemaVersion-1)); err != nil {
		t.Fatalf("restamp: %v", err)
	}
	first.Close() //nolint:errcheck // reopened below
	previous := reopenAfterNuke
	t.Cleanup(func() { reopenAfterNuke = previous })
	reopenAfterNuke = func(poolDSNs, string, *logging.Logger, Options, func() int64) (*DB, error) {
		return nil, errors.New("no space left on device")
	}
	s, reopenLog := newSink(t)

	// Act
	d, err := OpenWithOptions(path, reopenLog, Options{unsynced: true})

	// Assert
	if err == nil {
		d.Close() //nolint:errcheck // the open should not have succeeded
		t.Fatal("OpenWithOptions succeeded though the recreate failed")
	}
	s.assertLogged(t, "error", "could not be recreated at version=")
}

// restamped changes the version a closed store is stamped with.
func restamped(t *testing.T, path string, version int) {
	t.Helper()
	pool, err := openPool("file:"+path, 1, "the database to stamp")
	if err != nil {
		t.Fatalf("openPool: %v", err)
	}
	defer pool.Close() //nolint:errcheck // test teardown
	if _, err := pool.Exec(`UPDATE schema_meta SET version = ?`, version); err != nil {
		t.Fatalf("restamp: %v", err)
	}
}

func TestAnUnusableDatabaseIsNotReplacedWhileTheOldFileIsKept(t *testing.T) {
	for _, tt := range []struct {
		name   string
		spoil  func(t *testing.T, path string)
		remedy string
	}{
		{"a file that is no database", func(t *testing.T, path string) { writeFile(t, path) }, "repair it from that file"},
		{"a newer build's, after a rollback", func(t *testing.T, path string) { restamped(t, path, SchemaVersion+1) }, "start that build"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := closedStore(t)
			tt.spoil(t, path)
			writeFile(t, path+keptFileSuffix)
			spoiled, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}

			// Act
			s, openErr := refusedOpen(t, path)

			// Assert
			s.assertLogged(t, "error", tt.remedy)
			if said := openErr.Error(); !strings.Contains(said, path+keptFileSuffix) || !strings.Contains(said, tt.remedy) {
				t.Errorf("Open = %v, want it to name the kept file and to say %q", openErr, tt.remedy)
			}
			if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, spoiled) {
				t.Errorf("the live file is not what it was: %v", err)
			}
			if !exists(t, path+keptFileSuffix) {
				t.Error("the kept file is gone")
			}

			// And without that file the start replaces it as ever.
			if err := os.Remove(path + keptFileSuffix); err != nil {
				t.Fatalf("Remove: %v", err)
			}
			back, said := reopen(t, path)
			if held := scalar[int](t, back, `SELECT count(*) FROM entry`); held != 0 {
				t.Errorf("the store holds %d entries, want a new one", held)
			}
			said.assertLogged(t, "error", "it is set aside as ")
		})
	}
}

func TestASupersededDatabaseTakesItsKeptFileAlong(t *testing.T) {
	// Arrange
	path := closedStore(t)
	restamped(t, path, SchemaVersion-1)
	writeFile(t, path+keptFileSuffix)

	// Act
	back, s := reopen(t, path)

	// Assert
	s.assertLogged(t, "info", "the on-disk schema is a superseded version")
	if held := scalar[int](t, back, `SELECT count(*) FROM entry`); held != 0 {
		t.Errorf("the store holds %d entries, want a new one", held)
	}
	if exists(t, path+keptFileSuffix) {
		t.Error("the kept file is still there")
	}
}

// ---- the synthetic corpus a latency bound is measured against ----

// syntheticCorpusRows is how big the corpus a latency bound is proved against
// is: the owner's store carried 225k `entry` rows and 318k `write_ledger` rows
// when a 30-row batch was reported over budget, and a bound proved on a corpus
// SMALLER than the one that produced the report proves nothing about it. 600k
// of each is comfortably past what the box has ever held.
const syntheticCorpusRows = 600_000

// syntheticCorpusFiles is how many source files the corpus is spread across.
// It is the store's own shape: the owner's `cursor` table held 2844 rows, and
// the number matters because the ledger's retention window is a per-FILE
// question — the sweep's plan is driven by this table, so a corpus with one
// file would flatter it.
const syntheticCorpusFiles = 2800

// syntheticCorpusOffsetStep is how far apart two consecutive ledger rows of one
// file sit. A retention window expressed as a multiple of it is how a test says
// "only the oldest N writes per file are prunable".
const syntheticCorpusOffsetStep = 4096

// seedSyntheticCorpus fills `entry`, `write_ledger` and `cursor` with a corpus
// the size of a real one, DIRECTLY rather than through WriteBatch.
//
// THE POINT IS THE INDEX DEPTH THE MEASURED STATEMENT SEES, not how the rows
// got there — every other test in this package writes through the real path,
// and driving 600k rows through it would cost 20k transactions to arrive at
// exactly the same b-trees. The rows are inserted from a recursive CTE in one
// transaction so the fixture costs seconds rather than minutes.
//
// Ledger offsets ascend per file, so `spread` is how far the newest row of a
// file sits above its oldest: a retention window narrower than the spread makes
// the older rows prunable, which is what gives a sweep real work to do.
func seedSyntheticCorpus(t *testing.T, d *DB) (spread int64) {
	t.Helper()
	const offsetStep = syntheticCorpusOffsetStep
	spread = int64(syntheticCorpusRows/syntheticCorpusFiles) * offsetStep

	tx, err := d.sql.Begin()
	if err != nil {
		t.Fatalf("seeding the corpus: %v", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful Commit

	const seqCTE = `WITH RECURSIVE seq(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM seq WHERE n < ?) `
	statements := []struct {
		what string
		sql  string
		args []any
	}{
		{
			what: "entry rows",
			sql: seqCTE + `INSERT INTO entry
			  (position, upsert_key, write_id, write_seq, plane, kind, book_agent_id, run_id, top_level, frame,
			   first_inserted_at_ms, last_written_at_ms)
			  SELECT n+1, 'corpus-key-'||n, 'corpus-write-'||n, n+1, 2, 'page_line',
			         'corpus-agent-'||(n % ?), NULL, NULL, x'00', ?, ?
			    FROM seq`,
			args: []any{syntheticCorpusRows - 1, syntheticCorpusFiles, testNow, testNow},
		},
		{
			what: "write_ledger rows",
			sql: seqCTE + `INSERT INTO write_ledger
			  (write_id, upsert_key, write_seq, applied_at_ms, source_file_id, source_offset)
			  SELECT 'corpus-write-'||n, 'corpus-key-'||n, n+1, ?,
			         'corpus-file-'||(n % ?), (n / ?) * ?
			    FROM seq`,
			args: []any{syntheticCorpusRows - 1, testNow, syntheticCorpusFiles, syntheticCorpusFiles, offsetStep},
		},
		{
			what: "cursor rows",
			sql: seqCTE + `INSERT INTO cursor (file_id, path, offset, carry, updated_at_ms)
			  SELECT 'corpus-file-'||n, '/corpus/'||n||'.jsonl', ?, NULL, ?
			    FROM seq`,
			args: []any{syntheticCorpusFiles - 1, spread, testNow},
		},
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement.sql, statement.args...); err != nil {
			t.Fatalf("seeding the corpus (%s): %v", statement.what, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seeding the corpus: %v", err)
	}
	return spread
}

// thirtyRowFileBatch is the batch shape the owner's slow-query warning named: a
// sidecar's file-plane batch of thirty page lines with the cursor advance they
// were read behind.
func thirtyRowFileBatch(tag string, fileID string, offset int64) *storev1.EntryBatch {
	entries := make([]*storev1.StoreEntry, 0, 30)
	for i := 0; i < 30; i++ {
		key := fmt.Sprintf("%s-%d", tag, i)
		entry := onFilePlane(pageEntry(key, key, "agent-1", frameItem(activityFrame("agent-1", "act-"+key, prose()))))
		entries = append(entries, entry)
	}
	return &storev1.EntryBatch{
		Entries:       entries,
		CursorAdvance: &storev1.CursorState{FileId: fileID, Path: "/corpus/live.jsonl", Offset: offset, Conversion: currentConversion()},
	}
}

// queryPlan renders SQLite's plan for one statement as one line per step, so a
// test can state which rows of which table a statement is allowed to touch.
//
// A PLAN IS A STRUCTURAL ASSERTION AND A DURATION IS NOT. The cost of a table
// SCAN is invisible on a warm, quiet box and ruinous on the owner's loaded one
// — the same sweep batch measured 111ms here and 1464ms there — so a wall-clock
// bound cannot tell a seek from a scan, while the plan says it outright and says
// it the same way on every machine.
func queryPlan(t *testing.T, d *DB, statement string, args ...any) string {
	t.Helper()
	rows, err := d.sql.Query("EXPLAIN QUERY PLAN "+statement, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN %s: %v", statement, err)
	}
	defer rows.Close() //nolint:errcheck // the deferred close of a read
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scanning a plan row: %v", err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating plan rows: %v", err)
	}
	return strings.Join(plan, "\n")
}

// assertNoTableScan fails unless every step of the plan is an indexed seek.
// SQLite writes a full walk as "SCAN <table>" and an indexed lookup as
// "SEARCH <table> USING …", so the vocabulary is the assertion.
func assertNoTableScan(t *testing.T, what, plan string) {
	t.Helper()
	for _, step := range strings.Split(plan, "\n") {
		if strings.HasPrefix(strings.TrimSpace(step), "SCAN ") {
			t.Fatalf("%s walks a whole table or index instead of seeking:\n%s", what, plan)
		}
	}
}

// assertNoAutomaticIndex fails if the plan builds an AUTOMATIC index: SQLite's
// answer to a join or correlated lookup on a column no real index covers, which
// it builds from a full scan on EVERY run and throws away after it. That is the
// cost the lineage indexes remove from live_work (264-498ms per call on the
// owner's box), and a plan is the only place it shows up the same way on every
// machine.
func assertNoAutomaticIndex(t *testing.T, what, plan string) {
	t.Helper()
	if strings.Contains(plan, "AUTOMATIC") {
		t.Fatalf("%s builds an automatic index on every run instead of seeking a real one:\n%s", what, plan)
	}
}

// ---- connection pragmas ----

// pragmaOn reads one integer pragma on one connection.
func pragmaOn(t *testing.T, conn *sql.Conn, name string) int64 {
	t.Helper()
	var value int64
	if err := conn.QueryRowContext(ctx(), "PRAGMA "+name).Scan(&value); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return value
}

func TestTheWriteConnectionRunsNoAutocheckpoint(t *testing.T) {
	// Arrange
	d, _ := newDurableFileStore(t)
	conn, err := d.sql.Conn(ctx())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer conn.Close() //nolint:errcheck // best-effort test teardown

	// Act
	pages := pragmaOn(t, conn, "wal_autocheckpoint")

	// Assert
	if pages != 0 {
		t.Fatalf("wal_autocheckpoint = %d, want 0: checkpoints are the store's bulk job, never a commit's", pages)
	}
}

func TestTheWriteConnectionLimitsTheWALFileItLeavesBehind(t *testing.T) {
	// Arrange
	d, _ := newDurableFileStore(t)
	conn, err := d.sql.Conn(ctx())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer conn.Close() //nolint:errcheck // best-effort test teardown

	// Act
	limit := pragmaOn(t, conn, "journal_size_limit")

	// Assert
	if limit != JournalSizeLimitBytes {
		t.Fatalf("journal_size_limit = %d, want %d", limit, JournalSizeLimitBytes)
	}
}

// TestEveryConnectionCarriesTheCacheAndMapSizes holds two read connections open
// at once, so the second is a genuinely new connection of the pool rather than
// the first one handed back.
func TestEveryConnectionCarriesTheCacheAndMapSizes(t *testing.T) {
	d, _ := newDurableFileStore(t)
	firstRead, err := d.read.current().Conn(ctx())
	if err != nil {
		t.Fatalf("read Conn: %v", err)
	}
	defer firstRead.Close() //nolint:errcheck // best-effort test teardown
	secondRead, err := d.read.current().Conn(ctx())
	if err != nil {
		t.Fatalf("second read Conn: %v", err)
	}
	defer secondRead.Close() //nolint:errcheck // best-effort test teardown
	write, err := d.sql.Conn(ctx())
	if err != nil {
		t.Fatalf("write Conn: %v", err)
	}
	defer write.Close() //nolint:errcheck // best-effort test teardown

	tests := []struct {
		name   string
		conn   *sql.Conn
		pragma string
		want   int64
	}{
		{"the write connection's cache", write, "cache_size", -WriteCacheKiB},
		{"the write connection's map", write, "mmap_size", MmapSizeBytes},
		{"a read connection's cache", firstRead, "cache_size", -ReadCacheKiB},
		{"a read connection's map", firstRead, "mmap_size", MmapSizeBytes},
		{"a second read connection's cache", secondRead, "cache_size", -ReadCacheKiB},
		{"a second read connection's map", secondRead, "mmap_size", MmapSizeBytes},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := pragmaOn(t, test.conn, test.pragma)

			// Assert
			if got != test.want {
				t.Fatalf("PRAGMA %s = %d, want %d", test.pragma, got, test.want)
			}
		})
	}
}

func TestTheCheckpointConnectionCarriesItsPragmas(t *testing.T) {
	d, _ := newDurableFileStore(t)
	conn, err := d.ckpt.Conn(ctx())
	if err != nil {
		t.Fatalf("checkpoint Conn: %v", err)
	}
	defer conn.Close() //nolint:errcheck // best-effort test teardown

	tests := []struct {
		name   string
		pragma string
		want   int64
	}{
		{"it refuses every write", "query_only", 1},
		{"it syncs as the write connection does", "synchronous", 1},
		{"it answers an outside lock as the other connections do", "busy_timeout", 5000},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := pragmaOn(t, conn, test.pragma)

			// Assert
			if got != test.want {
				t.Fatalf("PRAGMA %s = %d, want %d", test.pragma, got, test.want)
			}
		})
	}
}

// TestTheTestRunSeamTurnsForcedFlushesOff pins that a store opened with the
// test run's seam syncs nothing on either connection that writes pages.
func TestTheTestRunSeamTurnsForcedFlushesOff(t *testing.T) {
	d, _ := newFileStore(t)
	tests := []struct {
		name string
		pool *sql.DB
	}{
		{"the write connection", d.sql},
		{"the checkpoint connection", d.ckpt},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			conn, err := test.pool.Conn(ctx())
			if err != nil {
				t.Fatalf("Conn: %v", err)
			}
			defer conn.Close() //nolint:errcheck // best-effort test teardown

			// Act
			got := pragmaOn(t, conn, "synchronous")

			// Assert
			if got != 0 {
				t.Fatalf("PRAGMA synchronous = %d, want 0 (OFF)", got)
			}
		})
	}
}

// TestTheWriteConnectionSyncsNormallyInProduction pins the production sync
// level the test run's seam departs from.
func TestTheWriteConnectionSyncsNormallyInProduction(t *testing.T) {
	// Arrange
	d, _ := newDurableFileStore(t)
	conn, err := d.sql.Conn(ctx())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer conn.Close() //nolint:errcheck // best-effort test teardown

	// Act
	got := pragmaOn(t, conn, "synchronous")

	// Assert
	if got != 1 {
		t.Fatalf("PRAGMA synchronous = %d, want 1 (NORMAL)", got)
	}
}

func TestTheCheckpointConnectionIsOneConnection(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	limit := d.ckpt.Stats().MaxOpenConnections

	// Assert
	if limit != 1 {
		t.Fatalf("the checkpoint pool allows %d connections, want 1", limit)
	}
}

func TestTheCheckpointConnectionRefusesAWrite(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	_, err := d.ckpt.ExecContext(ctx(), `UPDATE schema_meta SET version = 99`)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Fatalf("the checkpoint connection answered a write with %v, want SQLite's readonly refusal", err)
	}
}

func TestCloseClosesTheCheckpointConnection(t *testing.T) {
	// Arrange
	_, log := newSink(t)
	d, err := OpenWithOptions(filepath.Join(t.TempDir(), "store.db"), log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}

	// Act
	err = d.Close()

	// Assert
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if pingErr := d.ckpt.Ping(); pingErr == nil || !strings.Contains(pingErr.Error(), "database is closed") {
		t.Fatalf("the checkpoint connection answered a ping after Close with %v, want it closed", pingErr)
	}
}

// ownDescriptors are the store's own descriptors on its files, each opened on
// first use.
var ownDescriptors = []struct {
	name string
	open func(*DB) error
	held func(*DB) *os.File
	says string
}{
	{"the WAL-index", func(d *DB) error { _, err := d.readWAL(); return err }, func(d *DB) *os.File { return d.wal.shm }, "closing the WAL-index descriptor failed"},
	{"the database file", (*DB).syncDatabaseFile, func(d *DB) *os.File { return d.dbFile }, "closing the database file's descriptor failed"},
}

func TestCloseReleasesTheStoresOwnDescriptors(t *testing.T) {
	for _, tt := range ownDescriptors {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			if err := tt.open(d); err != nil {
				t.Fatalf("opening the descriptor: %v", err)
			}
			f := tt.held(d)

			// Act
			err := d.Close()

			// Assert
			if err != nil {
				t.Fatalf("Close: %v", err)
			}
			if f == nil || tt.held(d) != nil {
				t.Fatalf("the descriptor was never opened or was not released: before=%v after=%v", f, tt.held(d))
			}
			if _, statErr := f.Stat(); !errors.Is(statErr, os.ErrClosed) {
				t.Fatalf("the descriptor is still open after Close: %v", statErr)
			}
		})
	}
}

func TestCloseReportsADescriptorThatWillNotClose(t *testing.T) {
	for _, tt := range ownDescriptors {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a descriptor already closed, so closing it again fails.
			d, s := newFileStore(t)
			if err := tt.open(d); err != nil {
				t.Fatalf("opening the descriptor: %v", err)
			}
			tt.held(d).Close() //nolint:errcheck // closed early on purpose

			// Act
			err := d.Close()

			// Assert
			if !errors.Is(err, ErrStorage) {
				t.Fatalf("Close = %v, want a storage failure", err)
			}
			s.assertLogged(t, "error", tt.says)
		})
	}
}

// ---- the in-place tables ----

// TestEveryTableHasARowid reads the schema production creates: a row that
// changes is told apart from the others by its rowid (inPlaceTables).
func TestEveryTableHasARowid(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	listed, err := d.scanStrings(ctx(), `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table'`)
	if err != nil {
		t.Fatalf("listing the tables: %v", err)
	}
	without, err := d.scanStrings(ctx(), `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table' AND wr = 1`)
	if err != nil {
		t.Fatalf("listing the tables without a rowid: %v", err)
	}

	// Assert
	for _, table := range schemaTables {
		if !contains(listed, table) {
			t.Errorf("the listing %v lacks %s, so it proves nothing about it", listed, table)
		}
	}
	if len(without) != 0 {
		t.Errorf("tables without a rowid = %v, want none", without)
	}
}

// preConversionDatabase writes a database carrying SchemaVersion's tables and
// one entry row but NOT cursor_conversion — the shape the owner's events.db had
// before the conversion heal — and returns its path, closed.
func preConversionDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return testNow }})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	writeOK(t, d, pageEntry("w1", "u1", "agent-1", frameItem(activityFrame("agent-1", "act-1", prose()))))
	if _, err := d.sql.Exec(`DROP TABLE cursor_conversion`); err != nil {
		t.Fatalf("dropping cursor_conversion: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return path
}

func TestOpenBuildsAMissingInPlaceTableOnAPreExistingDatabase(t *testing.T) {
	// Arrange
	path := preConversionDatabase(t)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	tables, err := d.scanStrings(ctx(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'cursor_conversion'`)
	if err != nil || len(tables) != 1 {
		t.Fatalf("cursor_conversion present = %v (err %v), want it built in place", tables, err)
	}
}

func TestOpenKeepsTheRowsOfADatabaseItBuildsAnInPlaceTableOn(t *testing.T) {
	// Arrange: the build is IN PLACE — nothing already stored is discarded.
	path := preConversionDatabase(t)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry WHERE upsert_key = 'u1'`); got != 1 {
		t.Fatalf("rows = %d, want the stored row kept", got)
	}
}

// prePlaceDatabase writes a database carrying one booked row and one unbooked
// row but NOT entry_place — the shape the owner's events.db had before
// conversation places — and returns its path, closed. The rows are written at
// the receipt instant `receivedAt`.
func prePlaceDatabase(t *testing.T, receivedAt int64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	_, log := newSink(t)
	d, err := OpenWithOptions(path, log, Options{unsynced: true, Now: func() int64 { return receivedAt }})
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	writeOK(t, d, pageEntry("w1", "u1", "agent-1", frameItem(activityFrame("agent-1", "act-1", prose()))))
	writeOK(t, d, sessionUpdateEntry("w2", "u2"))
	if _, err := d.sql.Exec(`DROP TABLE entry_place`); err != nil {
		t.Fatalf("dropping entry_place: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return path
}

func TestOpenPlacesEveryBookedRowAtItsReceiptInstantWhenItBuildsThePlaceIndex(t *testing.T) {
	// Arrange
	path := prePlaceDatabase(t, 1234)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	lines, err := d.LinesSince(ctx(), "agent-1", 0)
	if err != nil {
		t.Fatalf("LinesSince: %v", err)
	}
	if got := lines[0].Line.GetReceivedPlace(); got.GetAtMs() != 1234 || got.GetOrdinal() != 0 {
		t.Fatalf("place = %v, want received 1234.0", lines[0].Line.GetPlace())
	}
}

func TestOpenLeavesUnbookedRowsUnplacedWhenItBuildsThePlaceIndex(t *testing.T) {
	// Arrange
	path := prePlaceDatabase(t, 1234)
	_, log := newSink(t)

	// Act
	d, err := OpenWithOptions(path, log, Options{unsynced: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close() //nolint:errcheck // test teardown

	// Assert
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry_place`); got != 1 {
		t.Fatalf("place rows = %d, want only the booked row's", got)
	}
}

// ---- opening a pool ----

func TestOpenPoolCapsThePoolAtTheConnectionsAsked(t *testing.T) {
	tests := []struct {
		name    string
		maxOpen int
		want    int
	}{
		{name: "a pool capped at one connection", maxOpen: 1, want: 1},
		{name: "an uncapped pool", maxOpen: 0, want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			dsn := "file:" + filepath.Join(t.TempDir(), "pool.db")

			// Act
			pool, err := openPool(dsn, test.maxOpen, "the test pool")

			// Assert
			if err != nil {
				t.Fatalf("openPool: %v", err)
			}
			defer pool.Close() //nolint:errcheck // best-effort test teardown
			if got := pool.Stats().MaxOpenConnections; got != test.want {
				t.Fatalf("MaxOpenConnections = %d, want %d", got, test.want)
			}
		})
	}
}

func TestOpenPoolRefusesAPoolThatCannotBePinged(t *testing.T) {
	// Arrange: a file inside a directory that does not exist.
	dsn := "file:" + filepath.Join(t.TempDir(), "missing", "pool.db")

	// Act
	pool, err := openPool(dsn, 1, "the test pool")

	// Assert
	if pool != nil || !errors.Is(err, ErrStorage) {
		t.Fatalf("openPool = %v, %v; want no pool and a storage failure", pool, err)
	}
	if !strings.Contains(err.Error(), "pinging the test pool") {
		t.Fatalf("openPool error = %v, want it to name the ping of the pool", err)
	}
}

// TestEveryPoolIsOpenedThroughOpenPool holds the call sites to the helper: a
// pool opened by hand could skip the Ping or leak its handle on failure.
func TestEveryPoolIsOpenedThroughOpenPool(t *testing.T) {
	// Arrange
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	opens := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", file, err)
		}

		// Act
		opens += strings.Count(string(body), "sql.Open(")
	}

	// Assert
	if opens != 1 {
		t.Fatalf("production source calls sql.Open %d times; only openPool may", opens)
	}
}

func TestOpenAtRefusesACheckpointConnectionThatCannotOpen(t *testing.T) {
	// Arrange: the write and read DSNs name a good file, the checkpoint DSN
	// one in a directory that does not exist.
	_, log := newSink(t)
	path := filepath.Join(t.TempDir(), "store.db")
	dsns := poolDSNs{
		write:      "file:" + path,
		read:       "file:" + path,
		checkpoint: "file:" + filepath.Join(t.TempDir(), "missing", "store.db"),
	}

	// Act
	d, err := openAt(dsns, path, log, Options{}, func() int64 { return testNow })

	// Assert
	if d != nil || !errors.Is(err, ErrStorage) {
		t.Fatalf("openAt = %v, %v; want no store and a storage failure", d, err)
	}
	if !strings.Contains(err.Error(), "the checkpoint connection on") {
		t.Fatalf("openAt error = %v, want it to name the checkpoint connection", err)
	}
}

// ---- closing every handle ----

func TestCloseReportsEveryHandleThatWillNotClose(t *testing.T) {
	tests := []struct {
		name    string
		handle  func(d *DB) *sql.DB
		logged  string
		wrapped string
	}{
		{"the read pool", func(d *DB) *sql.DB { return d.read.current() }, "closing the SQLite read pool failed", "closing the read pool"},
		{"the checkpoint connection", func(d *DB) *sql.DB { return d.ckpt }, "closing the SQLite checkpoint connection failed", "closing the checkpoint connection"},
		{"the write handle", func(d *DB) *sql.DB { return d.sql }, "closing SQLite database failed", "closing the database"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: the named handle closes but reports a failure.
			s, log := newSink(t)
			d, err := OpenWithOptions(filepath.Join(t.TempDir(), "store.db"), log, Options{unsynced: true, Now: func() int64 { return testNow }})
			if err != nil {
				t.Fatalf("OpenWithOptions: %v", err)
			}
			failing := test.handle(d)
			d.closeHandle = func(pool *sql.DB) error {
				closeErr := pool.Close()
				if pool == failing {
					return errors.New("disk I/O error (10)")
				}
				return closeErr
			}

			// Act
			err = d.Close()

			// Assert
			if !errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), test.wrapped) {
				t.Fatalf("Close = %v, want a storage failure naming %q", err, test.wrapped)
			}
			s.assertLogged(t, "error", test.logged)
			for name, pool := range map[string]*sql.DB{"read": d.read.current(), "checkpoint": d.ckpt, "write": d.sql} {
				if pingErr := pool.Ping(); pingErr == nil {
					t.Fatalf("the %s handle is still open after a failed Close", name)
				}
			}
		})
	}
}

// TestEveryHandleClosesThroughClosePool holds Close to the helper: a handle
// closed by hand could drop its failure or skip the record.
func TestEveryHandleClosesThroughClosePool(t *testing.T) {
	// Arrange
	body, err := os.ReadFile("db.go")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	src := string(body)

	// Act
	viaHelper := strings.Count(src, "d.closePool(")

	// Assert
	if viaHelper != 3 {
		t.Fatalf("Close closes %d handles through closePool, want 3", viaHelper)
	}
	for _, direct := range []string{"d.read.Close()", "d.ckpt.Close()", "d.sql.Close()"} {
		if strings.Contains(src, direct) {
			t.Fatalf("db.go calls %s directly; only closePool may close a handle", direct)
		}
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
