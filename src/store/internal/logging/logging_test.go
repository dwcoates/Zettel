package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/clock/clocktest"
	"zettel/logging/logsite"
	"zettel/logging/repeats"
	"zettel/logging/rolltest"
)

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

type shortWriter struct{ writes int }

func (w *shortWriter) Write(p []byte) (int, error) {
	w.writes++
	if len(p) > 3 {
		return 3, nil
	}
	return len(p), nil
}

func TestLogFormatsBoundAndRecordContext(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false).With(Fields{
		Component: "db", DatabasePath: "/tmp/events.db", Table: "event",
	})
	at := time.Date(2026, 7, 28, 12, 34, 56, 789000000, time.UTC)
	log.clock = func() time.Time { return at }
	log.pid = func() int { return 84 }

	log.Log(Fields{VendorSessionID: "vendor-session", Producer: "sidecar", Operation: "write-batch"}, "accepted={accepted}", Values{"accepted": 2})

	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("persistent record is not JSON: %v\n%s", err, file.String())
	}
	if got.Timestamp != at.Local().Format(sharedlogging.TimestampLayout) || got.Runtime != "store" || got.PID != 84 {
		t.Fatalf("runtime identity = %#v", got)
	}
	if got.Level != "info" || got.Verbosity != "normal" || got.Operation != "write-batch" || got.Message != "accepted=2" {
		t.Fatalf("record fields = %#v", got)
	}
	if got.Context["vendor_session_id"] != "vendor-session" || got.Context["component"] != "db" || got.Context["db"] != "/tmp/events.db" || got.Context["table"] != "event" || got.Context["producer"] != "sidecar" {
		t.Fatalf("record attribution = %#v", got)
	}
	if stderr.String() != file.String() {
		t.Fatalf("normal routing differs: file=%q stderr=%q", file.String(), stderr.String())
	}
}

func TestEveryRecordNamesTheStoreAndItsProcess(t *testing.T) {
	// Arrange: a logger exactly as the store builds it, its process id
	// included.
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	// Act.
	log.Log(Fields{Operation: "store.watch"}, "replay finished", nil)

	// Assert.
	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v: %q", err, file.String())
	}
	if got.Runtime != "store" || got.PID != os.Getpid() {
		t.Fatalf("runtime = %q, pid = %d; want store and %d", got.Runtime, got.PID, os.Getpid())
	}
}

func TestLogMarshalsCorrelationAndTerminalAttributionExactly(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false).With(Fields{
		ZettelSessionID: "agent-1",
		RequestID:       "request-1",
		AgentID:         "agent-value",
		BookAgentID:     "book-value",
		WriteID:         "write-value",
		UpsertKey:       "upsert-value",
		Position:        "sip1-2a",
		WriteSeq:        12,
		Delivered:       2,
	})
	at := time.Date(2026, 7, 28, 12, 34, 56, 789000000, time.UTC)
	log.clock = func() time.Time { return at }
	log.pid = func() int { return 84 }

	log.Log(Fields{
		Component:      "fanout",
		TerminalOwner:  "subscriber",
		TerminalReason: "completed",
		ErrorCause:     "connection reset",
		Operation:      "store.watch",
	}, "replay finished", nil)

	var got map[string]any
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v: %q", err, file.String())
	}
	want := map[string]any{
		"timestamp":         at.Local().Format(sharedlogging.TimestampLayout),
		"runtime":           "store",
		"pid":               float64(84),
		"level":             "info",
		"verbosity":         "normal",
		"operation":         "store.watch",
		"message":           "replay finished",
		"site":              logsite.Key(Runtime, "zettel/shim-store/internal/logging.TestLogMarshalsCorrelationAndTerminalAttributionExactly", "replay finished"),
		"template":          "replay finished",
		"zettel_session_id": "agent-1",
		"request_id":        "request-1",
		"context": map[string]any{
			"component":       "fanout",
			"agent_id":        "agent-value",
			"book_agent_id":   "book-value",
			"write_id":        "write-value",
			"upsert_key":      "upsert-value",
			"position":        "sip1-2a",
			"write_seq":       float64(12),
			"delivered":       float64(2),
			"terminal_owner":  "subscriber",
			"terminal_reason": "completed",
			"error":           "connection reset",
		},
	}
	assertJSONExactly(t, got, want)
}

func TestLogOmitsEmptyCorrelationAndTerminalAttribution(t *testing.T) {
	var file, stderr bytes.Buffer
	New(&file, &stderr, false).Log(Fields{Operation: "store.watch"}, "replay finished", nil)

	var got map[string]any
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v: %q", err, file.String())
	}
	context := got["context"].(map[string]any)
	for _, key := range []string{"agent_id", "book_agent_id", "write_id", "upsert_key", "position", "write_seq", "offset", "delivered", "terminal_owner", "terminal_reason", "error"} {
		if _, exists := context[key]; exists {
			t.Fatalf("context unexpectedly contains %q: %#v", key, context)
		}
	}
}

func TestLogMarshalsAggregateAgentAttribution(t *testing.T) {
	// Arrange.
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	// Act.
	log.Log(Fields{
		Operation:    "store.rpc.write-batch",
		AgentIDs:     []string{"agent-a", "agent-b"},
		BookAgentIDs: []string{"book-a", "book-b"},
	}, "accepted", nil)

	// Assert.
	var got map[string]any
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v: %q", err, file.String())
	}
	context := got["context"].(map[string]any)
	if fmt.Sprint(context["agent_ids"]) != "[agent-a agent-b]" {
		t.Fatalf("agent_ids = %#v, want both agents", context["agent_ids"])
	}
	if fmt.Sprint(context["book_agent_ids"]) != "[book-a book-b]" {
		t.Fatalf("book_agent_ids = %#v, want both books", context["book_agent_ids"])
	}
}

func TestLogMarshalsZeroDeliveredForTerminalRecordExactly(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)
	at := time.Date(2026, 7, 28, 12, 34, 56, 789000000, time.UTC)
	log.clock = func() time.Time { return at }
	log.pid = func() int { return 84 }

	log.Log(Fields{TerminalOwner: "subscriber", TerminalReason: "exhausted", Operation: "store.watch"}, "replay finished", nil)

	var got map[string]any
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v: %q", err, file.String())
	}
	want := map[string]any{
		"timestamp": at.Local().Format(sharedlogging.TimestampLayout),
		"runtime":   "store",
		"pid":       float64(84),
		"level":     "info",
		"verbosity": "normal",
		"operation": "store.watch",
		"message":   "replay finished",
		"site":      logsite.Key(Runtime, "zettel/shim-store/internal/logging.TestLogMarshalsZeroDeliveredForTerminalRecordExactly", "replay finished"),
		"template":  "replay finished",
		"context": map[string]any{
			"delivered":       float64(0),
			"terminal_owner":  "subscriber",
			"terminal_reason": "exhausted",
		},
	}
	assertJSONExactly(t, got, want)
}

