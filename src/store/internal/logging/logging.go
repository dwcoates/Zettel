// Package logging owns shim-store's single structured logging API.
//
// THE CORRELATION VOCABULARY IS THE ADDRESSING. The retired (session_id, seq)
// addressing died with the schema, and its keys died with it: claude_session_id,
// seq, from_seq and the replay_*_seq trio name nothing this store can produce.
// What replaces them is the store's real addressing — the agent whose book a
// line belongs to, the write that produced it, the row it superseded, the
// position it landed at, and the store-internal write ordinal a watcher is
// pinned to.
//
// EVERY RECORD NAMES ITS SITE (docs/developer/logging-contract.md "Log sites"): the key of
// the log call that wrote it (logsite.Key over the runtime "store", the
// function the call is written in and its template) and the template itself,
// right after the message.
//
// A RECORD THAT REPEATS ONE WRITTEN LESS THAN A MINUTE AGO IS COUNTED, not
// written (zettel/logging/repeats, docs/developer/logging-contract.md "Repeated records");
// warnings and errors never are.
package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/logsite"
	"zettel/logging/repeats"
)

// Runtime is the runtime every store record names, and part of every site
// key.
const Runtime = "store"

// template is a log message's template: a string constant, never a value
// built at run time. It is unexported so no other package can convert a
// run-time string to it; an untyped string constant converts implicitly.
//
// The template is the call's site summary and part of its key, so a dynamic
// value goes in the call's Values under a name, and the template names it as
// {name}: "the spool {spool} could not be read: {cause}" with
// Values{"spool": p, "cause": err.Error()}. A literal brace is written {{ or
// }}.
type template string

// Values are a record's named values: the values its template's
// placeholders take, each landing in the record's context under its name. A
// placeholder is filled from the record's whole context (the typed Fields'
// keys and Values), but the call's own Values literal must hold every
// placeholder the template names, which each module's static scan test
// proves. A Values key replaces a typed field's key of the same name.
type Values map[string]any

