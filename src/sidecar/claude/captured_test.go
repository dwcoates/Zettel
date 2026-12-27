package main

// captured_test.go: what the sidecar's log says of one real session.
//
// The captured session is the only fixture that reaches every converting site
// at once, so one ingest of it is judged against the whole logging contract
// (docs/developer/logging-contract.md) rather than each rule against a line invented for it.

import (
	"slices"
	"strings"
	"testing"

	sharedlogging "zettel/logging"
	"zettel/shim-claude-sidecar/internal/logging"
)

const capturedSession = "5e55104e-0001-4000-8000-000000000001"

// ingestCaptured reads the captured session whole at LEVEL, logging on the
// context openLogger gives the running program, and answers its records.
func ingestCaptured(t *testing.T, level sharedlogging.Level) []logRecord {
	t.Helper()
	h := newHarnessAtLevel(t, &fakeStore{}, level)
	h.logContext = logging.Context{Component: "sidecar"}
	h.restart(t)
	h.sc.bootTimeMs = func() int64 { return 1 } // known, as on any real machine
	path := h.transcript(t, capturedSession, linesOf(t, h.capturedRecords(t, capturedSession)...)...)
	h.begin(t)
	cursors := h.store.cursorsFor(path)
	if len(cursors) == 0 || cursors[len(cursors)-1].GetOffset() != fileSizeOf(t, path) {
		t.Fatalf("the captured session was not read to its end (%d bytes): %v", fileSizeOf(t, path), cursors)
	}
	return h.records(t)
}