func assertJSONExactly(t *testing.T, got, want map[string]any) {
	t.Helper()
	gotJSON, gotErr := json.Marshal(got)
	wantJSON, wantErr := json.Marshal(want)
	if gotErr != nil || wantErr != nil {
		t.Fatalf("marshal record=%v want=%v", gotErr, wantErr)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("record = %s\nwant = %s", gotJSON, wantJSON)
	}
}

func TestLogVerboseRequiresEnabledModeForBothSinks(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)
	log.LogVerbose(Fields{Operation: "tail"}, "queued={queued}", Values{"queued": 4})
	if file.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("disabled verbose mutated sinks: file=%q stderr=%q", file.String(), stderr.String())
	}

	enabled := New(&file, &stderr, true)
	enabled.LogVerbose(Fields{Operation: "tail"}, "queued={queued}", Values{"queued": 4})
	var verboseRecord record
	if err := json.Unmarshal(file.Bytes(), &verboseRecord); err != nil {
		t.Fatalf("persistent verbose record is not JSON: %v", err)
	}
	if verboseRecord.Level != "debug" || verboseRecord.Verbosity != "verbose" || verboseRecord.Operation != "tail" || verboseRecord.Message != "queued=4" {
		t.Fatalf("persistent verbose record = %#v", verboseRecord)
	}
	if file.String() != stderr.String() {
		t.Fatalf("enabled verbose routing differs: file=%q stderr=%q", file.String(), stderr.String())
	}
}

func TestLogLevelFiltersPersistentAndInteractiveSinksTogether(t *testing.T) {
	tests := []struct {
		name      string
		threshold sharedlogging.Level
		record    Fields
		want      bool
	}{
		{name: "debug excludes verbose", threshold: sharedlogging.LevelInfo, record: Fields{Operation: "tail"}, want: false},
		{name: "warn excludes info", threshold: sharedlogging.LevelWarn, record: Fields{Operation: "serve"}, want: false},
		{name: "warn includes warn", threshold: sharedlogging.LevelWarn, record: Fields{Operation: "retry", Level: "warn"}, want: true},
		{name: "error includes error", threshold: sharedlogging.LevelError, record: Fields{Operation: "abort", Level: "error"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			var file, stderr bytes.Buffer
			log := NewAtLevel(&file, &stderr, tt.threshold)

			// Act.
			if tt.record.Level == "" && tt.record.Operation == "tail" {
				log.LogVerbose(tt.record, "record", nil)
			} else {
				log.Log(tt.record, "record", nil)
			}

			// Assert.
			if got := file.Len() > 0; got != tt.want {
				t.Fatalf("persistent record present = %t, want %t: %q", got, tt.want, file.String())
			}
			if got := stderr.Len() > 0; got != tt.want {
				t.Fatalf("interactive record present = %t, want %t: %q", got, tt.want, stderr.String())
			}
		})
	}
}

func TestLogRejectsMissingOperationAndInvalidLevel(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)
	got := capturePanic(t, func() {
		log.Log(Fields{}, "record", nil)
	})
	if !strings.Contains(fmt.Sprint(got), "operation is required") {
		t.Fatalf("panic = %v, want missing operation", got)
	}
	got = capturePanic(t, func() {
		log.Log(Fields{Operation: "write", Level: "fatal"}, "record", nil)
	})
	if !strings.Contains(fmt.Sprint(got), "invalid level") {
		t.Fatalf("panic = %v, want invalid level", got)
	}
	got = capturePanic(t, func() {
		log.LogVerbose(Fields{}, "record", nil)
	})
	if !strings.Contains(fmt.Sprint(got), "operation is required") {
		t.Fatalf("disabled verbose panic = %v, want missing operation", got)
	}
	got = capturePanic(t, func() {
		log.LogVerbose(Fields{Operation: "write", Level: "fatal"}, "record", nil)
	})
	if !strings.Contains(fmt.Sprint(got), "invalid level") {
		t.Fatalf("disabled verbose panic = %v, want invalid level", got)
	}
	if file.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("invalid records mutated sinks: file=%q stderr=%q", file.String(), stderr.String())
	}
}

func TestLogFailsLoudlyWhenPersistentSinkCannotWrite(t *testing.T) {
	err := errors.New("disk full")
	var stderr bytes.Buffer
	got := capturePanic(t, func() {
		New(failingWriter{err}, &stderr, false).Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	})
	var emergency record
	if err := json.Unmarshal(stderr.Bytes(), &emergency); err != nil {
		t.Fatalf("emergency stderr is not JSON: %v: %q", err, stderr.String())
	}
	if emergency.Operation != "store.logging.sink-failure" || emergency.Level != "error" {
		t.Fatalf("emergency stderr record = %#v", emergency)
	}
	if !strings.Contains(fmt.Sprint(got), "disk full") {
		t.Fatalf("panic = %v, want persistent sink failure", got)
	}
}

func TestLogFailsLoudlyWhenStderrCannotWrite(t *testing.T) {
	var file bytes.Buffer
	err := errors.New("terminal closed")
	got := capturePanic(t, func() {
		New(&file, failingWriter{err}, false).Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	})
	if !strings.Contains(file.String(), "critical") {
		t.Fatalf("persistent record missing before stderr failure: %q", file.String())
	}
	if !strings.Contains(fmt.Sprint(got), "terminal closed") {
		t.Fatalf("panic = %v, want stderr sink failure", got)
	}
}

func TestLogReportsBothSinkFailures(t *testing.T) {
	fileErr := errors.New("disk full")
	stderrErr := errors.New("terminal closed")
	got := capturePanic(t, func() {
		New(failingWriter{fileErr}, failingWriter{stderrErr}, false).Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	})
	message := fmt.Sprint(got)
	if !strings.Contains(message, "disk full") || !strings.Contains(message, "terminal closed") {
		t.Fatalf("panic = %v, want both sink failures", got)
	}
}

func TestLogCompletesShortPersistentWritesAcrossBoundLoggers(t *testing.T) {
	file := &shortWriter{}
	var stderr bytes.Buffer
	log := New(file, &stderr, false)
	bound := log.With(Fields{Component: "db"})
	log.Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	if file.writes <= 1 {
		t.Fatalf("persistent writes = %d, want multiple writes", file.writes)
	}
	firstWrites := file.writes
	bound.Log(Fields{Operation: "write", Level: "error"}, "later critical", nil)
	if file.writes <= firstWrites {
		t.Fatalf("bound logger did not complete another record: writes=%d", file.writes)
	}
}

func TestLogCompletesShortTerminalWrite(t *testing.T) {
	var file bytes.Buffer
	stderr := &shortWriter{}
	New(&file, stderr, false).Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	if stderr.writes <= 1 {
		t.Fatalf("terminal writes = %d, want multiple writes", stderr.writes)
	}
	var record record
	if err := json.Unmarshal(file.Bytes(), &record); err != nil {
		t.Fatalf("durable error record is not JSON: %v", err)
	}
	if record.Level != "error" || record.Message != "critical" {
		t.Fatalf("durable critical record = %#v", record)
	}
}