// Fields is diagnostic context bound to a store logger or supplied per record.
// Empty fields are omitted. The store's runtime owners bind the stable values
// they know: database and table in db, socket and rpc in server.
type Fields struct {
	// ---- Runtime placement ----
	Component    string
	DatabasePath string
	Table        string
	Socket       string
	Transaction  string
	Operation    string
	Level        string

	// ---- Top-level record identity ----
	ZettelSessionID string
	RequestID       string

	// ---- The correlation vocabulary ----

	// Producer is the WriteBatch caller's self-declared name.
	Producer string
	// WriteClass is the queue a write took into the one writer —
	// "interactive" or "bulk" — as the caller stated it.
	WriteClass string
	// AgentID is a conversation.v1.AgentId.value.
	AgentID  string
	AgentIDs []string
	// VendorSessionID is the vendor's own mutable session identity, when the
	// record concerns one. It is an ATTRIBUTE, never an address.
	VendorSessionID string
	// BookAgentID is the agent whose book a page line belongs to
	// (StorePageLine.page_agent_id.value). Empty for every never-served row.
	BookAgentID  string
	BookAgentIDs []string
	// WriteID is StoreEntry.write_id — the replay-dedup identity of one write.
	WriteID string
	// UpsertKey is StoreEntry.upsert_key — the identity of the ROW a write
	// supersedes whole.
	UpsertKey string
	// Position is a page position, rendered as the opaque pointer the store
	// mints for it. Never the raw rowid: a log reader echoing a pointer must
	// be echoing the same string the caller holds.
	Position string
	// WriteSeq is the store-internal global write ordinal — the watch pin.
	// Never on the wire. Omitted when zero, which is never a valid ordinal.
	WriteSeq uint64
	// WatchTokenHash is the sha256 PREFIX of a watch token, never the token.
	WatchTokenHash string
	// RPC is the Connect procedure name, spelled exactly as Connect does —
	// with its leading slash, e.g. "/store.v1.ShimStore/WriteBatch".
	RPC string
	// RefusalSite names WHICH refusal the store issued — the vocabulary the
	// proto's failure `kind` arms are derived from — so refusals are counted
	// by site instead of grepped out of a human detail string.
	RefusalSite string
	// RefusalKind names the WIRE ARM the refusal became — `invalid_request`,
	// `stale_pointer`, `storage_failure`, `not_implemented`.
	//
	// IT IS NOT THE SITE. The site says which of the store's many checks said
	// no; the kind says what the caller received, and several sites map to one
	// arm. A reader triaging refusals needs both: the site to find the check,
	// the kind to know whether the caller could ever have retried.
	RefusalKind string
	// FileID is a CursorState.file_id.
	FileID string
	// Path is a filesystem path a record concerns (a cursor's file, a spool).
	Path string
	// Offset is a byte offset. A POINTER because zero is a meaningful offset
	// and must be reported rather than omitted.
	Offset *int64
	// TaskID, ActivityID and TurnID are the conversation.v1 unit identities.
	TaskID     string
	ActivityID string
	TurnID     string

	// ---- Log level window ----

	// LevelWindow is the evidence of a log level window decision: a startup
	// selection or a window that ended (zettel/logging Selection.Context
	// and Expiry.Context). Its keys land in the record's context as given.
	LevelWindow map[string]any

	// ---- Fan-out accounting ----
	Subscriber     string
	Delivered      uint64
	TerminalOwner  string
	TerminalReason string
	ErrorCause     string

	// ---- Query timing ----

	// Statement is a SQL statement FAMILY — "write_batch", "open_page" —
	// never rendered SQL and never bound values. The store's payloads are
	// opaque to it by design, and a slow-query record that quoted a statement
	// with its parameters would put session content into the global log.
	//
	// It is also the marker for the query-timing group below: Duration,
	// LockWait, Rows and Threshold are emitted only alongside a statement
	// family, so a zero row count is reported as zero rather than omitted as
	// "unset".
	Statement string
	Duration  time.Duration
	// LockWait is how much of Duration was spent WAITING to begin — for the
	// database's write lock, and for a connection out of the pool — rather
	// than running the statement.
	//
	// IT IS NOT AN OPTIONAL EXTRA. The store serializes its own writes, so one
	// producer's batch queues on the write slot behind every other writer's.
	// A record reporting only the total said "this statement took 3.8 seconds"
	// about a statement that ran in microseconds behind a 3.8 second queue,
	// and an operator reading it went looking for a missing index that was
	// never missing. Split out, the same record says which of the two it was.
	// (Reads have their own pool and queue on nothing, so they report zero.)
	LockWait time.Duration
	// Exec is the part of Duration spent EXECUTING a write once it held the
	// writer — Duration minus LockWait. Emitted (as exec_ms) only on a
	// record that names a WriteClass, since only a write has a queue to
	// subtract.
	Exec      time.Duration
	Rows      int64
	Threshold time.Duration
	// UnsyncedPages is how many pages earlier checkpoints had copied into the
	// database file and left for a later one to sync, on a slow checkpoint's
	// record: they are why a pass of a few rows took long. Omitted when zero.
	UnsyncedPages int64
	// OverBudget and BudgetWindow are how many of this statement family's last
	// BudgetWindow observations exceeded their budget, and they are what
	// separates a DEFECT from a spike: a lost index or a reintroduced scan
	// makes every statement of the family slow, while a loaded host makes one
	// of them slow. A record carries them only when the store measured the
	// window, so an unmeasured record omits both rather than reporting zero of
	// zero.
	OverBudget   int
	BudgetWindow int

	// WAL is the state of a WAL a reader keeps a checkpoint from folding, on
	// the records that open and close a pin (store.db.wal-pin).
	WAL *WALState
}

// WALState is a pinned WAL as the checkpoint job last saw it.
type WALState struct {
	Frames     int64
	Backfilled int64
	// ReadMarks are the WAL-index's reader slots: the frame each slot's
	// snapshot ends at.
	ReadMarks []uint32
	PinnedFor time.Duration

	ReadPoolOpen  int
	ReadPoolInUse int
	ReadPoolIdle  int
}