// capturedSites is every class of record a clean ingest writes, and the keys a
// record of it owes. A site owes only what it has: the tail plane brackets a
// read before the file has an identity, and a line is not yet a row.
var capturedSites = []struct {
	name      string
	operation string
	keys      []string
	// whole is a group a record carries entirely or not at all, which at least
	// one record of the site carries.
	whole []string
}{
	// The store seam: rpc joins a record to the store's own of the same call.
	{name: "cursor recovery rpc", operation: "storeclient-cursors", keys: []string{"component", "store_socket", "rpc"}},
	{name: "write rpc", operation: "storeclient-write-batch", keys: []string{"component", "store_socket", "rpc", "producer"}, whole: []string{"path", "file_id", "offset"}},

	// The file plane.
	{name: "tail poll", operation: "tailer-poll", keys: []string{"component", "path", "offset"}},
	{name: "tail commit", operation: "tailer-commit", keys: []string{"component", "path"}},
	{name: "batch pickup", operation: "tail-pickup", keys: []string{"component", "path", "file_id", "offset"}},

	// Conversion that produced a row owes the row's key.
	{name: "tool call entry", operation: "tool-call", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id", "activity_id", "upsert_key"}},
	{name: "tool return entry", operation: "tool-return", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id", "activity_id", "upsert_key"}},
	{name: "thinking entry", operation: "thinking", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id", "activity_id", "upsert_key"}},
	{name: "injected context entry", operation: "context-injected", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id", "activity_id", "upsert_key"}},
	// The stream plane serves the hook's row, so this plane mints no unit of
	// work for it and the record names none.
	{name: "hook entry", operation: "hook", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id", "upsert_key"}},

	// Conversion of a line that is not yet a row.
	{name: "converted line", operation: "convert-line", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id"}},
	{name: "assistant line", operation: "assistant-line", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id"}},
	{name: "user prompt line", operation: "user-prompt", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id"}},
	{name: "withheld line", operation: "withhold", keys: []string{"component", "path", "file_id", "offset", "producer", "agent_id", "vendor_session_id"}},
	// Residue's write id is the only way back to the bytes nobody could model.
	{name: "residue row", operation: "residue", keys: []string{"component", "path", "file_id", "offset", "upsert_key", "write_id"}},

	// The spawn spine.
	{name: "launch", operation: "launch", keys: []string{"component", "path", "task_id", "activity_id", "agent_id", "book_agent_id"}},
	{name: "spawn recorded", operation: "record-spawn", keys: []string{"component", "task_id", "activity_id"}},

	// Lifecycle. That openLogger binds this context, and what the start record
	// says, are main_test.go's.
	{name: "file watched", operation: "watch", keys: []string{"component", "path"}},
	{name: "file classified", operation: "discover-classify", keys: []string{"component", "path"}},
	// The record that begins a cycle names the store it recovered from. The
	// records of one file's cursor are read under it and do not repeat it.
	{name: "cursor recovery", operation: "recover-cursors", keys: []string{"component"}, whole: []string{"store_socket"}},
}

func TestTheCapturedSessionsRecordsKeepTheLoggingContract(t *testing.T) {
	records := ingestCaptured(t, sharedlogging.LevelDebug)

	for _, site := range capturedSites {
		t.Run("site/"+site.name, func(t *testing.T) {
			wrote := opsAt(records, site.operation, "")
			if len(wrote) == 0 {
				t.Fatalf("a clean ingest wrote no %q record; the log held %v", site.operation, operationLevels(records))
			}
			whole := 0
			for _, r := range wrote {
				if missing := missingKeys(r, site.keys); len(missing) != 0 {
					t.Errorf("record %q (%s) lacks %v; its context was %v", r.Operation, r.Level, missing, r.Context)
				}
				switch missing := missingKeys(r, site.whole); len(missing) {
				case 0:
					whole++
				case len(site.whole):
				default:
					t.Errorf("record %q (%s) carries part of %v, without %v", r.Operation, r.Level, site.whole, missing)
				}
			}
			if whole == 0 {
				t.Errorf("no %q record carries the whole of %v", site.operation, site.whole)
			}
		})
	}

	t.Run("every record carries the required fields", func(t *testing.T) {
		for i, r := range records {
			if r.Timestamp == "" || r.PID == 0 || r.Level == "" || r.Operation == "" || r.Message == "" || r.Context == nil {
				t.Errorf("record %d lacks a required field: %+v", i, r)
			}
			if r.Runtime != "sidecar" {
				t.Errorf("record %d names runtime %q, want the sidecar's own", i, r.Runtime)
			}
			if r.Verbosity != "normal" && r.Verbosity != "verbose" {
				t.Errorf("record %d carries verbosity %q, want normal or verbose", i, r.Verbosity)
			}
		}
	})

	t.Run("a clean ingest neither warns nor errs", func(t *testing.T) {
		for _, r := range records {
			if r.Level == "warn" || r.Level == "error" {
				t.Errorf("%s record: op=%q message=%q context=%v", r.Level, r.Operation, r.Message, r.Context)
			}
		}
	})

	t.Run("every producer named is the sidecar", func(t *testing.T) {
		named := carrying(records, "producer")
		if len(named) == 0 {
			t.Fatal("no record named a producer, so its rows are unattributable")
		}
		for _, r := range named {
			if r.Context["producer"] != "shim-claude-sidecar" {
				t.Errorf("record %q names producer %v, want the sidecar's own", r.Operation, r.Context["producer"])
			}
		}
	})

	t.Run("an unowned key is absent, never empty", func(t *testing.T) {
		for _, r := range records {
			for key, value := range r.Context {
				if value == "" {
					t.Errorf("record %q carries %q as an empty string", r.Operation, key)
				}
			}
		}
	})

	for _, row := range []string{"upsert_key", "write_id"} {
		t.Run("a record naming a row's "+row+" says where it was read", func(t *testing.T) {
			named := carrying(records, row)
			if len(named) == 0 {
				t.Fatalf("no record named a %s, so the rows written are untraceable", row)
			}
			for _, r := range named {
				if missing := missingKeys(r, []string{"path", "file_id", "offset"}); len(missing) != 0 {
					t.Errorf("record %q names a %s and lacks %v; its context was %v", r.Operation, row, missing, r.Context)
				}
			}
		})
	}

	t.Run("no retired key is back", func(t *testing.T) {
		for _, r := range records {
			for _, key := range []string{"claude_session_id", "seq", "from_seq", "replay_from_seq", "replay_through_seq"} {
				if _, ok := r.Context[key]; ok {
					t.Errorf("record %q carries the retired key %q", r.Operation, key)
				}
			}
			if strings.Contains(r.Message, "claude_session_id") {
				t.Errorf("record %q names a retired key in its message: %q", r.Operation, r.Message)
			}
		}
	})
}

// At the threshold the running program keeps by default, none of the per-record
// chatter is written. TestOpenLoggerStartsAtInfoWithNoLevelSet holds the default
// itself.
func TestTheCapturedSessionWritesNoVerboseRecordAtInfo(t *testing.T) {
	// Arrange + Act.
	records := ingestCaptured(t, sharedlogging.LevelInfo)

	// Assert.
	if len(records) == 0 {
		t.Fatal("the ingest wrote nothing at info, so this proves nothing")
	}
	for _, r := range records {
		if r.Verbosity == "verbose" {
			t.Errorf("a verbose record was written at info: op=%q message=%q", r.Operation, r.Message)
		}
	}
}

// missingKeys answers the keys a record does not carry, or carries empty.
func missingKeys(r logRecord, keys []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
		value, ok := r.Context[key]
		return ok && value != ""
	})
}

// carrying keeps the records that carry a key.
func carrying(records []logRecord, key string) []logRecord {
	var out []logRecord
	for _, r := range records {
		if _, ok := r.Context[key]; ok {
			out = append(out, r)
		}
	}
	return out
}