func TestLoggerRejectsMissingDependencies(t *testing.T) {
	assertPanics := func(name string, call func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s did not panic", name)
			}
		}()
		call()
	}
	assertPanics("nil file", func() { New(nil, io.Discard, false) })
	assertPanics("nil stderr", func() { New(io.Discard, nil, false) })
	var logger *Logger
	assertPanics("nil With", func() { logger.With(Fields{}) })
	assertPanics("nil Log", func() { logger.Log(Fields{}, "record", nil) })
	assertPanics("nil LogVerbose", func() { logger.LogVerbose(Fields{}, "record", nil) })
}

func capturePanic(t *testing.T, call func()) any {
	t.Helper()
	var got any
	func() {
		defer func() { got = recover() }()
		call()
	}()
	if got == nil {
		t.Fatal("call did not panic")
	}
	return got
}

// canonicalTimestampPattern is the shared shape every Zettel runtime emits:
// RFC 3339, 24-hour clock, fixed-width microseconds, explicit numeric offset.
var canonicalTimestampPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}[+-]\d{2}:\d{2}$`)

func TestLogTimestampUsesCanonicalFixedWidthLayout(t *testing.T) {
	// Arrange: a whole second, whose subsecond digits RFC3339Nano would drop.
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)
	log.clock = func() time.Time { return time.Date(2026, 7, 28, 12, 34, 56, 0, time.UTC) }

	// Act
	log.Log(Fields{Operation: "ingest"}, "accepted", nil)

	// Assert
	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !canonicalTimestampPattern.MatchString(got.Timestamp) {
		t.Fatalf("timestamp = %q, want canonical layout", got.Timestamp)
	}
}

func TestLogTimestampUsesLocalZoneRatherThanUTC(t *testing.T) {
	// Arrange
	at := time.Date(2026, 7, 28, 12, 34, 56, 789000000, time.UTC)
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)
	log.clock = func() time.Time { return at }

	// Act
	log.Log(Fields{Operation: "ingest"}, "accepted", nil)

	// Assert
	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Timestamp != at.Local().Format(sharedlogging.TimestampLayout) || strings.HasSuffix(got.Timestamp, "Z") {
		t.Fatalf("timestamp = %q, want %q", got.Timestamp, at.Local().Format(sharedlogging.TimestampLayout))
	}
}

func TestStatementFamilyEmitsTheQueryTimingGroup(t *testing.T) {
	tests := []struct {
		name   string
		fields Fields
		want   map[string]any
	}{
		{
			name: "a statement family carries duration, rows and threshold",
			fields: Fields{
				Operation: "store.db.slow-query", Level: "warn",
				Statement: "replay", Duration: 900 * time.Millisecond, Rows: 4212, Threshold: 250 * time.Millisecond,
			},
			want: map[string]any{
				"statement": "replay", "duration_ms": float64(900),
				"rows": float64(4212), "threshold_ms": float64(250),
				"lock_wait_ms": float64(0),
			},
		},
		{
			name: "a queued statement reports the wait apart from the total",
			fields: Fields{
				Operation: "store.db.slow-query", Level: "warn",
				Statement: "write_batch", Duration: 3822 * time.Millisecond,
				LockWait: 3800 * time.Millisecond, Rows: 6, Threshold: 280 * time.Millisecond,
			},
			want: map[string]any{
				"statement": "write_batch", "duration_ms": float64(3822),
				"lock_wait_ms": float64(3800),
			},
		},
		{
			name: "a zero row count is reported as zero, never omitted",
			fields: Fields{
				Operation: "store.db.slow-query", Level: "warn",
				Statement: "cursor", Duration: 300 * time.Millisecond, Rows: 0, Threshold: 250 * time.Millisecond,
			},
			want: map[string]any{"statement": "cursor", "rows": float64(0), "unsynced_pages": nil},
		},
		{
			name: "a checkpoint carries the pages it had to sync for others",
			fields: Fields{
				Operation: "store.db.slow-query", Level: "info",
				Statement: "wal_checkpoint", Duration: 2 * time.Second, Rows: 85, Threshold: 1858 * time.Millisecond, UnsyncedPages: 16000,
			},
			want: map[string]any{"rows": float64(85), "unsynced_pages": float64(16000)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			var file, stderr bytes.Buffer
			log := New(&file, &stderr, false)

			// Act.
			log.Log(tc.fields, "slow", nil)

			// Assert.
			var got record
			if err := json.Unmarshal(file.Bytes(), &got); err != nil {
				t.Fatalf("record is not JSON: %v\n%s", err, file.String())
			}
			for key, value := range tc.want {
				if got.Context[key] != value {
					t.Fatalf("context[%q] = %#v, want %#v", key, got.Context[key], value)
				}
			}
		})
	}
}

func TestNoStatementFamilyOmitsTheQueryTimingGroup(t *testing.T) {
	// Arrange. Every ordinary store record would otherwise carry three zeroed
	// query-timing fields it has no query for.
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	// Act.
	log.Log(Fields{Operation: "open", Table: "event"}, "ready", nil)

	// Assert.
	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v\n%s", err, file.String())
	}
	for _, key := range []string{"statement", "duration_ms", "lock_wait_ms", "rows", "threshold_ms"} {
		if _, present := got.Context[key]; present {
			t.Fatalf("context carries %q on a non-query record: %+v", key, got.Context)
		}
	}
}

// TestDurableOnlyWithholdsAnOrdinaryRecordFromTheTerminal covers the bound on
// the launchd stderr file: the record stream is durable-sink-only, so the file
// nobody rolls stops receiving a second copy of an already-rotated log.
func TestDurableOnlyWithholdsAnOrdinaryRecordFromTheTerminal(t *testing.T) {
	// Arrange.
	var file, stderr bytes.Buffer
	log := NewDurableOnly(&file, &stderr, false)

	// Act.
	log.Log(Fields{Operation: "write-batch"}, "accepted={accepted}", Values{"accepted": 2})

	// Assert: durably recorded, and not mirrored.
	if !strings.Contains(file.String(), `"operation":"write-batch"`) {
		t.Fatalf("the durable sink holds %q, want the record", file.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("an ordinary record reached the terminal under NewDurableOnly: %q", stderr.String())
	}
}

// TestDurableOnlyStillNarratesASinkFailureToTheTerminal covers the carve-out: a
// failure OF the durable sink can only be reported through the terminal, so
// withholding the ordinary stream must not close that channel.
func TestDurableOnlyStillNarratesASinkFailureToTheTerminal(t *testing.T) {
	// Arrange.
	var stderr bytes.Buffer

	// Act.
	capturePanic(t, func() {
		NewDurableOnly(failingWriter{errors.New("disk full")}, &stderr, false).
			Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	})

	// Assert.
	var emergency record
	if err := json.Unmarshal(stderr.Bytes(), &emergency); err != nil {
		t.Fatalf("emergency stderr is not JSON: %v: %q", err, stderr.String())
	}
	if emergency.Operation != "store.logging.sink-failure" {
		t.Fatalf("emergency stderr record = %#v, want the sink-failure narration", emergency)
	}
}

// TestTheWindowIsEmittedOnlyWhenItWasMeasured pins that the over-budget window
// is absent rather than zero on a record that never measured one — the
// statement TRACE carries a statement family too, and "0 of 0" there would read
// as a family with a clean window.
func TestTheWindowIsEmittedOnlyWhenItWasMeasured(t *testing.T) {
	tests := []struct {
		name       string
		fields     Fields
		wantWindow bool
	}{
		{
			name:       "a measured window is reported with its count",
			fields:     Fields{Operation: "store.db.slow-query", Statement: "write_batch", OverBudget: 9, BudgetWindow: 16},
			wantWindow: true,
		},
		{
			name:       "a statement that measured no window omits both keys",
			fields:     Fields{Operation: "store.db.statement", Statement: "write_batch"},
			wantWindow: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			var file, stderr bytes.Buffer
			log := New(&file, &stderr, false)

			// Act
			log.Log(test.fields, "a record", nil)

			// Assert
			var got record
			if err := json.Unmarshal(file.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			_, gotRecent := got.Context["over_budget_recent"]
			_, gotWindow := got.Context["over_budget_window"]
			if gotRecent != test.wantWindow || gotWindow != test.wantWindow {
				t.Fatalf("over-budget keys present = (%v, %v), want %v: %s", gotRecent, gotWindow, test.wantWindow, file.String())
			}
		})
	}
}

func TestLogMarshalsAPinnedWALsState(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	log.Log(Fields{Operation: "store.db.wal-pin", WAL: &WALState{
		Frames: 47506, Backfilled: 0, ReadMarks: []uint32{0, 47481, 0xffffffff},
		PinnedFor: 90 * time.Second, ReadPoolOpen: 2, ReadPoolInUse: 0, ReadPoolIdle: 2,
	}}, "pinned", nil)

	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("persistent record is not JSON: %v\n%s", err, file.String())
	}
	want := map[string]any{
		"wal_frames": float64(47506), "wal_backfilled": float64(0),
		"wal_read_marks":    []any{float64(0), float64(47481), float64(0xffffffff)},
		"wal_pinned_for_ms": float64(90000), "read_pool_open": float64(2),
		"read_pool_in_use": float64(0), "read_pool_idle": float64(2),
	}
	for key, value := range want {
		if !reflect.DeepEqual(got.Context[key], value) {
			t.Fatalf("context[%s] = %#v, want %#v; record %s", key, got.Context[key], value, file.String())
		}
	}
}

func TestLogOmitsWALStateWhenNoneIsGiven(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	log.Log(Fields{Operation: "store.db.wal-checkpoint"}, "checkpointed", nil)

	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("persistent record is not JSON: %v\n%s", err, file.String())
	}
	if _, ok := got.Context["wal_frames"]; ok {
		t.Fatalf("a record without WAL state carries wal_frames: %s", file.String())
	}
}

func TestWithKeepsABoundWALStateWhenARecordAddsNone(t *testing.T) {
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false).With(Fields{WAL: &WALState{Frames: 7}})

	log.Log(Fields{Operation: "store.db.wal-pin"}, "pinned", nil)

	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("persistent record is not JSON: %v\n%s", err, file.String())
	}
	if got.Context["wal_frames"] != float64(7) {
		t.Fatalf("wal_frames = %#v, want the bound 7", got.Context["wal_frames"])
	}
}

func debugWindowLogger(t *testing.T, clock *clocktest.Fake, file *bytes.Buffer) *Logger {
	t.Helper()
	sel, err := sharedlogging.SelectLevel("debug", "1000300", clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return NewDurableOnlyWindow(file, io.Discard, sharedlogging.NewWindow(sel, clock.Now))
}

func decodeRecords(t *testing.T, body string) []record {
	t.Helper()
	var out []record
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		if line == "" {
			continue
		}
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func TestLevelWindowAdmitsDebugBeforeItEnds(t *testing.T) {
	// Arrange.
	clock := clocktest.NewFake(t, time.Unix(1000000, 0))
	var file bytes.Buffer
	log := debugWindowLogger(t, clock, &file)

	// Act.
	log.LogVerbose(Fields{Operation: "tail"}, "inside", nil)

	// Assert.
	records := decodeRecords(t, file.String())
	if len(records) != 1 || records[0].Level != "debug" {
		t.Fatalf("records = %#v, want the one debug record", records)
	}
}

func TestLevelWindowRecordsItsEndAtInfo(t *testing.T) {
	// Arrange.
	clock := clocktest.NewFake(t, time.Unix(1000000, 0))
	var file bytes.Buffer
	log := debugWindowLogger(t, clock, &file)
	clock.Advance(300 * time.Second)

	// Act.
	log.LogVerbose(Fields{Operation: "tail"}, "after", nil)

	// Assert.
	records := decodeRecords(t, file.String())
	if len(records) != 1 {
		t.Fatalf("records = %#v, want only the revert", records)
	}
	got := records[0]
	if got.Level != "info" || got.Operation != "store.logging.level-window" || got.Context["outcome"] != "window_ended" {
		t.Fatalf("revert record = %#v", got)
	}
}

func TestLevelWindowEndIsSharedByEveryLoggerCopy(t *testing.T) {
	// Arrange.
	clock := clocktest.NewFake(t, time.Unix(1000000, 0))
	var file bytes.Buffer
	log := debugWindowLogger(t, clock, &file)
	child := log.With(Fields{Component: "db"})
	clock.Advance(300 * time.Second)
	log.Log(Fields{Operation: "serve"}, "ends the window", nil)
	file.Reset()

	// Act.
	child.LogVerbose(Fields{Operation: "tail"}, "after", nil)

	// Assert.
	if file.Len() != 0 {
		t.Fatalf("a copy still logged debug after the window ended: %q", file.String())
	}
}

func TestNoteLevelSelectionRecordsAnIgnoredLeftoverAtInfo(t *testing.T) {
	// Arrange.
	var file bytes.Buffer
	log := NewDurableOnlyAtLevel(&file, io.Discard, sharedlogging.LevelInfo)
	sel, err := sharedlogging.SelectLevel("debug", "", time.Unix(1000000, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	log.NoteLevelSelection(sel)

	// Assert.
	records := decodeRecords(t, file.String())
	if len(records) != 1 || records[0].Level != "info" || records[0].Context["outcome"] != "no_expiry" {
		t.Fatalf("records = %#v, want one info no_expiry note", records)
	}
}

func TestNoteLevelSelectionIsSilentForTheDefault(t *testing.T) {
	// Arrange.
	var file bytes.Buffer
	log := NewDurableOnlyAtLevel(&file, io.Discard, sharedlogging.LevelInfo)
	sel, err := sharedlogging.SelectLevel("", "", time.Unix(1000000, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	log.NoteLevelSelection(sel)

	// Assert.
	if file.Len() != 0 {
		t.Fatalf("default selection wrote %q", file.String())
	}
}

func TestLevelWindowRaisesEveryWithCopy(t *testing.T) {
	// Arrange: an info logger and a copy taken before the window opens.
	var file, stderr bytes.Buffer
	log := NewAtLevel(&file, &stderr, sharedlogging.LevelInfo)
	copied := log.With(Fields{Component: "store"})

	// Act.
	if _, err := copied.LevelWindow().Open(sharedlogging.LevelDebug, time.Minute); err != nil {
		t.Fatalf("Open: %v", err)
	}
	log.LogVerbose(Fields{Operation: "tail"}, "record", nil)

	// Assert.
	if file.Len() == 0 {
		t.Fatal("a debug record was dropped while the shared window held debug")
	}
}

// forwardedNote is a helper's message, made here so its records are keyed by
// this function rather than by the test that logs it.
func forwardedNote() logsite.Message { return logsite.Msg("a forwarded note about {subject}") }

func TestEveryRecordNamesItsSiteAndTemplate(t *testing.T) {
	const testFunction = "zettel/shim-store/internal/logging.TestEveryRecordNamesItsSiteAndTemplate"
	tests := []struct {
		name         string
		log          func(l *Logger)
		wantFunction string
		wantTemplate string
		wantMessage  string
	}{
		{
			name: "Log is keyed by its caller and renders its values",
			log: func(l *Logger) {
				l.Log(Fields{Operation: "store.test"}, "accepted {count} rows", Values{"count": 2})
			},
			wantFunction: testFunction, wantTemplate: "accepted {count} rows", wantMessage: "accepted 2 rows",
		},
		{
			name: "LogVerbose is keyed by its caller",
			log: func(l *Logger) {
				l.LogVerbose(Fields{Operation: "store.test"}, "traced {step}", Values{"step": "open"})
			},
			wantFunction: testFunction, wantTemplate: "traced {step}", wantMessage: "traced open",
		},
		{
			name: "a placeholder takes a typed field's key",
			log: func(l *Logger) {
				l.With(Fields{Path: "/tmp/a.jsonl"}).Log(Fields{Operation: "store.test"}, "reading {path}", nil)
			},
			wantFunction: testFunction, wantTemplate: "reading {path}", wantMessage: "reading /tmp/a.jsonl",
		},
		{
			name:         "a doubled brace renders as one literal brace",
			log:          func(l *Logger) { l.Log(Fields{Operation: "store.test"}, "a {{literal}} brace", nil) },
			wantFunction: testFunction, wantTemplate: "a {{literal}} brace", wantMessage: "a {literal} brace",
		},
		{
			name: "a forwarded message is keyed by the function that made it",
			log: func(l *Logger) {
				l.LogMessage(Fields{Operation: "store.test"}, forwardedNote(), Values{"subject": "x"})
			},
			wantFunction: "zettel/shim-store/internal/logging.forwardedNote", wantTemplate: "a forwarded note about {subject}", wantMessage: "a forwarded note about x",
		},
		{
			name: "a forwarded verbose message is keyed by the function that made it",
			log: func(l *Logger) {
				l.LogVerboseMessage(Fields{Operation: "store.test"}, forwardedNote(), Values{"subject": "y"})
			},
			wantFunction: "zettel/shim-store/internal/logging.forwardedNote", wantTemplate: "a forwarded note about {subject}", wantMessage: "a forwarded note about y",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var file, stderr bytes.Buffer
			log := NewAtLevel(&file, &stderr, sharedlogging.LevelDebug)

			// Act
			tt.log(log)

			// Assert
			var got record
			if err := json.Unmarshal(file.Bytes(), &got); err != nil {
				t.Fatalf("record is not JSON: %v\n%s", err, file.String())
			}
			if want := logsite.Key(Runtime, tt.wantFunction, tt.wantTemplate); got.Site != want {
				t.Errorf("site = %q, want %q (the key of %s, %q)", got.Site, want, tt.wantFunction, tt.wantTemplate)
			}
			if got.Template != tt.wantTemplate || got.Message != tt.wantMessage {
				t.Errorf("template, message = %q, %q, want %q, %q", got.Template, got.Message, tt.wantTemplate, tt.wantMessage)
			}
		})
	}
}

func TestAValueLandsInTheRecordsContext(t *testing.T) {
	// Arrange
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	// Act
	log.Log(Fields{Operation: "store.test", Path: "/typed"}, "moved {path} after {elapsed}", Values{"path": "/named", "elapsed": "2s"})

	// Assert
	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v", err)
	}
	if got.Context["elapsed"] != "2s" || got.Context["path"] != "/named" || got.Message != "moved /named after 2s" {
		t.Fatalf("record = %#v, want each value in context, a value replacing the typed key", got)
	}
}

func TestSiteAndTemplateFollowTheMessage(t *testing.T) {
	// Arrange
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)

	// Act
	log.Log(Fields{Operation: "store.test"}, "said", nil)

	// Assert
	want := fmt.Sprintf(`"message":"said","site":%q,"template":"said"`, logsite.Key(Runtime, "zettel/shim-store/internal/logging.TestSiteAndTemplateFollowTheMessage", "said"))
	if !strings.Contains(file.String(), want) {
		t.Fatalf("record = %s, want %s", file.String(), want)
	}
}

func TestAnUnrenderableRecordPanics(t *testing.T) {
	tests := []struct {
		name string
		log  func(l *Logger)
	}{
		{name: "a placeholder no value fills", log: func(l *Logger) {
			l.Log(Fields{Operation: "store.test"}, "lost {gone}", Values{"here": 1})
		}},
		{name: "a template whose braces do not parse", log: func(l *Logger) {
			l.Log(Fields{Operation: "store.test"}, "unclosed {", nil)
		}},
		{name: "a forwarded message no Msg made", log: func(l *Logger) {
			l.LogMessage(Fields{Operation: "store.test"}, logsite.Message{}, nil)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var file, stderr bytes.Buffer
			log := New(&file, &stderr, false)

			// Act
			capturePanic(t, func() { tt.log(log) })

			// Assert
			if file.Len() != 0 {
				t.Errorf("file got %q, want nothing", file.String())
			}
		})
	}
}

func TestTheSinkFailureRecordNamesItsSite(t *testing.T) {
	// Arrange
	var stderr bytes.Buffer

	// Act
	capturePanic(t, func() {
		NewDurableOnly(failingWriter{errors.New("disk full")}, &stderr, false).
			Log(Fields{Operation: "write", Level: "error"}, "critical", nil)
	})

	// Assert
	var emergency record
	if err := json.Unmarshal(stderr.Bytes(), &emergency); err != nil {
		t.Fatalf("emergency stderr is not JSON: %v: %q", err, stderr.String())
	}
	const template = "persistent log sink write failed"
	if want := logsite.Key(Runtime, "zettel/shim-store/internal/logging.(*Logger).write", template); emergency.Site != want || emergency.Template != template {
		t.Fatalf("emergency record = %#v, want site %q and template %q", emergency, want, template)
	}
}

func TestTheLevelWindowsRecordsAreKeyedWhereTheirNotesAreWritten(t *testing.T) {
	// Arrange
	var file, stderr bytes.Buffer
	log := New(&file, &stderr, false)
	sel, err := sharedlogging.SelectLevel("debug", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Act
	log.NoteLevelSelection(sel)

	// Assert
	var got record
	if err := json.Unmarshal(file.Bytes(), &got); err != nil {
		t.Fatalf("record is not JSON: %v\n%s", err, file.String())
	}
	template := "log level {requested_level} ignored without {until_environment}; starting at info"
	if want := logsite.Key(Runtime, "zettel/logging.Selection.Note", template); got.Site != want || got.Template != template {
		t.Fatalf("record = %#v, want site %q and template %q", got, want, template)
	}
}

// repeating is a production logger on a driven clock, over FILE.
func repeating(t *testing.T, file, terminal io.Writer) (*Logger, *clocktest.Fake) {
	clock := clocktest.NewFake(t, time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))
	l := NewDurableOnlyAtLevel(file, terminal, sharedlogging.LevelDebug)
	l.clock, l.scheduler = clock.Now, clock
	return l, clock
}

func decodeAll(t *testing.T, lines string) []record {
	t.Helper()
	var out []record
	for line := range strings.Lines(lines) {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func TestRepeatsAreOneCountRecordWhenTheirWindowEnds(t *testing.T) {
	// Arrange
	var file, terminal bytes.Buffer
	log, clock := repeating(t, &file, &terminal)
	log = log.Measuring("frames").With(Fields{Component: "db", RequestID: "r1", ZettelSessionID: "z1"})
	say := func(frames int) {
		log.Log(Fields{Operation: "store.db.test"}, "copied {frames} frames", Values{"frames": frames})
	}

	// Act
	say(50)
	say(9)
	say(3)
	inside := len(decodeAll(t, file.String()))
	clock.Advance(repeats.Window)

	// Assert
	records := decodeAll(t, file.String())
	if inside != 1 || len(records) != 2 {
		t.Fatalf("records = %d inside the window and %d after it, want 1 and 2", inside, len(records))
	}
	first, count := records[0], records[1]
	if count.Message != "copied 3..9 frames" || count.Context["repeats"] != 2.0 || count.Context["component"] != "db" {
		t.Errorf("count = %+v, want both repeats and their range", count)
	}
	if want := map[string]any{"least": 3.0, "greatest": 9.0}; !reflect.DeepEqual(count.Context["frames"], want) {
		t.Errorf("frames = %v, want %v", count.Context["frames"], want)
	}
	if count.Timestamp != sharedlogging.Timestamp(clock.Now()) {
		t.Errorf("timestamp = %s, want the window's end", count.Timestamp)
	}
	count.Timestamp, count.Message, count.Context = first.Timestamp, first.Message, first.Context
	if !reflect.DeepEqual(count, first) {
		t.Errorf("count = %+v, want the repeated record's identity %+v", count, first)
	}
	if terminal.Len() != 0 {
		t.Errorf("terminal = %q, want nothing", terminal.String())
	}
}

func TestRecordsOfAnotherRequestOrLoudnessAreNotRepeats(t *testing.T) {
	// Arrange
	var file, terminal bytes.Buffer
	log, _ := repeating(t, &file, &terminal)
	_ = log.Measuring("n")

	// Act
	for _, fields := range []Fields{
		{RequestID: "r1"}, {RequestID: "r2"}, {RequestID: "r2", ZettelSessionID: "z"},
		{Level: "warn"}, {Level: "warn"}, {Level: "error"}, {Level: "error"}, {Level: "debug"}, {Level: "debug"},
	} {
		fields.Operation = "store.db.test"
		log.Log(fields, "said", nil)
	}
	log.Log(Fields{Operation: "store.db.test"}, "said {n}", Values{"n": 1})
	log.Log(Fields{Operation: "store.db.test"}, "said {n}", Values{"n": 2})

	// Assert
	if got := len(decodeAll(t, file.String())); got != 11 {
		t.Errorf("records = %d, want each of the 11", got)
	}
}

func TestAMirroringLoggerMirrorsTheCountAlone(t *testing.T) {
	// Arrange
	var file, terminal bytes.Buffer
	log, clock := repeating(t, &file, &terminal)
	log.terminalEmergencyOnly = false
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)

	// Act
	clock.Advance(repeats.Window)

	// Assert
	if file.String() != terminal.String() || len(decodeAll(t, terminal.String())) != 2 {
		t.Errorf("terminal = %q, want what the file holds", terminal.String())
	}
}

func TestAFileLetGoOfHoldsItsCounts(t *testing.T) {
	tests := []struct {
		name  string
		letGo func(file *sharedlogging.RotatingFile) error
		in    string
	}{
		{"closed", (*sharedlogging.RotatingFile).Close, ""},
		{"rolled", (*sharedlogging.RotatingFile).Roll, ".1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "shim-store.log")
			file, err := sharedlogging.OpenRotating(path, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			var terminal bytes.Buffer
			log, clock := repeating(t, file, &terminal)
			log.Log(Fields{Operation: "store.db.test"}, "said", nil)
			log.Log(Fields{Operation: "store.db.test"}, "said", nil)

			// Act
			if err := tt.letGo(file); err != nil {
				t.Fatal(err)
			}

			// Assert
			body, err := os.ReadFile(path + tt.in)
			if err != nil {
				t.Fatal(err)
			}
			records := decodeAll(t, string(body))
			if len(records) != 2 || records[1].Context["repeats"] != 1.0 {
				t.Errorf("records = %v, want the record and its count", records)
			}
			if len(clock.Armed()) != 0 || terminal.Len() != 0 {
				t.Errorf("%d windows open, terminal %q; want nothing left", len(clock.Armed()), terminal.String())
			}
		})
	}
}

// refusing is a file that refuses every write once it is full, and whose
// close the test makes.
type refusing struct {
	bytes.Buffer
	full    bool
	release func(io.Writer) error
}

func (f *refusing) Write(p []byte) (int, error) {
	if f.full {
		return 0, errors.New("disk full")
	}
	return f.Buffer.Write(p)
}

// WriteString is Write: the Buffer's own, which io.WriteString would take,
// refuses nothing.
func (f *refusing) WriteString(s string) (int, error) { return f.Write([]byte(s)) }

func (f *refusing) BeforeRelease(write func(io.Writer) error) { f.release = write }

func (f *refusing) WriteHeld(record func() []byte) (int, error) {
	if p := record(); p != nil {
		return f.Write(p)
	}
	return 0, nil
}

func TestARefusedCountPoisonsTheSinkAsARecordDoes(t *testing.T) {
	// Arrange
	file, terminal := &refusing{}, &bytes.Buffer{}
	log, clock := repeating(t, file, terminal)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	file.full = true

	// Act
	got := capturePanic(t, func() { clock.Advance(repeats.Window) })

	// Assert
	if !strings.Contains(fmt.Sprint(got), "disk full") {
		t.Errorf("panic = %v, want the refusal", got)
	}
	said := decodeAll(t, terminal.String())
	if len(said) != 2 || said[0].Message != "said" || said[0].Context["repeats"] != 1.0 ||
		said[1].Operation != "store.logging.sink-failure" || said[1].Context["target_operation"] != "store.db.test" {
		t.Errorf("terminal = %v, want the count, then the sink's failure naming its operation", said)
	}
	file.full = false
	if got := capturePanic(t, func() { log.Log(Fields{Operation: "store.db.test"}, "later", nil) }); !strings.Contains(fmt.Sprint(got), "poisoned") {
		t.Errorf("panic = %v, want a poisoned sink", got)
	}
}

func TestACountMeetingAPoisonedSinkPanics(t *testing.T) {
	// Arrange
	file, terminal := &refusing{}, &bytes.Buffer{}
	log, clock := repeating(t, file, terminal)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	log.state.poisoned = errors.New("disk full")

	// Act
	got := capturePanic(t, func() { clock.Advance(repeats.Window) })

	// Assert
	if !strings.Contains(fmt.Sprint(got), "poisoned: disk full") {
		t.Errorf("panic = %v, want the poison", got)
	}
	if said := decodeAll(t, terminal.String()); len(said) != 1 || said[0].Context["repeats"] != 1.0 {
		t.Errorf("terminal = %v, want the count", said)
	}
}

// openCounts has LOG hold a repeat of each of OPERATIONS.
func openCounts(log *Logger, operations ...string) {
	for range 2 {
		for _, operation := range operations {
			log.Log(Fields{Operation: operation}, "said", nil)
		}
	}
}

func TestAPoisonedSinkLeavesNoCountUnsaid(t *testing.T) {
	tests := []struct {
		name string
		act  func(log *Logger, clock *clocktest.Fake)
		// want are the operations of the counts on the terminal, in order.
		want   []string
		target string
	}{
		{"a refused count", func(_ *Logger, clock *clocktest.Fake) { clock.Advance(repeats.Window) },
			[]string{"store.one", "store.two", "store.three"}, "store.one"},
		{"a refused record", func(log *Logger, _ *clocktest.Fake) { log.Log(Fields{Operation: "store.new"}, "said", nil) },
			[]string{"store.one", "store.two", "store.three"}, "store.new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			file, terminal := &refusing{}, &bytes.Buffer{}
			log, clock := repeating(t, file, terminal)
			openCounts(log, "store.one", "store.two", "store.three")
			file.full = true

			// Act
			got := capturePanic(t, func() { tt.act(log, clock) })

			// Assert
			if !strings.Contains(fmt.Sprint(got), "disk full") {
				t.Errorf("panic = %v, want the refusal", got)
			}
			said := decodeAll(t, terminal.String())
			if len(said) != len(tt.want)+1 {
				t.Fatalf("terminal = %v, want every count and the sink's failure", said)
			}
			for i, operation := range tt.want {
				if said[i].Operation != operation || said[i].Context["repeats"] != 1.0 {
					t.Errorf("terminal[%d] = %+v, want the count of %s", i, said[i], operation)
				}
			}
			if last := said[len(tt.want)]; last.Operation != "store.logging.sink-failure" || last.Context["target_operation"] != tt.target {
				t.Errorf("terminal ends with %+v, want the sink's failure naming %s", last, tt.target)
			}
			if len(clock.Armed()) != 0 {
				t.Errorf("%d timers are set for counts already said", len(clock.Armed()))
			}
			for _, operation := range []string{"store.one", tt.target} {
				if got := capturePanic(t, func() { log.Log(Fields{Operation: operation}, "said", nil) }); !strings.Contains(fmt.Sprint(got), "poisoned") {
					t.Errorf("panic = %v for a later record of %s, want a poisoned sink", got, operation)
				}
			}
		})
	}
}

func TestCountsNeitherSinkTakesAreInThePanic(t *testing.T) {
	// Arrange
	file := &refusing{}
	log, _ := repeating(t, file, failingWriter{errors.New("terminal gone")})
	openCounts(log, "store.one", "store.two")
	file.full = true

	// Act
	got := fmt.Sprint(capturePanic(t, func() { log.Log(Fields{Operation: "store.new"}, "said", nil) }))

	// Assert
	for _, want := range []string{"disk full", "terminal gone", "store.one", "store.two"} {
		if !strings.Contains(got, want) {
			t.Errorf("panic = %s, want it to say %q", got, want)
		}
	}
}

func TestAFailedTerminalLeavesTheCountsInTheFile(t *testing.T) {
	tests := []struct {
		name string
		full bool
		want string
	}{
		{"which takes them", false, "stderr sink failed: terminal gone"},
		{"or in the panic, when it fails with it", true, "store.one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a mirroring logger whose terminal fails after the counts
			// are open.
			file, terminal := &refusing{}, &refusing{}
			log, _ := repeating(t, file, terminal)
			log.terminalEmergencyOnly = false
			openCounts(log, "store.one", "store.two")
			held := len(decodeAll(t, file.String()))
			mirrored := log.file
			log.file = writerFunc(func(p []byte) (int, error) {
				n, err := mirrored.Write(p)
				file.full = tt.full
				return n, err
			})
			log.stderr = failingWriter{errors.New("terminal gone")}

			// Act
			got := fmt.Sprint(capturePanic(t, func() { log.Log(Fields{Operation: "store.new"}, "said", nil) }))

			// Assert
			if !strings.Contains(got, tt.want) {
				t.Errorf("panic = %s, want %q", got, tt.want)
			}
			records := decodeAll(t, file.String())[held:]
			want := []string{"store.new", "store.one", "store.two"}
			if tt.full {
				want = want[:1]
			}
			var operations []string
			for _, r := range records {
				operations = append(operations, r.Operation)
			}
			if !reflect.DeepEqual(operations, want) {
				t.Errorf("the file went on with %v, want %v", operations, want)
			}
			if got := capturePanic(t, func() { log.Log(Fields{Operation: "store.one"}, "said", nil) }); !strings.Contains(fmt.Sprint(got), "poisoned") {
				t.Errorf("panic = %v for a later record, want a poisoned logger", got)
			}
		})
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestACountRefusedOnTheTerminalTooIsInThePanic(t *testing.T) {
	// Arrange
	file := &refusing{}
	log, clock := repeating(t, file, failingWriter{errors.New("terminal gone")})
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	file.full = true

	// Act
	got := fmt.Sprint(capturePanic(t, func() { clock.Advance(repeats.Window) }))

	// Assert
	if !strings.Contains(got, "terminal gone") || !strings.Contains(got, `"repeats":1`) {
		t.Errorf("panic = %s, want the second refusal and the count", got)
	}
}

func TestCountsRefusedAsTheFileIsLetGoOfAreOnTheTerminal(t *testing.T) {
	// Arrange
	file, terminal := &refusing{}, &bytes.Buffer{}
	log, clock := repeating(t, file, terminal)
	for _, operation := range []string{"store.db.one", "store.db.two", "store.db.one", "store.db.two"} {
		log.Log(Fields{Operation: operation}, "said", nil)
	}

	// Act
	err := file.release(failingWriter{errors.New("disk full")})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "2 counts") || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("release = %v, want the refusal of both", err)
	}
	said := decodeAll(t, terminal.String())
	if len(said) != 2 || said[0].Operation != "store.db.one" || said[1].Operation != "store.db.two" || said[1].Context["repeats"] != 1.0 {
		t.Errorf("terminal = %v, want both counts", said)
	}
	if len(clock.Armed()) != 0 {
		t.Errorf("%d timers are set for counts already said", len(clock.Armed()))
	}
}

// fullLog is a rotating log at its cap under a logger whose window on "said" is
// open.
func fullLog(t *testing.T, terminal io.Writer) (*sharedlogging.RotatingFile, *Logger, *clocktest.Fake) {
	t.Helper()
	file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "shim-store.log"), rolltest.Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	log, clock := repeating(t, file, terminal)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	log.Log(Fields{Operation: "store.db.test"}, "said", nil)
	rolltest.Fill(t, file, file.Size())
	return file, log, clock
}

func TestWhatCameOfARollIsRecordedAfterTheWriteThatNeededIt(t *testing.T) {
	stops := []struct {
		name string
		stop func(t *testing.T, path string)
		want rolltest.Record
	}{
		{"a failure", func(t *testing.T, path string) { rolltest.Block(t, path) },
			rolltest.Record{Operation: "store.log.roll_failed", Level: "error"}},
		{"a roll left to another process", func(t *testing.T, path string) { rolltest.Occupy(t, path) },
			rolltest.Record{Operation: "store.log.roll_elsewhere", Level: "info"}},
		{"a roll another process made", func(t *testing.T, path string) { rolltest.RolledByAnother(t, path) },
			rolltest.Record{Operation: "store.log.roll_elsewhere", Level: "info", Joined: true}},
	}
	writes := []struct {
		name string
		act  func(t *testing.T, file *sharedlogging.RotatingFile, log *Logger, clock *clocktest.Fake)
	}{
		{"a record", func(_ *testing.T, _ *sharedlogging.RotatingFile, log *Logger, _ *clocktest.Fake) {
			log.With(Fields{ZettelSessionID: "z", Table: "event"}).Log(Fields{Operation: "store.db.other"}, "said", nil)
		}},
		{"a count", func(_ *testing.T, _ *sharedlogging.RotatingFile, _ *Logger, clock *clocktest.Fake) {
			clock.Advance(repeats.Window)
		}},
		{"an expiry", func(t *testing.T, file *sharedlogging.RotatingFile, log *Logger, _ *clocktest.Fake) {
			// The file held ages, which another process may have renamed.
			held, err := file.File().Stat()
			if err != nil {
				t.Fatal(err)
			}
			result, err := file.Expire(held.ModTime().Add(sharedlogging.DefaultRetention + time.Hour))
			if err != nil || result.RolledCurrent {
				t.Fatalf("Expire = %+v, %v; want no roll of the log's own", result, err)
			}
			log.RecordRolls()
		}},
	}
	for _, stop := range stops {
		for _, write := range writes {
			t.Run(stop.name+", at "+write.name, func(t *testing.T) {
				// Arrange
				var terminal bytes.Buffer
				file, log, clock := fullLog(t, &terminal)
				before, err := file.File().Stat()
				if err != nil {
					t.Fatal(err)
				}
				stop.stop(t, file.Path())

				// Act: a record the sink refused would panic.
				write.act(t, file, log, clock)

				// Assert
				body, err := os.ReadFile(file.Path())
				if err != nil {
					t.Fatal(err)
				}
				want := stop.want
				want.Log, want.Cap = file.Path(), rolltest.Cap
				rec := rolltest.Require(t, decodeRaw(t, string(body)), want)
				if rec["zettel_session_id"] != nil || rec["context"].(map[string]any)["table"] != nil {
					t.Errorf("record %v, want nothing of the record that needed the roll", rec)
				}
				if want.Joined {
					rolltest.RequireJoined(t, file, before.Mode().Perm())
				}
				if left := file.TakeRollReports(); len(left) != 0 || terminal.Len() != 0 {
					t.Errorf("still kept %v, terminal %q; want nothing left", left, terminal.String())
				}
			})
		}
	}
}

func TestATerminalThatFailsAfterAFailedRollSaysBoth(t *testing.T) {
	// Arrange: a log at its cap, mirrored to a terminal that is gone.
	file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "shim-store.log"), rolltest.Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	rolltest.Fill(t, file, 0)
	rolltest.Block(t, file.Path())
	log := New(file, failingWriter{errors.New("terminal gone")}, false)

	// Act
	got := fmt.Sprint(capturePanic(t, func() { log.Log(Fields{Operation: "store.db.other"}, "said", nil) }))

	// Assert
	if !strings.Contains(got, "terminal gone") || !strings.Contains(got, "stopped at "+sharedlogging.StepOpen) {
		t.Errorf("panic = %q, want the terminal's failure and the roll's", got)
	}
}

func decodeRaw(t *testing.T, lines string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(lines) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func TestALogThatFailsRightAfterItsRollSaysBoth(t *testing.T) {
	// Arrange: a descriptor that fails the roll and then the append.
	var terminal bytes.Buffer
	file, log, _ := fullLog(t, &terminal)
	if err := file.File().Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	got := fmt.Sprint(capturePanic(t, func() { log.Log(Fields{Operation: "store.db.other"}, "said", nil) }))

	// Assert
	said := decodeAll(t, terminal.String())
	if len(said) == 0 {
		t.Fatal("nothing on the terminal")
	}
	emergency, _ := said[len(said)-1].Context["error"].(string)
	for where, text := range map[string]string{"panic": got, "terminal": emergency} {
		if !strings.Contains(text, "file already closed") || !strings.Contains(text, "stopped at "+sharedlogging.StepOpen) {
			t.Errorf("%s = %q, want the refused append and the failed roll", where, text)
		}
	}
}