type record struct {
	Timestamp       string         `json:"timestamp"`
	Runtime         string         `json:"runtime"`
	PID             int            `json:"pid"`
	Level           string         `json:"level"`
	Verbosity       string         `json:"verbosity"`
	Operation       string         `json:"operation"`
	Message         string         `json:"message"`
	Site            string         `json:"site"`
	Template        string         `json:"template"`
	ZettelSessionID string         `json:"zettel_session_id,omitempty"`
	RequestID       string         `json:"request_id,omitempty"`
	Context         map[string]any `json:"context"`
}

// Logger writes records at or above its configured ZETTEL_LOG_LEVEL to the
// persistent log and, when configured, the interactive sink.
type Logger struct {
	file   io.Writer
	stderr io.Writer
	// terminalEmergencyOnly withholds the ORDINARY record stream from the
	// terminal, leaving it the sink-failure record it is the last channel for.
	// Under launchd the terminal is an append-only file the process neither
	// owns nor can roll, so mirroring every record there is a second,
	// unbounded copy of a log that is already durable and rotated.
	terminalEmergencyOnly bool
	// threshold is the process's live level, shared by every With copy so a
	// level window that ends ends for all of them.
	threshold *sharedlogging.Window
	fields    Fields
	// measuring names the context fields that only measure (Measuring).
	measuring []string
	state     *sinkState
	clock     func() time.Time
	pid       func() int
	// scheduler ends the window of a record's repeats.
	scheduler clock.Scheduler
}

// LevelWindow is the process's live threshold, shared by every With copy: a
// profiling session raises it (zettel/logging/profiling).
func (l *Logger) LevelWindow() *sharedlogging.Window { return l.threshold }

type sinkState struct {
	folder *repeats.Folder
	// mu is taken before the persistent sink's own lock.
	mu       sync.Mutex
	poisoned error
}

// New creates the shim-store logger. debugEnabled exists for focused tests and
// foreground harnesses; production passes the parsed process threshold through
// NewAtLevel. Both sinks are required runtime dependencies.
func New(file, stderr io.Writer, verboseEnabled bool) *Logger {
	level := sharedlogging.LevelInfo
	if verboseEnabled {
		level = sharedlogging.LevelDebug
	}
	return NewAtLevel(file, stderr, level)
}

// NewAtLevel creates the shim-store logger at one explicit severity threshold
// that never ends.
func NewAtLevel(file, stderr io.Writer, minimumLevel sharedlogging.Level) *Logger {
	return newLogger(file, stderr, sharedlogging.FixedWindow(minimumLevel))
}

func newLogger(file, stderr io.Writer, threshold *sharedlogging.Window) *Logger {
	if file == nil || stderr == nil {
		panic("shim-store logging: nil output sink")
	}
	if threshold == nil {
		panic("shim-store logging: nil level threshold")
	}
	l := &Logger{
		file:      file,
		stderr:    stderr,
		threshold: threshold,
		state:     &sinkState{},
		clock:     time.Now,
		pid:       os.Getpid,
		scheduler: clock.System{},
	}
	// THE LOGGER'S OWN METHODS WRITE THE COUNTS, so what a constructor sets
	// on it after this (terminalEmergencyOnly) holds for them too.
	l.state.folder = repeats.New(repeats.Options{
		Write:     l.writeCount,
		Now:       func() time.Time { return l.clock() },
		Scheduler: func() clock.Scheduler { return l.scheduler },
	})
	sharedlogging.BeforeRelease(file, func(file io.Writer) error {
		return l.state.folder.FlushInto(
			func(line []byte) error { return writeFull(file, string(line)) },
			func(c repeats.Count) []byte { return []byte(l.countLine(c)) },
			func(line []byte) { l.refusedCount(string(line)) })
	})
	return l
}

// NewDurableOnly creates a logger that writes the record stream to the durable
// sink ALONE, keeping the terminal for the sink-failure record.
//
// This is what PRODUCTION uses. `New`'s mirroring is right when both sinks are
// the caller's to manage and wrong under launchd, where the terminal is an
// unbounded file nobody rolls.
func NewDurableOnly(file, terminal io.Writer, verboseEnabled bool) *Logger {
	level := sharedlogging.LevelInfo
	if verboseEnabled {
		level = sharedlogging.LevelDebug
	}
	return NewDurableOnlyAtLevel(file, terminal, level)
}

// NewDurableOnlyAtLevel creates the production logger at one explicit
// severity threshold.
func NewDurableOnlyAtLevel(file, terminal io.Writer, minimumLevel sharedlogging.Level) *Logger {
	return NewDurableOnlyWindow(file, terminal, sharedlogging.FixedWindow(minimumLevel))
}

// NewDurableOnlyWindow creates the production logger on the process's live
// level window: a level other than info reverts to info when its window ends,
// and the revert is recorded at info (operation store.logging.level-window).
func NewDurableOnlyWindow(file, terminal io.Writer, threshold *sharedlogging.Window) *Logger {
	l := newLogger(file, terminal, threshold)
	l.terminalEmergencyOnly = true
	return l
}

// levelWindowOperation is the operation of every level window record.
const levelWindowOperation = "store.logging.level-window"

// NoteLevelSelection records the process's startup level decision at info,
// when anything other than info was asked for.
func (l *Logger) NoteLevelSelection(sel sharedlogging.Selection) {
	if message, ok := sel.Note(); ok {
		l.LogMessage(Fields{Operation: levelWindowOperation, Level: "info", LevelWindow: sel.Context()}, message, nil)
	}
}

// With returns a logger that adds fields to every record. Explicit fields on
// a later With call replace earlier values of the same name.
func (l *Logger) With(fields Fields) *Logger {
	if l == nil {
		panic("shim-store logging: nil logger")
	}
	copy := *l
	copy.fields = merge(l.fields, fields)
	return &copy
}

// Measuring returns a logger whose records' context fields NAMES only measure:
// a record that differs from an earlier one in nothing else repeats it, and
// the count says the least and greatest value each took. A field named here
// holds a number.
func (l *Logger) Measuring(names ...string) *Logger {
	if l == nil {
		panic("shim-store logging: nil logger")
	}
	copy := *l
	copy.measuring = append(slices.Clone(l.measuring), names...)
	return &copy
}

// Log records normal-priority diagnostic output to shim-store.log and stderr:
// MESSAGE, a constant template, rendered from the record's named values.
func (l *Logger) Log(fields Fields, message template, values Values) {
	l.write("normal", fields, string(message), logsite.Caller(), values)
}

// LogVerbose records a debug-level verbose diagnostic. ZETTEL_LOG_LEVEL
// decides whether the record reaches either sink.
func (l *Logger) LogVerbose(fields Fields, message template, values Values) {
	l.write("verbose", fields, string(message), logsite.Caller(), values)
}

// LogMessage is Log of a message a helper forwards on its caller's behalf,
// keyed by the function that made it with logsite.Msg.
func (l *Logger) LogMessage(fields Fields, message logsite.Message, values Values) {
	l.write("normal", fields, message.Template(), message.Forwarded(), values)
}

// LogVerboseMessage is LogVerbose of a forwarded message.
func (l *Logger) LogVerboseMessage(fields Fields, message logsite.Message, values Values) {
	l.write("verbose", fields, message.Template(), message.Forwarded(), values)
}

// write records the call written as TEMPLATE in FUNCTION. A template naming
// a value the record does not hold, or one whose braces do not parse, is a
// defect of the call, which the static scan test (logsite_scan_test.go)
// exists to catch: it panics.
func (l *Logger) write(verbosity string, fields Fields, template, function string, values Values) {
	if l == nil {
		panic("shim-store logging: nil logger")
	}
	merged := merge(l.fields, fields)
	if merged.Operation == "" {
		panic("shim-store logging: operation is required")
	}
	level := merged.Level
	if level == "" {
		if verbosity == "verbose" {
			level = "debug"
		} else {
			level = "info"
		}
	}
	allowed, ended := l.threshold.Allows(level)
	if ended != nil {
		// The window is info now, so this record cannot end it again.
		l.LogMessage(Fields{Operation: levelWindowOperation, Level: "info", LevelWindow: ended.Context()}, ended.Message(), nil)
	}
	if !allowed {
		return
	}
	context := map[string]any{}
	for key, value := range map[string]string{
		"component":         merged.Component,
		"db":                merged.DatabasePath,
		"table":             merged.Table,
		"socket":            merged.Socket,
		"transaction":       merged.Transaction,
		"producer":          merged.Producer,
		"write_class":       merged.WriteClass,
		"agent_id":          merged.AgentID,
		"vendor_session_id": merged.VendorSessionID,
		"book_agent_id":     merged.BookAgentID,
		"write_id":          merged.WriteID,
		"upsert_key":        merged.UpsertKey,
		"position":          merged.Position,
		"watch_token_hash":  merged.WatchTokenHash,
		"rpc":               merged.RPC,
		"refusal_site":      merged.RefusalSite,
		"refusal_kind":      merged.RefusalKind,
		"file_id":           merged.FileID,
		"path":              merged.Path,
		"task_id":           merged.TaskID,
		"activity_id":       merged.ActivityID,
		"turn_id":           merged.TurnID,
		"subscriber":        merged.Subscriber,
		"terminal_owner":    merged.TerminalOwner,
		"terminal_reason":   merged.TerminalReason,
		"error":             merged.ErrorCause,
	} {
		if value != "" {
			context[key] = value
		}
	}
	for key, value := range merged.LevelWindow {
		context[key] = value
	}
	if len(merged.AgentIDs) != 0 {
		context["agent_ids"] = merged.AgentIDs
	}
	if len(merged.BookAgentIDs) != 0 {
		context["book_agent_ids"] = merged.BookAgentIDs
	}
	if merged.WriteSeq != 0 {
		context["write_seq"] = merged.WriteSeq
	}
	if merged.Offset != nil {
		context["offset"] = *merged.Offset
	}
	if merged.Statement != "" {
		context["statement"] = merged.Statement
		context["duration_ms"] = merged.Duration.Milliseconds()
		context["lock_wait_ms"] = merged.LockWait.Milliseconds()
		context["rows"] = merged.Rows
		context["threshold_ms"] = merged.Threshold.Milliseconds()
		if merged.WriteClass != "" {
			context["exec_ms"] = merged.Exec.Milliseconds()
		}
		if merged.UnsyncedPages != 0 {
			context["unsynced_pages"] = merged.UnsyncedPages
		}
		if merged.BudgetWindow != 0 {
			context["over_budget_recent"] = merged.OverBudget
			context["over_budget_window"] = merged.BudgetWindow
		}
	}
	if wal := merged.WAL; wal != nil {
		context["wal_frames"] = wal.Frames
		context["wal_backfilled"] = wal.Backfilled
		context["wal_read_marks"] = wal.ReadMarks
		context["wal_pinned_for_ms"] = wal.PinnedFor.Milliseconds()
		context["read_pool_open"] = wal.ReadPoolOpen
		context["read_pool_in_use"] = wal.ReadPoolInUse
		context["read_pool_idle"] = wal.ReadPoolIdle
	}
	terminal := merged.TerminalOwner != "" || merged.TerminalReason != ""
	if merged.Delivered != 0 || terminal {
		context["delivered"] = merged.Delivered
	}
	for key, value := range values {
		context[key] = value
	}
	message := logsite.MustRender(merged.Operation, template, context)
	at := l.clock()
	id := repeats.Identity{
		Runtime:         Runtime,
		PID:             l.pid(),
		Level:           level,
		Verbosity:       verbosity,
		Operation:       merged.Operation,
		Site:            logsite.Key(Runtime, function, template),
		Template:        template,
		ZettelSessionID: merged.ZettelSessionID,
		RequestID:       merged.RequestID,
	}
	// A record the sink refuses poisons it, so there is no later one for the
	// ticket to matter to.
	if _, verdict := l.state.folder.Admit(id, at, context, l.measuring); verdict == repeats.Counted {
		return
	}
	line := encode(id, at, message, context)
	l.toFile(func(file io.Writer) {
		if l.state.poisoned != nil {
			panic(fmt.Sprintf("shim-store logging: sink is poisoned: %v", l.state.poisoned))
		}
		if err := writeFull(file, line); err != nil {
			// Written here and in no helper: the function is part of the site's key.
			l.persistentSinkFailedLocked(logsite.Msg("persistent log sink write failed"), id.Operation, err)
		}
		l.mirrorLocked(line)
	})
}

// toFile is the ONE way the store's log is written, but for the counts the file
// asks for as it is let go of (BeforeRelease). WRITE has the file under state.mu,
// and what came of a roll it needed is recorded once the lock is let go of.
func (l *Logger) toFile(write func(file io.Writer)) {
	func() {
		l.state.mu.Lock()
		defer l.state.mu.Unlock()
		write(l.file)
	}()
	l.RecordRolls()
}

// RecordRolls records what came of the rolls of the store's log since the last
// call (sharedlogging.RollReport). A write's are recorded by toFile, and an
// expiry's by its caller, with this. The caller holds no lock of the logger.
func (l *Logger) RecordRolls() {
	own := *l
	own.fields, own.measuring = Fields{}, nil
	for _, r := range sharedlogging.TakeRollReports(l.file) {
		if r.Elsewhere {
			own.Log(Fields{Operation: "store.log.roll_elsewhere"},
				"rolling or ageing the store's log {log} was left to another process at {step} (rolled: {rolled}, {size_bytes} bytes, cap {cap_bytes}): {cause}",
				Values{
					"log": r.Path, "step": r.Step, "rolled": r.Rolled, "size_bytes": r.Size, "cap_bytes": r.Cap, "cause": r.Cause.Error(),
				})
			continue
		}
		own.Log(Fields{Operation: "store.log.roll_failed", Level: "error"},
			"a roll of the store's log {log} failed at {step} (rolled: {rolled}), so its {size_bytes} bytes stand against a cap of {cap_bytes}: {cause}",
			Values{
				"log": r.Path, "step": r.Step, "rolled": r.Rolled, "size_bytes": r.Size, "cap_bytes": r.Cap, "cause": r.Cause.Error(),
			})
	}
}

// writeCount writes one count of repeated records (repeats.Options.Write),
// under the same rule as every record: a sink that refuses it is poisoned, and
// the panic ends the process. It ends it from whichever goroutine the count
// was due on: the one whose record made room for itself, or the window's own
// timer, where nothing can recover it. The count's line goes to the terminal
// first, and every other open count's with it, since no caller holds them to
// say them again.
func (l *Logger) writeCount(take func() (repeats.Count, bool)) {
	l.toFile(func(file io.Writer) { l.writeHeldCount(file, take) })
}

// writeHeldCount writes the count TAKE answers to FILE and the terminal. Only
// toFile runs it.
func (l *Logger) writeHeldCount(file io.Writer, take func() (repeats.Count, bool)) {
	var line, operation string
	err := sharedlogging.WriteHeld(file, func() []byte {
		c, ok := take()
		if !ok {
			return nil
		}
		line, operation = l.countLine(c), c.Identity.Operation
		if l.state.poisoned != nil {
			l.refusedCount(line)
			panic(fmt.Sprintf("shim-store logging: sink is poisoned: %v", l.state.poisoned))
		}
		return []byte(line)
	})
	if err != nil {
		l.persistentSinkFailedLocked(logsite.Msg("the persistent log sink refused a count of repeated records"), operation, err, []byte(line))
	}
	if line != "" {
		l.mirrorLocked(line)
	}
}

// refusedCount leaves a count's LINE, which the persistent sink did not take,
// on the terminal, the last place left to say it.
func (l *Logger) refusedCount(line string) {
	if err := writeFull(l.stderr, line); err != nil {
		panic(fmt.Sprintf("shim-store logging: the persistent sink refused a count of repeated records, and stderr failed too: %v; the count: %s", err, line))
	}
}

func (l *Logger) countLine(c repeats.Count) string {
	return encode(c.Identity, l.clock(), c.Message, c.Context)
}

// poisonLocked takes the sink out of service for CAUSE and answers the lines of
// the counts still open, which the caller says where it still can before it
// panics. No record is counted from here on: each meets the poison. The caller
// holds state.mu.
func (l *Logger) poisonLocked(cause error) [][]byte {
	l.state.poisoned = cause
	return l.state.folder.GiveUp(func(c repeats.Count) []byte { return []byte(l.countLine(c)) })
}

// writeCounts writes LINES to w, and answers those it refused.
func writeCounts(w io.Writer, lines ...[]byte) (refused []byte, err error) {
	return repeats.WriteEach(func(line []byte) error { return writeFull(w, string(line)) }, lines...)
}

// encode answers the record's line.
func encode(id repeats.Identity, at time.Time, message string, context map[string]any) string {
	payload, err := json.Marshal(record{
		Timestamp:       sharedlogging.Timestamp(at),
		Runtime:         id.Runtime,
		PID:             id.PID,
		Level:           id.Level,
		Verbosity:       id.Verbosity,
		Operation:       id.Operation,
		Message:         message,
		Site:            id.Site,
		Template:        id.Template,
		ZettelSessionID: id.ZettelSessionID,
		RequestID:       id.RequestID,
		Context:         context,
	})
	if err != nil {
		panic(fmt.Sprintf("shim-store logging: encode record: %v", err))
	}
	return string(payload) + "\n"
}

// persistentSinkFailedLocked poisons the sink that refused a record of
// OPERATION with CAUSE, says EMERGENCY on the terminal, and panics. The durable sink
// is the canonical record: its failure can only be reported through the
// terminal before the caller is stopped. The counts still open are said there
// first, after COUNT, the one refused if the record was one. CAUSE is said with
// what is not recorded yet of the file's rolls. The caller holds state.mu.
func (l *Logger) persistentSinkFailedLocked(emergency logsite.Message, operation string, cause error, count ...[]byte) {
	cause = sharedlogging.WithRollReports(l.file, cause)
	counts := append(count, l.poisonLocked(fmt.Errorf("persistent sink: %w", cause))...)
	if unsaid, err := writeCounts(l.stderr, counts...); err != nil {
		panic(fmt.Sprintf("shim-store logging: persistent sink failed: %v; stderr failed too: %v; the counts of repeated records neither took: %s", cause, err, unsaid))
	}
	line := encode(repeats.Identity{
		Runtime:   Runtime,
		PID:       l.pid(),
		Level:     "error",
		Verbosity: "normal",
		Operation: "store.logging.sink-failure",
		Site:      logsite.Key(Runtime, emergency.Function(), emergency.Template()),
		Template:  emergency.Template(),
	}, l.clock(), emergency.Template(), map[string]any{"error": cause.Error(), "target_operation": operation})
	if terminalErr := writeFull(l.stderr, line); terminalErr != nil {
		panic(fmt.Sprintf("shim-store logging: persistent sink failed: %v; emergency stderr also failed: %v", cause, terminalErr))
	}
	panic(fmt.Sprintf("shim-store logging: persistent sink failed: %v", cause))
}

// mirrorLocked copies LINE to the terminal, for a logger that mirrors its
// records there. A terminal that fails poisons the logger too, and the counts
// still open go to the file, which took LINE. The panic says what is not recorded
// yet of the file's rolls, since no record follows it. The caller holds state.mu.
func (l *Logger) mirrorLocked(line string) {
	if l.terminalEmergencyOnly {
		return
	}
	if err := writeFull(l.stderr, line); err != nil {
		if unsaid, refusal := writeCounts(l.file, l.poisonLocked(fmt.Errorf("stderr sink: %w", err))...); refusal != nil {
			panic(fmt.Sprintf("shim-store logging: stderr sink failed: %v; the persistent sink failed too: %v; the counts of repeated records neither took: %s", err, sharedlogging.WithRollReports(l.file, refusal), unsaid))
		}
		panic(fmt.Sprintf("shim-store logging: stderr sink failed: %v", sharedlogging.WithRollReports(l.file, err)))
	}
}

// writeFull completes ordinary partial writes. JSONL records are atomic at the
// logger boundary, so zero or invalid progress is a hard failure.
func writeFull(w io.Writer, value string) error {
	for len(value) > 0 {
		n, err := io.WriteString(w, value)
		if n < 0 || n > len(value) {
			return fmt.Errorf("invalid write count %d for %d bytes", n, len(value))
		}
		value = value[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func merge(base, extra Fields) Fields {
	for _, pair := range []struct{ dst, src *string }{
		{&base.Component, &extra.Component},
		{&base.DatabasePath, &extra.DatabasePath},
		{&base.Table, &extra.Table},
		{&base.Socket, &extra.Socket},
		{&base.Transaction, &extra.Transaction},
		{&base.Operation, &extra.Operation},
		{&base.Level, &extra.Level},
		{&base.ZettelSessionID, &extra.ZettelSessionID},
		{&base.RequestID, &extra.RequestID},
		{&base.Producer, &extra.Producer},
		{&base.WriteClass, &extra.WriteClass},
		{&base.AgentID, &extra.AgentID},
		{&base.VendorSessionID, &extra.VendorSessionID},
		{&base.BookAgentID, &extra.BookAgentID},
		{&base.WriteID, &extra.WriteID},
		{&base.UpsertKey, &extra.UpsertKey},
		{&base.Position, &extra.Position},
		{&base.WatchTokenHash, &extra.WatchTokenHash},
		{&base.RPC, &extra.RPC},
		{&base.RefusalSite, &extra.RefusalSite},
		{&base.RefusalKind, &extra.RefusalKind},
		{&base.FileID, &extra.FileID},
		{&base.Path, &extra.Path},
		{&base.TaskID, &extra.TaskID},
		{&base.ActivityID, &extra.ActivityID},
		{&base.TurnID, &extra.TurnID},
		{&base.Subscriber, &extra.Subscriber},
		{&base.TerminalOwner, &extra.TerminalOwner},
		{&base.TerminalReason, &extra.TerminalReason},
		{&base.ErrorCause, &extra.ErrorCause},
		{&base.Statement, &extra.Statement},
	} {
		if *pair.src != "" {
			*pair.dst = *pair.src
		}
	}
	if extra.LevelWindow != nil {
		base.LevelWindow = extra.LevelWindow
	}
	if extra.WriteSeq != 0 {
		base.WriteSeq = extra.WriteSeq
	}
	if len(extra.AgentIDs) != 0 {
		base.AgentIDs = extra.AgentIDs
	}
	if len(extra.BookAgentIDs) != 0 {
		base.BookAgentIDs = extra.BookAgentIDs
	}
	if extra.Offset != nil {
		base.Offset = extra.Offset
	}
	if extra.Delivered != 0 {
		base.Delivered = extra.Delivered
	}
	if extra.Duration != 0 {
		base.Duration = extra.Duration
	}
	if extra.LockWait != 0 {
		base.LockWait = extra.LockWait
	}
	if extra.Exec != 0 {
		base.Exec = extra.Exec
	}
	if extra.Rows != 0 {
		base.Rows = extra.Rows
	}
	if extra.Threshold != 0 {
		base.Threshold = extra.Threshold
	}
	if extra.UnsyncedPages != 0 {
		base.UnsyncedPages = extra.UnsyncedPages
	}
	if extra.BudgetWindow != 0 {
		base.OverBudget = extra.OverBudget
		base.BudgetWindow = extra.BudgetWindow
	}
	if extra.WAL != nil {
		base.WAL = extra.WAL
	}
	return base
}
