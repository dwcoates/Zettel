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
	"strings"
	"sync"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/clock/clocktest"
	"zettel/logging/logsite"
	"zettel/logging/repeats"
	"zettel/logging/rolltest"
)

func TestMain(m *testing.M) {
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// sinks builds a logger over in-memory sinks with a fixed clock and pid, so a
// record's bytes are entirely determined by the call under test.
func sinks(t *testing.T, verbose bool) (*Logger, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	stderr, file := &bytes.Buffer{}, &bytes.Buffer{}
	level := sharedlogging.LevelInfo
	if verbose {
		level = sharedlogging.LevelDebug
	}
	l := NewAtLevel(stderr, file, level)
	l.now = func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) }
	l.pid = func() int { return 4242 }
	return l, stderr, file
}

type recordingForwarder struct {
	address string
	err     error
	errors  []error
	// notReadyFor is how many leading Ready probes report the daemon is not yet
	// serving; zero (the default) means the daemon is serving from the first
	// probe, so a forward that fails is a genuine outage.
	notReadyFor int
	mu          sync.Mutex
	records     []ForwardRecord
	readyProbes int
}

func (f *recordingForwarder) Forward(record ForwardRecord) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, record)
	if index := len(f.records) - 1; index < len(f.errors) {
		return f.address, f.errors[index]
	}
	return f.address, f.err
}

func (f *recordingForwarder) Ready() (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readyProbes++
	return f.address, f.readyProbes > f.notReadyFor
}

func (f *recordingForwarder) Records() []ForwardRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ForwardRecord(nil), f.records...)
}

type blockingForwarder struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (f *blockingForwarder) Ready() (string, bool) { return "127.0.0.1:8123", true }

func (f *blockingForwarder) Forward(ForwardRecord) (string, error) {
	f.once.Do(func() { close(f.started) })
	<-f.release
	return "127.0.0.1:8123", nil
}

func forwardingSinks(t *testing.T, verbose bool, forwarder Forwarder) (*Logger, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	terminal, global := &bytes.Buffer{}, &bytes.Buffer{}
	level := sharedlogging.LevelInfo
	if verbose {
		level = sharedlogging.LevelDebug
	}
	l := NewForwardingDurableOnlyAtLevel(terminal, global, level, forwarder)
	l.now = func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 123456000, time.UTC) }
	l.pid = func() int { return 4242 }
	// THE LADDER IS EXERCISED, NOT WAITED ON. Its inter-attempt delay is the
	// one thing in it measured in real seconds, so the suite replaces the wait
	// itself rather than shortening it — no test here ever sleeps, and none
	// races a timer.
	l.forwardWait = func(time.Duration) bool { return true }
	return l, terminal, global
}

// failures builds a retry ladder's worth of the same error, so a subject can
// say "this record's every attempt failed" without restating the count.
func failures(n int, err error) []error {
	out := make([]error, n)
	for i := range out {
		out[i] = err
	}
	return out
}

func decode(t *testing.T, raw string) record {
	t.Helper()
	var got record
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decoding record %q: %v", raw, err)
	}
	return got
}

func TestLogWritesBothSinks(t *testing.T) {
	// Arrange.
	l, stderr, file := sinks(t, false)

	// Act.
	l.With(Context{Operation: "cycle"}).Log("hello", nil)

	// Assert.
	if file.String() != stderr.String() {
		t.Fatalf("sinks disagree: file=%q stderr=%q", file.String(), stderr.String())
	}
	if got := decode(t, file.String()).Message; got != "hello" {
		t.Fatalf("message = %q, want %q", got, "hello")
	}
}

func TestVerboseSuppressedWhenDisabled(t *testing.T) {
	// Arrange.
	l, stderr, file := sinks(t, false)

	// Act.
	l.With(Context{Operation: "cycle"}).LogVerbose("chatter", nil)

	// Assert.
	if file.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("verbose record emitted while disabled: file=%q stderr=%q", file.String(), stderr.String())
	}
}

func TestVerboseEmittedWhenEnabled(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, true)

	// Act.
	l.With(Context{Operation: "cycle"}).LogVerbose("chatter", nil)

	// Assert.
	got := decode(t, file.String())
	if got.Verbosity != "verbose" || got.Level != "debug" {
		t.Fatalf("verbose classification = level %q verbosity %q, want debug/verbose", got.Level, got.Verbosity)
	}
}

func TestWorkspaceAttributionIsPromotedOnTheRecord(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)

	// Act.
	l.With(Context{
		Operation: "watch", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef", ClaudeSessionID: "session-1",
	}).Log("watching", nil)

	// Assert.
	got := decode(t, file.String())
	if got.WorkspaceDir != "/work/repo" || got.WorkspaceID != "deadbeef" || got.ClaudeSessionID != "session-1" {
		t.Fatalf("promoted attribution = %#v", got)
	}
	if _, exists := got.Context["workspace_id"]; exists {
		t.Fatalf("workspace_id was buried in context: %#v", got.Context)
	}
}

func TestRegisteredFileSuppliesWorkspaceAttributionToPathOnlyRecords(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)
	bound := l.With(Context{Component: "sidecar"})
	bound.RegisterFile(Context{
		Path: "/tmp/session.jsonl", WorkspaceDir: "/work/repo",
		WorkspaceID: "deadbeef", ClaudeSessionID: "session-1",
	})

	// Act.
	bound.With(Context{Operation: "poll", Path: "/tmp/session.jsonl"}).Log("polling", nil)

	// Assert.
	got := decode(t, file.String())
	if got.WorkspaceDir != "/work/repo" || got.WorkspaceID != "deadbeef" || got.ClaudeSessionID != "session-1" {
		t.Fatalf("registered attribution = %#v", got)
	}
}

func TestFileScopedRecordIsForwarded(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, terminal, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "watch", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1", Path: "/work/repo/session.jsonl",
	}).Log("watching", nil)
	l.Close()

	// Assert.
	records := forwarder.Records()
	if len(records) != 1 {
		t.Fatalf("forwarded records = %d, want 1", len(records))
	}
	got := records[0]
	if got.WorkspaceDir != "/work/repo" || got.WorkspaceID != "deadbeef" || got.ClaudeSessionID != "session-1" {
		t.Fatalf("forwarded workspace identity = %+v", got)
	}
	if got.Context["pid"] != 4242 || got.Context["claude_session_id"] != "session-1" {
		t.Fatalf("forwarded process/session context = %v", got.Context)
	}
	if terminal.Len() != 0 || global.Len() != 0 {
		t.Fatalf("file-scoped record also reached a local sink: terminal=%q global=%q", terminal.String(), global.String())
	}
}

func TestFileScopedForwardingDoesNotBlockLogging(t *testing.T) {
	// Arrange.
	forwarder := &blockingForwarder{started: make(chan struct{}), release: make(chan struct{})}
	l, _, _ := forwardingSinks(t, false, forwarder)
	logged := make(chan struct{})

	// Act.
	go func() {
		l.With(Context{
			Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
			ClaudeSessionID: "session-1",
		}).Log("polling", nil)
		close(logged)
	}()

	// Assert.
	select {
	case <-logged:
	case <-time.After(time.Second):
		close(forwarder.release)
		t.Fatal("file-scoped logging waited for ClientLog")
	}
	select {
	case <-forwarder.started:
	case <-time.After(time.Second):
		close(forwarder.release)
		t.Fatal("queued file-scoped record was not forwarded")
	}
	close(forwarder.release)
	l.Close()
}

func TestGlobalRecordIsNotForwarded(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{Operation: "start"}).Log("sidecar starting", nil)
	l.Close()

	// Assert.
	if records := forwarder.Records(); len(records) != 0 {
		t.Fatalf("global record was forwarded: %+v", records)
	}
	if got := decode(t, global.String()).Operation; got != "start" {
		t.Fatalf("global sink operation = %q, want start", got)
	}
}

func TestForwardFailureIsRecordedOnceAndLoggingContinues(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", err: errors.New("connection refused")}
	l, _, global := forwardingSinks(t, false, forwarder)
	file := Context{WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef", ClaudeSessionID: "session-1"}

	// Act.
	l.With(mergeContext(file, Context{Operation: "poll"})).Log("polling", nil)
	l.With(mergeContext(file, Context{Operation: "commit"})).Log("committing", nil)
	l.With(Context{Operation: "rescan"}).Log("rescan complete", nil)
	l.Close()

	// Assert: both records climbed the whole ladder, and the outage is stated
	// ONCE — with the two undelivered records themselves kept in the global
	// sink rather than dropped.
	if records := forwarder.Records(); len(records) != 2*defaultForwardAttempts {
		t.Fatalf("forward attempts = %d, want both file records retried %d times", len(records), defaultForwardAttempts)
	}
	operations := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		operations[decode(t, line).Operation]++
	}
	want := map[string]int{"sidecar.logging.forward-failure": 1, "rescan": 1, "poll": 1, "commit": 1}
	for operation, count := range want {
		if operations[operation] != count {
			t.Fatalf("global operations = %v, want %v", operations, want)
		}
	}
}

func TestForwardFailureIsRecordedAgainAfterRecovery(t *testing.T) {
	// Arrange: one outage, a recovery, then a second outage.
	script := append(failures(defaultForwardAttempts, errors.New("connection refused")), nil)
	script = append(script, failures(defaultForwardAttempts, errors.New("connection reset"))...)
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", errors: script}
	l, _, global := forwardingSinks(t, false, forwarder)
	file := Context{Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef", ClaudeSessionID: "session-1"}

	// Act.
	l.With(file).Log("first outage", nil)
	l.With(file).Log("recovered", nil)
	l.With(file).Log("second outage", nil)
	l.Close()

	// Assert.
	failureRecords := 0
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if decode(t, line).Operation == "sidecar.logging.forward-failure" {
			failureRecords++
		}
	}
	if failureRecords != 2 {
		t.Fatalf("forwarding failure records = %d, want one per outage window: %q", failureRecords, global.String())
	}
}

// A DAEMON THAT IS BOOTING IS NOT A DAEMON THAT IS GONE. Its boot
// reconciliation answers no rpc, so the first attempt deadlines and a later one
// lands; one attempt lost the diagnostic to a window that fixes itself.
func TestABootingDaemonIsRetriedUntilItAnswers(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:53952", errors: []error{
		errors.New("WatchWorkspaceRoster at 127.0.0.1:53952: deadline_exceeded"),
		errors.New("WatchWorkspaceRoster at 127.0.0.1:53952: deadline_exceeded"),
		nil,
	}}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert: it was delivered, so nothing was recorded as a failure.
	if got := len(forwarder.Records()); got != 3 {
		t.Fatalf("forward attempts = %d, want the two deadlines plus the delivery", got)
	}
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("a retry that succeeded was still reported as a failure: %q", global.String())
	}
}

// A DAEMON SEEN SERVING AND THEN REPLACED IS NOT A STUCK DAEMON. The forwarder
// wraps a connection failure with ErrForwardTargetNotThere when the target
// this attempt dialed is provably gone (dead pid, or daemon.addr changed);
// forwardLoop must not manufacture a WARN for that even though the daemon was
// seen serving earlier in the ladder — that WARN belongs only to a daemon that
// is genuinely stuck, not one that was replaced mid-flight.
func TestATargetGoneAfterSeenServingIsTransientNotAWarn(t *testing.T) {
	// Arrange: the daemon answers Ready every time (seenServing latches true),
	// but every Forward attempt fails because the target it dialed is gone.
	forwarder := &recordingForwarder{
		address: "127.0.0.1:8123",
		err:     fmt.Errorf("ClientLog at 127.0.0.1:8123: dial tcp: connection refused: %w", ErrForwardTargetNotThere),
	}
	l, _, global := forwardingSinks(t, true, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert: no WARN was manufactured, but the transient is narrated at DEBUG
	// and the record itself is still kept in the global sink.
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("a target-not-there failure was reported as a WARN outage: %q", global.String())
	}
	operations := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		operations[decode(t, line).Operation]++
	}
	want := map[string]int{"sidecar.logging.forward-deferred": 1, "poll": 1}
	for operation, count := range want {
		if operations[operation] != count {
			t.Fatalf("global operations = %v, want %v", operations, want)
		}
	}
}

// A NEVER-SERVED ADDRESS IS A BOOTING ADDRESS, EVEN WITH A GLOBALLY-LATCHED
// seenServing. The forwarder wraps a connection failure with
// ErrForwardTargetBooting when the address this attempt dialed has never once
// been seen accepting, regardless of this ladder's own seenServing (which
// tracks only whether SOME daemon answered a probe or forward, never which
// address). forwardLoop must not manufacture a WARN for that per-address
// startup transient — the realtest 1 shape: daemon A was seen serving, and
// daemon B's address then refuses during its own boot window.
func TestATargetBootingIsTransientNotAWarn(t *testing.T) {
	// Arrange: Ready answers true from the first probe (seenServing latches
	// true), but every Forward attempt fails because the address this record
	// targets has never itself been seen accepting.
	forwarder := &recordingForwarder{
		address: "127.0.0.1:8123",
		err:     fmt.Errorf("ClientLog at 127.0.0.1:8123: dial tcp: connection refused: %w", ErrForwardTargetBooting),
	}
	l, _, global := forwardingSinks(t, true, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert: no WARN was manufactured, but the transient is narrated at DEBUG
	// and the record itself is still kept in the global sink.
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("a booting-target failure was reported as a WARN outage: %q", global.String())
	}
	operations := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		operations[decode(t, line).Operation]++
	}
	want := map[string]int{"sidecar.logging.forward-deferred": 1, "poll": 1}
	for operation, count := range want {
		if operations[operation] != count {
			t.Fatalf("global operations = %v, want %v", operations, want)
		}
	}
}

// AN UNRESOLVABLE WORKSPACE IS FORWARDED UNATTRIBUTED, NOT WARNED, NOT RETRIED.
// The record named a workspace that a healthy, fully-delivered roster does not
// contain -- a macOS temp-root -- so the daemon is serving fine but the dir
// cannot be attributed. It must be narrated at DEBUG, kept in the global sink,
// and attempted only ONCE: retrying cannot make an absent dir appear.
func TestAnUnresolvableWorkspaceIsForwardedUnattributedAtDebug(t *testing.T) {
	// Arrange: the daemon answers Ready (it is serving), but every Forward
	// returns the unresolvable-workspace sentinel -- the roster delivered and
	// this dir was absent from it.
	forwarder := &recordingForwarder{
		address: "127.0.0.1:8123",
		err:     fmt.Errorf("workspace %q is absent from the delivered roster: %w", "/tmp", ErrForwardWorkspaceUnresolvable),
	}
	l, _, global := forwardingSinks(t, true, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/tmp", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert: no WARN outage was manufactured, the transient is narrated at
	// DEBUG, and the record itself is kept unattributed in the global sink.
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("an unresolvable-workspace forward was reported as a WARN outage: %q", global.String())
	}
	operations := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		operations[decode(t, line).Operation]++
	}
	want := map[string]int{"sidecar.logging.forward-deferred": 1, "poll": 1}
	for operation, count := range want {
		if operations[operation] != count {
			t.Fatalf("global operations = %v, want %v", operations, want)
		}
	}
	// The ladder is abandoned at once: exactly one Forward attempt, never the
	// six-rung retry ladder that a transport transient would climb.
	if attempts := len(forwarder.Records()); attempts != 1 {
		t.Fatalf("forward attempts = %d, want a single attempt with no retry", attempts)
	}
}

// The count is what separates "the daemon was slow to boot" from "the daemon is
// not there", so the one failure record carries it.
func TestTheForwardFailureRecordCarriesItsAttemptCount(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", err: errors.New("connection refused")}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert.
	var failure record
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "sidecar.logging.forward-failure" {
			failure = got
		}
	}
	if failure.Level != "warn" {
		t.Fatalf("forward-failure level = %q, want warn", failure.Level)
	}
	if got := failure.Context["attempt"]; got != float64(defaultForwardAttempts) {
		t.Fatalf("attempt = %v, want the whole ladder (%d)", got, defaultForwardAttempts)
	}
}

// AN UNDELIVERABLE DIAGNOSTIC IS NOT A DISCARDED ONE: the workspace sink is
// unreachable, so the record lands in the global durable sink instead.
func TestAnUndeliverableRecordIsKeptInTheGlobalSink(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", err: errors.New("connection refused")}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert.
	var kept record
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "poll" {
			kept = got
		}
	}
	if kept.Message != "polling" {
		t.Fatalf("the undelivered file-scoped record is not in the global sink: %q", global.String())
	}
	if kept.Context["forward_undelivered"] != true {
		t.Fatalf("the kept record does not say it was never delivered: %v", kept.Context)
	}
	if kept.WorkspaceDir != "/work/repo" {
		t.Fatalf("the kept record lost its workspace attribution: %+v", kept)
	}
}

func TestForwardedRecordCarriesItsTimestampAndVerboseClass(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, _, _ := forwardingSinks(t, true, forwarder)

	// Act.
	l.With(Context{
		Operation: "tail-pickup", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).LogVerbose("picked up one frame", nil)
	l.Close()

	// Assert.
	got := forwarder.Records()[0]
	wantTimestamp := sharedlogging.Timestamp(time.Date(2026, 8, 29, 12, 0, 0, 123456000, time.UTC).Local())
	if got.Timestamp != wantTimestamp {
		t.Fatalf("forwarded timestamp = %q, want the sidecar's own instant %q", got.Timestamp, wantTimestamp)
	}
	if got.Level != "debug" || !got.Verbose {
		t.Fatalf("forwarded classification = level %q verbose %t, want debug/true", got.Level, got.Verbose)
	}
}

func TestFilteredRecordStillRejectsIncompleteWorkspaceAttribution(t *testing.T) {
	// Arrange.
	var stderr, file bytes.Buffer
	l := NewAtLevel(&stderr, &file, sharedlogging.LevelError)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("filtered record accepted an incomplete workspace identity")
		}
	}()

	// Act.
	l.With(Context{Operation: "watch", WorkspaceDir: "/work/repo"}).LogVerbose("watching", nil)
}

func TestCorrelationKeysRendered(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)
	ctx := Context{
		Operation: "write-batch", Component: "storeclient", Producer: "shim-claude-sidecar",
		AgentID: "agent-1", VendorSessionID: "vendor-1", BookAgentID: "book-1",
		WriteID: "w1", UpsertKey: "activity:a1", Position: "p1", WriteSeq: Seq(7),
		WatchTokenHash: "deadbeef", RPC: "/store.v1.ShimStore/WriteBatch",
		FileID: "16777232:99", Path: "/tmp/t.jsonl", Offset: Off(512),
		TaskID: "b1", ActivityID: "a1", TurnID: "t1", StoreSocket: "/tmp/s.sock",
	}

	// Act.
	l.With(ctx).Log("wrote", nil)

	// Assert.
	got := decode(t, file.String()).Context
	want := map[string]any{
		"component": "storeclient", "producer": "shim-claude-sidecar", "agent_id": "agent-1",
		"vendor_session_id": "vendor-1", "book_agent_id": "book-1", "write_id": "w1",
		"upsert_key": "activity:a1", "position": "p1", "write_seq": float64(7),
		"watch_token_hash": "deadbeef", "rpc": "/store.v1.ShimStore/WriteBatch",
		"file_id": "16777232:99", "path": "/tmp/t.jsonl", "offset": float64(512),
		"task_id": "b1", "activity_id": "a1", "turn_id": "t1", "store_socket": "/tmp/s.sock",
	}
	for key, wantValue := range want {
		if got[key] != wantValue {
			t.Errorf("context[%q] = %v, want %v", key, got[key], wantValue)
		}
	}
	if len(got) != len(want) {
		t.Errorf("context has %d keys, want %d: %v", len(got), len(want), got)
	}
}

func TestRetiredAddressingKeysAbsent(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)

	// Act.
	l.With(Context{Operation: "cycle", AgentID: "agent-1"}).Log("no session ordinals here", nil)

	// Assert.
	for _, retired := range []string{"claude_session_id", "seq", "from_seq", "replay_from_seq", "zettel_session_id"} {
		if strings.Contains(file.String(), retired) {
			t.Errorf("record still carries the retired key %q: %s", retired, file.String())
		}
	}
}

func TestUnsetOffsetOmitted(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)

	// Act.
	l.With(Context{Operation: "cycle", Path: "/tmp/t.jsonl"}).Log("no offset known", nil)

	// Assert.
	if _, ok := decode(t, file.String()).Context["offset"]; ok {
		t.Fatalf("absent offset rendered as a sentinel: %s", file.String())
	}
}

func TestZeroOffsetRendered(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)

	// Act.
	l.With(Context{Operation: "cycle", Offset: Off(0)}).Log("start of file", nil)

	// Assert.
	if got := decode(t, file.String()).Context["offset"]; got != float64(0) {
		t.Fatalf("offset = %v, want 0 present", got)
	}
}

func TestWithOverridesEarlierValues(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, false)
	base := l.With(Context{Operation: "cycle", Component: "root", AgentID: "agent-1"})

	// Act.
	base.With(Context{Operation: "poll", Component: "tail"}).Log("bound", nil)

	// Assert.
	got := decode(t, file.String())
	if got.Operation != "poll" || got.Context["component"] != "tail" || got.Context["agent_id"] != "agent-1" {
		t.Fatalf("merged record = %+v", got)
	}
}

func TestMissingOperationPanics(t *testing.T) {
	// Arrange.
	l, _, _ := sinks(t, false)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a record with no operation was accepted")
		}
	}()

	// Act.
	l.With(Context{}).Log("nameless", nil)
}

func TestInvalidLevelPanics(t *testing.T) {
	// Arrange.
	l, _, _ := sinks(t, false)
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("an invalid level was accepted")
		}
	}()

	// Act.
	l.With(Context{Operation: "cycle", Level: "catastrophe"}).Log("bad level", nil)
}

// failingWriter fails every write, standing in for a full or unlinked log file.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk gone") }

func TestSinkFailurePanicsAfterTerminalReport(t *testing.T) {
	// Arrange.
	stderr := &bytes.Buffer{}
	l := New(stderr, failingWriter{})
	l.now = func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) }
	l.pid = func() int { return 4242 }
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("a failed persistent sink did not stop the caller")
		}
		if !strings.Contains(stderr.String(), "sidecar.logging.sink-failure") {
			t.Fatalf("sink failure was not narrated to the terminal: %q", stderr.String())
		}
	}()

	// Act.
	l.With(Context{Operation: "cycle"}).Log("doomed", nil)
}

func TestSinkEmergencySkipsPersistentSink(t *testing.T) {
	// Arrange.
	stderr := &bytes.Buffer{}
	l := New(stderr, failingWriter{})
	l.now = func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) }
	l.pid = func() int { return 4242 }

	// Act.
	l.With(Context{Operation: "store-write", Level: "error", SinkEmergency: true}).Log("store unreachable", nil)

	// Assert.
	if got := decode(t, stderr.String()).Operation; got != "store-write" {
		t.Fatalf("emergency record = %q, want the caller's operation", got)
	}
}

func TestARecoveryRecordCarriesItsAttemptAndArmedBackoff(t *testing.T) {
	// Arrange. An outage's progress must be filterable: "which attempt" and
	// "how long until the next one" are facts a reader joins on, not prose.
	var sink bytes.Buffer
	log := New(io.Discard, &sink).With(Context{Component: "sidecar"})

	// Act.
	log.With(Context{
		Operation: "recover-cursors", Level: "warn",
		Attempt: Attempt(3), BackoffMs: BackoffMs(1500 * time.Millisecond),
	}).Log("recovery attempt failed", nil)

	// Assert.
	ctx := decodeOneContext(t, &sink)
	if got := ctx["attempt"]; got != float64(3) {
		t.Fatalf("attempt = %v, want 3", got)
	}
	if got := ctx["backoff_ms"]; got != float64(1500) {
		t.Fatalf("backoff_ms = %v, want 1500", got)
	}
}

func TestARecordThatArmsNoBackoffOmitsTheKeyEntirely(t *testing.T) {
	// Arrange. Absence is presence-shaped: an unset backoff must be missing
	// rather than reported as a zero delay that reads as "retrying now".
	var sink bytes.Buffer
	log := New(io.Discard, &sink).With(Context{Component: "sidecar"})

	// Act.
	log.With(Context{Operation: "recover-cursors"}).Log("cursors recovered", nil)

	// Assert.
	ctx := decodeOneContext(t, &sink)
	if _, ok := ctx["backoff_ms"]; ok {
		t.Fatalf("backoff_ms is present on a record that armed none: %v", ctx)
	}
	if _, ok := ctx["attempt"]; ok {
		t.Fatalf("attempt is present on a record that made none: %v", ctx)
	}
}

// decodeOneContext reads the single record a test wrote and returns its context.
func decodeOneContext(t *testing.T, sink *bytes.Buffer) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(sink.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("records = %d, want exactly 1: %q", len(lines), sink.String())
	}
	var rec struct {
		Context map[string]any `json:"context"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("record is not JSON: %v", err)
	}
	return rec.Context
}

// TestDurableOnlyWithholdsAnOrdinaryRecordFromTheTerminal covers the bound on
// the launchd stderr file: the record stream is durable-sink-only, so the file
// nobody rolls stops receiving a second copy of a log that is already rotated.
func TestDurableOnlyWithholdsAnOrdinaryRecordFromTheTerminal(t *testing.T) {
	// Arrange.
	stderr, file := &bytes.Buffer{}, &bytes.Buffer{}
	l := NewDurableOnly(stderr, file)
	l.now = func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) }
	l.pid = func() int { return 4242 }

	// Act.
	l.With(Context{Operation: "cycle"}).Log("an ordinary lifecycle record", nil)

	// Assert: durably recorded, and not mirrored.
	if got := decode(t, file.String()).Operation; got != "cycle" {
		t.Fatalf("the durable sink holds operation %q, want the caller's", got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("an ordinary record reached the terminal under NewDurableOnly: %q", stderr.String())
	}
}

// TestDurableOnlyStillNarratesAnEmergencyToTheTerminal covers the carve-out: a
// failure OF the durable sink can only be reported through the terminal, so
// withholding the ordinary stream must not close that channel.
func TestDurableOnlyStillNarratesAnEmergencyToTheTerminal(t *testing.T) {
	// Arrange.
	stderr := &bytes.Buffer{}
	l := NewDurableOnly(stderr, &bytes.Buffer{})
	l.now = func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) }
	l.pid = func() int { return 4242 }

	// Act.
	l.With(Context{Operation: "store-write", Level: "error", SinkEmergency: true}).Log("store unreachable", nil)

	// Assert.
	if got := decode(t, stderr.String()).Operation; got != "store-write" {
		t.Fatalf("emergency record = %q, want the caller's operation on the terminal", got)
	}
}

// A resource forwarded before its producer has published is a STARTUP
// TRANSIENT. A daemon that is merely not-yet-serving and then becomes reachable
// within the ladder is delivered to, so nothing is warned and the record is not
// forwarded prematurely.
func TestANotYetServingDaemonThatBecomesReachableIsNotWarned(t *testing.T) {
	// Arrange: the daemon is not serving for the first two readiness probes,
	// then answers and the forward lands.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", notReadyFor: 2}
	l, _, global := forwardingSinks(t, true, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert: it forwarded exactly once, only after the daemon was live, and
	// nothing was reported as a failure or a lost transient.
	if got := len(forwarder.Records()); got != 1 {
		t.Fatalf("forward attempts = %d, want one forward after the daemon began serving", got)
	}
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("a booting daemon that became reachable was reported as a failure: %q", global.String())
	}
	if strings.Contains(global.String(), "forward-deferred") {
		t.Fatalf("a delivered record was still recorded as a deferred transient: %q", global.String())
	}
}

// A daemon that never begins serving across the whole ladder is a STARTUP
// TRANSIENT, not an outage: no WARN, the transient is narrated at DEBUG, and the
// record is not forwarded prematurely.
func TestADaemonThatNeverBeginsServingIsNotWarned(t *testing.T) {
	// Arrange: readiness never reports the daemon live.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", notReadyFor: defaultForwardAttempts}
	l, _, global := forwardingSinks(t, true, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert: it never forwarded prematurely, and the transient is DEBUG, not a
	// WARN.
	if got := len(forwarder.Records()); got != 0 {
		t.Fatalf("forward attempts = %d, want none against a daemon that never served", got)
	}
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("a daemon that never began serving manufactured a failure WARN: %q", global.String())
	}
	var deferred record
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "sidecar.logging.forward-deferred" {
			deferred = got
		}
	}
	if deferred.Level != "debug" {
		t.Fatalf("forward-deferred level = %q, want debug: %q", deferred.Level, global.String())
	}
}

// The startup-transient DEBUG narration is withheld from a production INFO log,
// so a boot leaves no forward record at all while the undelivered diagnostic is
// still persisted.
func TestTheStartupTransientNarrationIsWithheldBelowDebug(t *testing.T) {
	// Arrange: a production-level (INFO) forwarding logger and a daemon that
	// never begins serving.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", notReadyFor: defaultForwardAttempts}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert.
	if strings.Contains(global.String(), "forward-deferred") {
		t.Fatalf("the DEBUG transient narration leaked into an INFO log: %q", global.String())
	}
	if strings.Contains(global.String(), "forward-failure") {
		t.Fatalf("a startup transient manufactured a failure WARN: %q", global.String())
	}
}

// AN UNDELIVERABLE DIAGNOSTIC IS NOT A DISCARDED ONE, even when the daemon never
// began serving: the record still lands in the global durable sink.
func TestAStartupTransientStillPersistsItsRecord(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", notReadyFor: defaultForwardAttempts}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert.
	var kept record
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "poll" {
			kept = got
		}
	}
	if kept.Message != "polling" {
		t.Fatalf("the undelivered record is not in the global sink: %q", global.String())
	}
	if kept.Context["forward_undelivered"] != true {
		t.Fatalf("the kept record does not say it was never delivered: %v", kept.Context)
	}
	if kept.WorkspaceDir != "/work/repo" {
		t.Fatalf("the kept record lost its workspace attribution: %+v", kept)
	}
}

// A daemon that WAS serving and then fails the forward is a genuine outage,
// stated once at WARN — the ready-then-unreachable case the transient path must
// not swallow.
func TestAServingDaemonThatBecomesUnreachableIsWarned(t *testing.T) {
	// Arrange: the daemon is live on every readiness probe, but the forward
	// itself fails throughout.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", err: errors.New("connection reset")}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act.
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert.
	var failure record
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "sidecar.logging.forward-failure" {
			failure = got
		}
	}
	if failure.Level != "warn" {
		t.Fatalf("a serving daemon that went unreachable was not warned: %q", global.String())
	}
	if got := len(forwarder.Records()); got != defaultForwardAttempts {
		t.Fatalf("forward attempts = %d, want the whole ladder against a serving daemon", got)
	}
}

// ---------------------------------------------------------------------------
// The startup catch-up window.
// ---------------------------------------------------------------------------

// catchupSubject builds a debug-threshold logger with an open catch-up window
// over the sidecar's six corpus-walk operations, so a subject can state one
// record and read what the window did to it.
func catchupSubject(t *testing.T) (*Logger, *bytes.Buffer) {
	t.Helper()
	l, _, file := sinks(t, true)
	l.BeginCatchup("launch", "record-spawn", "hold-spool", "tail-pickup", "boot-rewind", "lost-policy")
	return l, file
}

// Each of the six operations the boot walk restates wholesale is DEBUG while
// the window is open. One case per operation: the registration of each is its
// own edge, and a list that silently loses one is exactly the regression.
func TestCatchupWindowStatesEachCorpusWalkOperationAtDebug(t *testing.T) {
	for _, operation := range []string{"launch", "record-spawn", "hold-spool", "tail-pickup", "boot-rewind", "lost-policy"} {
		t.Run(operation, func(t *testing.T) {
			// Arrange.
			l, file := catchupSubject(t)

			// Act.
			l.With(Context{Operation: operation}).Log("one backlog item", nil)

			// Assert.
			got := decode(t, file.String())
			if got.Level != "debug" {
				t.Fatalf("%s during catch-up = level %q, want debug", operation, got.Level)
			}
		})
	}
}

// NOTHING IS SILENCED: the demoted record is still written in full.
func TestCatchupWindowStillWritesTheDemotedRecord(t *testing.T) {
	// Arrange.
	l, file := catchupSubject(t)

	// Act.
	l.With(Context{Operation: "boot-rewind", Path: "/corpus/a.jsonl"}).Log("rewound to the turn start", nil)

	// Assert.
	got := decode(t, file.String())
	if got.Message != "rewound to the turn start" || got.Context["path"] != "/corpus/a.jsonl" {
		t.Fatalf("the demoted record lost its detail: %+v", got)
	}
}

// An operation the window does not name is untouched: the leveling is a named
// list, never a blanket quieting of the boot.
func TestCatchupWindowLeavesAnUnregisteredOperationAtInfo(t *testing.T) {
	// Arrange.
	l, file := catchupSubject(t)

	// Act.
	l.With(Context{Operation: "start"}).Log("sidecar starting", nil)

	// Assert.
	if got := decode(t, file.String()).Level; got != "info" {
		t.Fatalf("unregistered operation = level %q, want info", got)
	}
}

// A WARNING RAISED DURING CATCH-UP IS STILL A WARNING. Only INFO is the boot
// walk restating itself; a conclusion the walk reaches is news at any hour.
func TestCatchupWindowKeepsAWarningAtWarn(t *testing.T) {
	// Arrange.
	l, file := catchupSubject(t)

	// Act.
	l.With(Context{Operation: "launch", Level: "warn"}).Log("a spawning call named no task", nil)

	// Assert.
	if got := decode(t, file.String()).Level; got != "warn" {
		t.Fatalf("warning during catch-up = level %q, want warn", got)
	}
}

// The window's end states the totals, one summary per operation, so the owner
// still sees "6,172 boot-rewind records" without reading 6,172 lines.
func TestEndCatchupStatesOneSummaryCarryingTheCount(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		items     int
	}{
		{name: "a single item", operation: "tail-pickup", items: 1},
		{name: "a corpus walk", operation: "boot-rewind", items: 2464},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			l, file := catchupSubject(t)
			for i := 0; i < test.items; i++ {
				l.With(Context{Operation: test.operation}).Log("one backlog item", nil)
			}
			file.Reset()

			// Act.
			l.EndCatchup()

			// Assert.
			got := decode(t, file.String())
			if got.Operation != "catchup-summary" || got.Level != "info" {
				t.Fatalf("summary = operation %q level %q, want catchup-summary at info", got.Operation, got.Level)
			}
			if got.Context["reason"] != test.operation {
				t.Fatalf("summary reason = %v, want %q", got.Context["reason"], test.operation)
			}
			if count, _ := got.Context["repeat_count"].(float64); int(count) != test.items {
				t.Fatalf("summary repeat_count = %v, want %d", got.Context["repeat_count"], test.items)
			}
		})
	}
}

// AN EMPTY BACKLOG STATES NOTHING: an operation that demoted nothing gets no
// summary, so a boot with no corpus is silent rather than six zero lines.
func TestEndCatchupStatesNothingForAnOperationThatDemotedNothing(t *testing.T) {
	// Arrange.
	l, file := catchupSubject(t)
	l.With(Context{Operation: "boot-rewind"}).Log("one backlog item", nil)
	file.Reset()

	// Act.
	l.EndCatchup()

	// Assert: exactly one summary, for the one operation that tallied.
	if lines := strings.Count(strings.TrimSpace(file.String()), "\n") + 1; lines != 1 {
		t.Fatalf("EndCatchup wrote %d line(s), want one summary: %q", lines, file.String())
	}
}

// STEADY STATE IS STATED PER ITEM. Once the window closes, the same operation
// is INFO per record exactly as before — the leveling is the boot, not a policy.
func TestAfterCatchupEndsTheSameOperationIsInfoAgain(t *testing.T) {
	// Arrange.
	l, file := catchupSubject(t)
	l.With(Context{Operation: "tail-pickup"}).Log("backlog", nil)
	l.EndCatchup()
	file.Reset()

	// Act.
	l.With(Context{Operation: "tail-pickup"}).Log("picked up 1 record(s)", nil)

	// Assert.
	if got := decode(t, file.String()).Level; got != "info" {
		t.Fatalf("post-catch-up record = level %q, want info", got)
	}
}

// Closing a window that was never opened is a no-op: a shutdown that races the
// first drained pass must not panic or invent a summary.
func TestEndCatchupOnAClosedWindowStatesNothing(t *testing.T) {
	// Arrange.
	l, _, file := sinks(t, true)

	// Act.
	l.EndCatchup()

	// Assert.
	if file.Len() != 0 {
		t.Fatalf("EndCatchup on a closed window wrote %q", file.String())
	}
}

// ---------------------------------------------------------------------------
// The bounded shutdown drain.
// ---------------------------------------------------------------------------

// A drain that cannot finish is ABANDONED AND STATED. This is the teardown that
// held a launchd stop past three minutes: the daemon is gone, the queue is
// deep, and the closing forward loop dials once per record forever.
func TestCloseWithinAbandonsAStuckDrainAndStatesWhatItWaitedOn(t *testing.T) {
	// Arrange: a forwarder that blocks inside Forward, and two queued records —
	// the first wedges the loop, the second is what is still pending.
	forwarder := &blockingForwarder{started: make(chan struct{}), release: make(chan struct{})}
	l, _, global := forwardingSinks(t, false, forwarder)
	scoped := Context{Operation: "tail-pickup", WorkspaceDir: "/w", WorkspaceID: "w1"}
	l.With(scoped).Log("first", nil)
	<-forwarder.started
	l.With(scoped).Log("second", nil)
	global.Reset()

	// Act.
	pending, drained := l.CloseWithin(20 * time.Millisecond)
	defer close(forwarder.release)

	// Assert.
	if drained {
		t.Fatal("CloseWithin reported a drained queue while the forward loop was wedged")
	}
	if pending != 1 {
		t.Fatalf("pending = %d, want the one record still queued", pending)
	}
	got := decode(t, global.String())
	if got.Operation != "shutdown-drain" || got.Level != "info" {
		t.Fatalf("abandonment record = operation %q level %q, want shutdown-drain at info", got.Operation, got.Level)
	}
	if !strings.Contains(got.Message, "1 record(s) still queued") {
		t.Fatalf("abandonment record does not name what it waited on: %q", got.Message)
	}
}

// The healthy teardown is unaffected: the queue drains, the bound never fires,
// and nothing is stated about it.
func TestCloseWithinDrainsAHealthyQueueSilently(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, _, global := forwardingSinks(t, false, forwarder)
	l.With(Context{Operation: "tail-pickup", WorkspaceDir: "/w", WorkspaceID: "w1"}).Log("first", nil)
	global.Reset()

	// Act.
	pending, drained := l.CloseWithin(DefaultShutdownDrain)

	// Assert.
	if !drained || pending != 0 {
		t.Fatalf("CloseWithin(healthy) = (%d, %t), want (0, true)", pending, drained)
	}
	if global.Len() != 0 {
		t.Fatalf("a healthy drain stated %q, want silence", global.String())
	}
}

func debugWindowLogger(t *testing.T, clock *clocktest.Fake) (*Logger, *bytes.Buffer) {
	t.Helper()
	sel, err := sharedlogging.SelectLevel("debug", "1000300", clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	file := &bytes.Buffer{}
	return newDurableOnly(io.Discard, file, sharedlogging.NewWindow(sel, clock.Now)), file
}

func windowRecords(t *testing.T, body string) []record {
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
	l, file := debugWindowLogger(t, clock)

	// Act.
	l.With(Context{Operation: "tail"}).LogVerbose("inside", nil)

	// Assert.
	records := windowRecords(t, file.String())
	if len(records) != 1 || records[0].Level != "debug" {
		t.Fatalf("records = %#v, want the one debug record", records)
	}
}

func TestLevelWindowRecordsItsEndAtInfo(t *testing.T) {
	// Arrange.
	clock := clocktest.NewFake(t, time.Unix(1000000, 0))
	l, file := debugWindowLogger(t, clock)
	clock.Advance(300 * time.Second)

	// Act.
	l.With(Context{Operation: "tail"}).LogVerbose("after", nil)

	// Assert.
	records := windowRecords(t, file.String())
	if len(records) != 1 {
		t.Fatalf("records = %#v, want only the revert", records)
	}
	got := records[0]
	if got.Level != "info" || got.Operation != "sidecar.logging.level-window" || got.Context["outcome"] != "window_ended" {
		t.Fatalf("revert record = %#v", got)
	}
}

func TestNoteLevelSelectionRecordsAnExpiredLeftoverAtInfo(t *testing.T) {
	// Arrange.
	file := &bytes.Buffer{}
	bound := NewDurableOnly(io.Discard, file).With(Context{Component: "sidecar"})
	sel, err := sharedlogging.SelectLevel("debug", "999999", time.Unix(1000000, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	bound.NoteLevelSelection(sel)

	// Assert.
	records := windowRecords(t, file.String())
	if len(records) != 1 || records[0].Level != "info" || records[0].Context["outcome"] != "expired" {
		t.Fatalf("records = %#v, want one info expired note", records)
	}
}

func TestNoteLevelSelectionIsSilentForTheDefault(t *testing.T) {
	// Arrange.
	file := &bytes.Buffer{}
	bound := NewDurableOnly(io.Discard, file).With(Context{Component: "sidecar"})
	sel, err := sharedlogging.SelectLevel("info", "", time.Unix(1000000, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	bound.NoteLevelSelection(sel)

	// Assert.
	if file.Len() != 0 {
		t.Fatalf("default selection wrote %q", file.String())
	}
}

func TestLevelWindowRaisesEveryBoundCopy(t *testing.T) {
	// Arrange: an info logger and a bound copy taken before the window opens.
	l, _, file := sinks(t, false)
	bound := l.With(Context{Operation: "cycle"})

	// Act.
	if _, err := bound.LevelWindow().Open(sharedlogging.LevelDebug, time.Minute); err != nil {
		t.Fatalf("Open: %v", err)
	}
	l.With(Context{Operation: "other"}).LogVerbose("chatter", nil)

	// Assert.
	if file.Len() == 0 {
		t.Fatal("a debug record was dropped while the shared window held debug")
	}
}

// forwardedNote is a helper's message, made here so its records are keyed by
// this function rather than by the test that logs it.
func forwardedNote() logsite.Message { return logsite.Msg("a forwarded note about {subject}") }

func TestEveryRecordNamesItsSiteAndTemplate(t *testing.T) {
	const testFunction = "zettel/shim-claude-sidecar/internal/logging.TestEveryRecordNamesItsSiteAndTemplate"
	tests := []struct {
		name         string
		log          func(b *Bound)
		wantFunction string
		wantTemplate string
		wantMessage  string
	}{
		{
			name:         "Log is keyed by its caller and renders its values",
			log:          func(b *Bound) { b.Log("read {count} records", Values{"count": 3}) },
			wantFunction: testFunction, wantTemplate: "read {count} records", wantMessage: "read 3 records",
		},
		{
			name:         "LogVerbose is keyed by its caller",
			log:          func(b *Bound) { b.LogVerbose("traced {step}", Values{"step": "open"}) },
			wantFunction: testFunction, wantTemplate: "traced {step}", wantMessage: "traced open",
		},
		{
			name:         "a placeholder takes a bound context key",
			log:          func(b *Bound) { b.With(Context{Path: "/tmp/a.jsonl"}).Log("reading {path}", nil) },
			wantFunction: testFunction, wantTemplate: "reading {path}", wantMessage: "reading /tmp/a.jsonl",
		},
		{
			name:         "a doubled brace renders as one literal brace",
			log:          func(b *Bound) { b.Log("a {{literal}} brace", nil) },
			wantFunction: testFunction, wantTemplate: "a {{literal}} brace", wantMessage: "a {literal} brace",
		},
		{
			name:         "a forwarded message is keyed by the function that made it",
			log:          func(b *Bound) { b.LogMessage(forwardedNote(), Values{"subject": "x"}) },
			wantFunction: "zettel/shim-claude-sidecar/internal/logging.forwardedNote", wantTemplate: "a forwarded note about {subject}", wantMessage: "a forwarded note about x",
		},
		{
			name:         "a forwarded verbose message is keyed by the function that made it",
			log:          func(b *Bound) { b.LogVerboseMessage(forwardedNote(), Values{"subject": "y"}) },
			wantFunction: "zettel/shim-claude-sidecar/internal/logging.forwardedNote", wantTemplate: "a forwarded note about {subject}", wantMessage: "a forwarded note about y",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			l, _, file := sinks(t, true)

			// Act
			tt.log(l.With(Context{Operation: "test"}))

			// Assert
			got := decode(t, strings.TrimSpace(file.String()))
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
	l, _, file := sinks(t, false)

	// Act
	l.With(Context{Operation: "test", Path: "/typed"}).Log("moved {path} after {elapsed}", Values{"path": "/named", "elapsed": "2s"})

	// Assert
	got := decode(t, strings.TrimSpace(file.String()))
	if got.Context["elapsed"] != "2s" || got.Context["path"] != "/named" || got.Message != "moved /named after 2s" {
		t.Fatalf("record = %#v, want each value in context, a value replacing the bound key", got)
	}
}

func TestSiteAndTemplateFollowTheMessage(t *testing.T) {
	key := func(template string) string {
		return logsite.Key(Runtime, "zettel/shim-claude-sidecar/internal/logging.TestSiteAndTemplateFollowTheMessage", template)
	}
	tests := []struct {
		name string
		log  func(b *Bound)
		want string
	}{
		{name: "a message that is its template states it once", log: func(b *Bound) { b.Log("said", nil) },
			want: fmt.Sprintf(`"message":"said","site":%q,"context"`, key("said"))},
		{name: "a rendered message keeps its template", log: func(b *Bound) { b.Log("said {what}", Values{"what": "x"}) },
			want: fmt.Sprintf(`"message":"said x","site":%q,"template":"said {what}","context"`, key("said {what}"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			l, _, file := sinks(t, false)

			// Act
			tt.log(l.With(Context{Operation: "test"}))

			// Assert
			if !strings.Contains(file.String(), tt.want) {
				t.Fatalf("record = %s, want %s", file.String(), tt.want)
			}
		})
	}
}

func TestAnUnrenderableRecordPanics(t *testing.T) {
	tests := []struct {
		name string
		log  func(b *Bound)
	}{
		{name: "a placeholder no value fills", log: func(b *Bound) { b.Log("lost {gone}", Values{"here": 1}) }},
		{name: "a template whose braces do not parse", log: func(b *Bound) { b.Log("unclosed {", nil) }},
		{name: "a forwarded message no Msg made", log: func(b *Bound) { b.LogMessage(logsite.Message{}, nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			l, _, file := sinks(t, false)
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("the record was written instead of panicking")
				}
				if file.Len() != 0 {
					t.Errorf("file got %q, want nothing", file.String())
				}
			}()

			// Act
			tt.log(l.With(Context{Operation: "test"}))
		})
	}
}

func TestAForwardedRecordCarriesItsSiteAndTemplate(t *testing.T) {
	// Arrange
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, _, _ := forwardingSinks(t, false, forwarder)

	// Act
	l.With(Context{
		Operation: "watch", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("watching {count} files", Values{"count": 2})
	l.Close()

	// Assert
	records := forwarder.Records()
	if len(records) != 1 {
		t.Fatalf("forwarded records = %d, want 1", len(records))
	}
	const template = "watching {count} files"
	want := logsite.Key(Runtime, "zettel/shim-claude-sidecar/internal/logging.TestAForwardedRecordCarriesItsSiteAndTemplate", template)
	if got := records[0]; got.Site != want || got.Template != template || got.Message != "watching 2 files" {
		t.Fatalf("forwarded record = %+v, want site %q, template %q", got, want, template)
	}
}

func TestAnUndeliveredRecordKeepsItsSiteAndTemplate(t *testing.T) {
	// Arrange
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", err: errors.New("connection refused")}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling {count} files", Values{"count": 1})
	l.Close()

	// Assert
	const template = "polling {count} files"
	want := logsite.Key(Runtime, "zettel/shim-claude-sidecar/internal/logging.TestAnUndeliveredRecordKeepsItsSiteAndTemplate", template)
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "poll" {
			if got.Site != want || got.Template != template {
				t.Fatalf("kept record = %+v, want site %q, template %q", got, want, template)
			}
			return
		}
	}
	t.Fatalf("the undelivered record is not in the global sink: %q", global.String())
}

func TestTheForwardFailureRecordNamesItsSite(t *testing.T) {
	// Arrange
	forwarder := &recordingForwarder{address: "127.0.0.1:8123", err: errors.New("connection refused")}
	l, _, global := forwardingSinks(t, false, forwarder)

	// Act
	l.With(Context{
		Operation: "poll", WorkspaceDir: "/work/repo", WorkspaceID: "deadbeef",
		ClaudeSessionID: "session-1",
	}).Log("polling", nil)
	l.Close()

	// Assert
	const template = "a file-scoped diagnostic could not be forwarded to the daemon; it was retried and then written to the global sink"
	want := logsite.Key(Runtime, "zettel/shim-claude-sidecar/internal/logging.(*Logger).reportForwardFailure", template)
	for _, line := range strings.Split(strings.TrimSpace(global.String()), "\n") {
		if got := decode(t, line); got.Operation == "sidecar.logging.forward-failure" {
			if got.Site != want || got.Template != template {
				t.Fatalf("failure record = %+v, want site %q, template %q", got, want, template)
			}
			return
		}
	}
	t.Fatalf("no forward-failure record in the global sink: %q", global.String())
}

func TestTheSinkFailureRecordNamesItsSite(t *testing.T) {
	// Arrange
	stderr := &bytes.Buffer{}
	l := NewAtLevel(stderr, failingWriter{}, sharedlogging.LevelInfo)

	// Act
	func() {
		defer func() { _ = recover() }()
		l.With(Context{Operation: "test"}).Log("lost", nil)
	}()

	// Assert
	const template = "persistent log sink write failed"
	want := logsite.Key(Runtime, "zettel/shim-claude-sidecar/internal/logging.(*Logger).reportSinkFailure", template)
	if got := decode(t, strings.TrimSpace(stderr.String())); got.Site != want || got.Template != template {
		t.Fatalf("emergency record = %+v, want site %q, template %q", got, want, template)
	}
}

func TestTheLevelWindowsRecordsAreKeyedWhereTheirNotesAreWritten(t *testing.T) {
	// Arrange
	l, _, file := sinks(t, false)
	sel, err := sharedlogging.SelectLevel("debug", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Act
	l.With(Context{}).NoteLevelSelection(sel)

	// Assert
	template := "log level {requested_level} ignored without {until_environment}; starting at info"
	want := logsite.Key(Runtime, "zettel/logging.Selection.Note", template)
	if got := decode(t, strings.TrimSpace(file.String())); got.Site != want || got.Template != template {
		t.Fatalf("record = %+v, want site %q, template %q", got, want, template)
	}
}

// driven puts L on a clock the test advances.
func driven(t *testing.T, l *Logger) *clocktest.Fake {
	clock := clocktest.NewFake(t, time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))
	l.now, l.scheduler = clock.Now, clock
	return clock
}

func TestRepeatsInTheGlobalFileAreOneCountRecord(t *testing.T) {
	// Arrange.
	l, stderr, file := sinks(t, false)
	clock := driven(t, l)
	log := l.With(Context{Operation: "rescan", RequestID: "r1"}).Measuring("took_ms").With(Context{Path: "/p"})
	say := func(took int) { log.Log("walked {path} in {took_ms} ms", Values{"took_ms": took}) }

	// Act.
	say(50)
	say(9)
	say(3)
	inside := len(windowRecords(t, file.String()))
	clock.Advance(repeats.Window)

	// Assert.
	records := windowRecords(t, file.String())
	if inside != 1 || len(records) != 2 {
		t.Fatalf("records = %d inside the window and %d after it, want 1 and 2", inside, len(records))
	}
	first, count := records[0], records[1]
	if count.Message != "walked /p in 3..9 ms" || count.Context["repeats"] != 2.0 || count.Context["path"] != "/p" {
		t.Errorf("count = %+v, want both repeats and their range", count)
	}
	if want := map[string]any{"least": 3.0, "greatest": 9.0}; !reflect.DeepEqual(count.Context["took_ms"], want) {
		t.Errorf("took_ms = %v, want %v", count.Context["took_ms"], want)
	}
	if count.Timestamp != sharedlogging.Timestamp(clock.Now()) {
		t.Errorf("timestamp = %s, want the window's end", count.Timestamp)
	}
	count.Timestamp, count.Message, count.Context = first.Timestamp, first.Message, first.Context
	if !reflect.DeepEqual(count, first) {
		t.Errorf("count = %+v, want the repeated record's identity %+v", count, first)
	}
	if stderr.String() != file.String() {
		t.Errorf("a mirroring logger's terminal = %q, want what the file holds", stderr.String())
	}
}

func TestOnlyInfoRecordsAreFoldedAndNoEmergency(t *testing.T) {
	// Arrange.
	l, stderr, file := sinks(t, true)
	clock := driven(t, l)

	// Act.
	for range 2 {
		l.With(Context{Operation: "op"}).LogVerbose("said", nil)
		l.With(Context{Operation: "op", Level: "warn"}).Log("said", nil)
		l.With(Context{Operation: "op", Level: "error"}).Log("said", nil)
		l.With(Context{Operation: "op", SinkEmergency: true}).Log("said", nil)
	}

	// Assert.
	if got := len(windowRecords(t, file.String())); got != 6 {
		t.Errorf("file records = %d, want 6", got)
	}
	if got := len(windowRecords(t, stderr.String())); got != 8 || len(clock.Armed()) != 0 {
		t.Errorf("terminal records = %d with %d windows open, want 8 and none", got, len(clock.Armed()))
	}
}

func TestForwardedRepeatsAreOneForwardedCount(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, _, global := forwardingSinks(t, true, forwarder)
	clock := driven(t, l)
	say := func(workspace string) {
		l.With(Context{Operation: "tail", WorkspaceDir: "/" + workspace, WorkspaceID: workspace, ClaudeSessionID: "c1"}).
			Log("read {n} lines", Values{"n": 1})
	}

	// Act: two workspaces say the same, the first three times.
	for _, workspace := range []string{"w1", "w2", "w1", "w1"} {
		say(workspace)
	}
	clock.Advance(repeats.Window)
	l.Close()

	// Assert.
	records := forwarder.Records()
	if len(records) != 3 {
		t.Fatalf("forwarded = %d, want one of each workspace and the first's count", len(records))
	}
	first, count := records[0], records[2]
	if count.Context["repeats"] != 2 || count.Context["n"] != 1 || count.Context["pid"] != 4242 || count.Context["claude_session_id"] != "c1" {
		t.Errorf("count's context = %v, want the record's, and its repeats", count.Context)
	}
	if count.Timestamp != sharedlogging.Timestamp(clock.Now()) {
		t.Errorf("timestamp = %s, want the window's end", count.Timestamp)
	}
	count.Timestamp, count.Context = first.Timestamp, first.Context
	if !reflect.DeepEqual(count, first) {
		t.Errorf("count = %+v, want the repeated record's identity %+v", count, first)
	}
	if global.Len() != 0 {
		t.Errorf("global = %q, want nothing", global.String())
	}
}

func TestTheClosingQueueDrainsTheForwardedCounts(t *testing.T) {
	// Arrange.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, _, _ := forwardingSinks(t, false, forwarder)
	clock := driven(t, l)
	log := l.With(Context{Operation: "tail", WorkspaceDir: "/w", WorkspaceID: "w1"})
	log.Log("said", nil)
	log.Log("said", nil)

	// Act.
	_, drained := l.CloseWithin(DefaultShutdownDrain)

	// Assert.
	records := forwarder.Records()
	if !drained || len(records) != 2 || records[1].Context["repeats"] != 1 {
		t.Errorf("drained = %v, forwarded = %v; want the record and its count", drained, records)
	}
	if len(clock.Armed()) != 0 {
		t.Errorf("%d windows still open", len(clock.Armed()))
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
			// Arrange.
			path := filepath.Join(t.TempDir(), "sidecar.log")
			file, err := sharedlogging.OpenRotating(path, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			terminal := &bytes.Buffer{}
			l := NewDurableOnly(terminal, file)
			clock := driven(t, l)
			l.With(Context{Operation: "op"}).Log("said", nil)
			l.With(Context{Operation: "op"}).Log("said", nil)

			// Act.
			if err := tt.letGo(file); err != nil {
				t.Fatal(err)
			}

			// Assert.
			body, err := os.ReadFile(path + tt.in)
			if err != nil {
				t.Fatal(err)
			}
			records := windowRecords(t, string(body))
			if len(records) != 2 || records[1].Context["repeats"] != 1.0 {
				t.Errorf("records = %v, want the record and its count", records)
			}
			if len(clock.Armed()) != 0 || terminal.Len() != 0 {
				t.Errorf("%d windows open, terminal %q; want nothing left", len(clock.Armed()), terminal.String())
			}
		})
	}
}

// fillingFile refuses every write once it is full.
type fillingFile struct {
	bytes.Buffer
	full bool
}

func (f *fillingFile) Write(p []byte) (int, error) {
	if f.full {
		return 0, errors.New("disk full")
	}
	return f.Buffer.Write(p)
}

func TestARefusedCountPoisonsTheSinkAsARecordDoes(t *testing.T) {
	tests := []struct {
		name     string
		full     bool
		poisoned error
		want     string
		terminal int
	}{
		{"the file refuses it", true, nil, "persistent sink failed: disk full", 2},
		{"the file refused a record before it", false, errors.New("gone"), "previously failed: gone", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			file, terminal := &fillingFile{}, &bytes.Buffer{}
			l := NewDurableOnly(terminal, file)
			clock := driven(t, l)
			l.With(Context{Operation: "op"}).Log("said", nil)
			l.With(Context{Operation: "op"}).Log("said", nil)
			file.full, l.poisoned = tt.full, tt.poisoned

			// Act.
			got := func() (got any) {
				defer func() { got = recover() }()
				clock.Advance(repeats.Window)
				return nil
			}()

			// Assert.
			if !strings.Contains(fmt.Sprint(got), tt.want) {
				t.Errorf("panic = %v, want %q", got, tt.want)
			}
			said := windowRecords(t, terminal.String())
			if len(said) != tt.terminal {
				t.Fatalf("terminal = %v, want %d records", said, tt.terminal)
			}
			if said[0].Message != "said" || said[0].Context["repeats"] != 1.0 {
				t.Errorf("terminal begins with %+v, want the count", said[0])
			}
			if tt.terminal == 2 && (said[1].Operation != "sidecar.logging.sink-failure" || said[1].Context["target_operation"] != "op") {
				t.Errorf("emergency = %+v, want the sink's failure, naming the count's operation", said[1])
			}
		})
	}
}

// refusingWriter refuses every write with its cause.
type refusingWriter struct{ cause error }

func (w refusingWriter) Write([]byte) (int, error) { return 0, w.cause }

// panicOf runs ACT and answers what it panicked with, "" for nothing.
func panicOf(act func()) (got string) {
	defer func() {
		if r := recover(); r != nil {
			got = fmt.Sprint(r)
		}
	}()
	act()
	return ""
}

// openCounts has L hold a repeat of each of OPERATIONS.
func openCounts(l *Logger, operations ...string) {
	for range 2 {
		for _, operation := range operations {
			l.With(Context{Operation: operation}).Log("said", nil)
		}
	}
}

func TestAPoisonedSinkLeavesNoCountUnsaid(t *testing.T) {
	tests := []struct {
		name string
		act  func(l *Logger, clock *clocktest.Fake)
		// target is the operation of the refused record.
		target string
	}{
		{"a refused count", func(_ *Logger, clock *clocktest.Fake) { clock.Advance(repeats.Window) }, "one"},
		{"a refused record", func(l *Logger, _ *clocktest.Fake) { l.With(Context{Operation: "new"}).Log("said", nil) }, "new"},
		{"a refused record of the forwarder's", func(l *Logger, clock *clocktest.Fake) {
			l.writeGlobal(record{Operation: "sidecar.logging.forward-failure"}, clock.Now(), "tail")
		}, "tail"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			file, terminal := &fillingFile{}, &bytes.Buffer{}
			l := NewDurableOnly(terminal, file)
			clock := driven(t, l)
			openCounts(l, "one", "two", "three")
			file.full = true

			// Act.
			got := panicOf(func() { tt.act(l, clock) })

			// Assert.
			if !strings.Contains(got, "persistent sink failed: disk full") {
				t.Errorf("panic = %q, want the refusal", got)
			}
			said := windowRecords(t, terminal.String())
			if len(said) != 4 {
				t.Fatalf("terminal = %v, want three counts and the sink's failure", said)
			}
			for i, operation := range []string{"one", "two", "three"} {
				if said[i].Operation != operation || said[i].Context["repeats"] != 1.0 {
					t.Errorf("terminal[%d] = %+v, want the count of %s", i, said[i], operation)
				}
			}
			if said[3].Operation != "sidecar.logging.sink-failure" || said[3].Context["target_operation"] != tt.target {
				t.Errorf("terminal ends with %+v, want the sink's failure naming %s", said[3], tt.target)
			}
			if len(clock.Armed()) != 0 {
				t.Errorf("%d timers are set for counts already said", len(clock.Armed()))
			}
			for _, operation := range []string{"one", tt.target} {
				if got := panicOf(func() { l.With(Context{Operation: operation}).Log("said", nil) }); !strings.Contains(got, "previously failed: disk full") {
					t.Errorf("panic = %q for a later record of %s, want the poison", got, operation)
				}
			}
		})
	}
}

func TestAPoisonedSinkLeavesNoForwardedCountUnsaid(t *testing.T) {
	// Arrange: a file-scoped record repeats, and the global file fills.
	forwarder := &recordingForwarder{address: "127.0.0.1:8123"}
	l, terminal, _ := forwardingSinks(t, false, forwarder)
	clock := driven(t, l)
	log := l.With(Context{Operation: "tail", WorkspaceDir: "/w", WorkspaceID: "w1"})
	log.Log("said", nil)
	log.Log("said", nil)
	l.file = refusingWriter{errors.New("disk full")}

	// Act.
	got := panicOf(func() { l.With(Context{Operation: "new"}).Log("said", nil) })
	pending := len(clock.Armed())
	log.Log("said", nil)
	l.Close()

	// Assert: the count is said, and the queue, which has not failed, goes on.
	if !strings.Contains(got, "disk full") || pending != 0 {
		t.Errorf("panic = %q with %d timers set, want the refusal and none", got, pending)
	}
	said := windowRecords(t, terminal.String())
	if len(said) != 2 || said[0].Operation != "tail" || said[0].Context["repeats"] != 1.0 {
		t.Errorf("terminal = %v, want the forwarded record's count, then the sink's failure", said)
	}
	if records := forwarder.Records(); len(records) != 2 {
		t.Errorf("forwarded = %v, want the first record and the one after the failure", records)
	}
}

func TestCountsNeitherSinkTakesAreInThePanic(t *testing.T) {
	// Arrange.
	file := &fillingFile{}
	l := NewDurableOnly(refusingWriter{errors.New("terminal gone")}, file)
	driven(t, l)
	openCounts(l, "one", "two")
	file.full = true

	// Act.
	got := panicOf(func() { l.With(Context{Operation: "new"}).Log("said", nil) })

	// Assert.
	for _, want := range []string{"disk full", "terminal gone", `"operation":"one"`, `"operation":"two"`} {
		if !strings.Contains(got, want) {
			t.Errorf("panic = %s, want it to say %s", got, want)
		}
	}
}

func TestACountRefusedOnTheTerminalTooIsInThePanic(t *testing.T) {
	// Arrange.
	file := &fillingFile{}
	l := NewDurableOnly(refusingWriter{errors.New("terminal gone")}, file)
	clock := driven(t, l)
	l.With(Context{Operation: "op"}).Log("said", nil)
	l.With(Context{Operation: "op"}).Log("said", nil)
	file.full = true

	// Act.
	got := func() (got string) {
		defer func() { got = fmt.Sprint(recover()) }()
		clock.Advance(repeats.Window)
		return ""
	}()

	// Assert.
	if !strings.Contains(got, "terminal gone") || !strings.Contains(got, `"repeats":1`) {
		t.Errorf("panic = %s, want the second refusal and the count", got)
	}
}

// heldFile is a file whose rolls and closes the test makes.
type heldFile struct {
	bytes.Buffer
	release func(io.Writer) error
}

func (f *heldFile) BeforeRelease(write func(io.Writer) error) { f.release = write }

func (f *heldFile) WriteHeld(record func() []byte) (int, error) { return f.Write(record()) }

func TestCountsRefusedAsTheFileIsLetGoOfAreOnTheTerminal(t *testing.T) {
	// Arrange.
	file, terminal := &heldFile{}, &bytes.Buffer{}
	l := NewDurableOnly(terminal, file)
	clock := driven(t, l)
	for _, operation := range []string{"one", "two", "one", "two"} {
		l.With(Context{Operation: operation}).Log("said", nil)
	}

	// Act.
	err := file.release(refusingWriter{errors.New("disk full")})

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "2 counts") || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("release = %v, want the refusal of both", err)
	}
	said := windowRecords(t, terminal.String())
	if len(said) != 2 || said[0].Operation != "one" || said[1].Operation != "two" || said[1].Context["repeats"] != 1.0 {
		t.Errorf("terminal = %v, want both counts", said)
	}
	if len(clock.Armed()) != 0 {
		t.Errorf("%d timers are set for counts already said", len(clock.Armed()))
	}
}

func TestMeasuringOnANilLoggerPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Measuring on a nil logger did not panic")
		}
	}()
	(*Bound)(nil).Measuring("n")
}

// fullLog is a rotating log at its cap under a logger whose window on "said" is
// open.
func fullLog(t *testing.T, terminal io.Writer) (*sharedlogging.RotatingFile, *Logger, *clocktest.Fake) {
	t.Helper()
	file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "sidecar.log"), rolltest.Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	l := NewDurableOnly(terminal, file)
	clock := driven(t, l)
	l.With(Context{Operation: "op"}).Log("said", nil)
	l.With(Context{Operation: "op"}).Log("said", nil)
	rolltest.Fill(t, file, file.Size())
	return file, l, clock
}

func TestWhatCameOfARollIsRecordedAfterTheWriteThatNeededIt(t *testing.T) {
	stops := []struct {
		name string
		stop func(t *testing.T, path string)
		want rolltest.Record
	}{
		{"a failure", func(t *testing.T, path string) { rolltest.Block(t, path) },
			rolltest.Record{Operation: "sidecar.log.roll_failed", Level: "error"}},
		{"a roll left to another process", func(t *testing.T, path string) { rolltest.Occupy(t, path) },
			rolltest.Record{Operation: "sidecar.log.roll_elsewhere", Level: "info"}},
		{"a roll another process made", func(t *testing.T, path string) { rolltest.RolledByAnother(t, path) },
			rolltest.Record{Operation: "sidecar.log.roll_elsewhere", Level: "info", Joined: true}},
	}
	writes := []struct {
		name string
		act  func(t *testing.T, file *sharedlogging.RotatingFile, l *Logger, clock *clocktest.Fake)
	}{
		{"a record", func(_ *testing.T, _ *sharedlogging.RotatingFile, l *Logger, _ *clocktest.Fake) {
			l.With(Context{Operation: "other", RequestID: "r1"}).Log("said", nil)
		}},
		{"a count", func(_ *testing.T, _ *sharedlogging.RotatingFile, _ *Logger, clock *clocktest.Fake) {
			clock.Advance(repeats.Window)
		}},
		{"an expiry", func(t *testing.T, file *sharedlogging.RotatingFile, l *Logger, _ *clocktest.Fake) {
			// The file held ages, which another process may have renamed.
			held, err := file.File().Stat()
			if err != nil {
				t.Fatal(err)
			}
			result, err := file.Expire(held.ModTime().Add(sharedlogging.DefaultRetention + time.Hour))
			if err != nil || result.RolledCurrent {
				t.Fatalf("Expire = %+v, %v; want no roll of the log's own", result, err)
			}
			l.With(Context{Operation: "op"}).RecordRolls()
		}},
	}
	for _, stop := range stops {
		for _, write := range writes {
			t.Run(stop.name+", at "+write.name, func(t *testing.T) {
				// Arrange.
				var terminal bytes.Buffer
				file, l, clock := fullLog(t, &terminal)
				before, err := file.File().Stat()
				if err != nil {
					t.Fatal(err)
				}
				stop.stop(t, file.Path())

				// Act: a record the sink refused would panic.
				write.act(t, file, l, clock)

				// Assert.
				body, err := os.ReadFile(file.Path())
				if err != nil {
					t.Fatal(err)
				}
				records := decodeRaw(t, string(body))
				want := stop.want
				want.Log, want.Cap = file.Path(), rolltest.Cap
				if rec := rolltest.Require(t, records, want); rec["request_id"] != nil {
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

// refusingDaemon refuses every record once opened is closed.
type refusingDaemon struct{ opened <-chan struct{} }

func (refusingDaemon) Ready() (string, bool) { return "127.0.0.1:8123", true }

func (d refusingDaemon) Forward(ForwardRecord) (string, error) {
	<-d.opened
	return "127.0.0.1:8123", errors.New("daemon down")
}

// TestARollNeededByAnUndeliveredRecordIsRecorded has the daemon refuse a record,
// so that the forwarding loop writes the sidecar's own log, whose roll fails.
func TestARollNeededByAnUndeliveredRecordIsRecorded(t *testing.T) {
	for _, draining := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused in the shutdown drain %v", draining), func(t *testing.T) {
			// Arrange.
			file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "sidecar.log"), rolltest.Cap, 2)
			if err != nil {
				t.Fatal(err)
			}
			rolltest.Fill(t, file, 0)
			rolltest.Block(t, file.Path())
			var terminal bytes.Buffer
			opened := make(chan struct{})
			l := NewForwardingDurableOnlyAtLevel(&terminal, file, sharedlogging.LevelInfo, refusingDaemon{opened})
			l.forwardWait = func(time.Duration) bool { return true }

			// Act.
			l.With(Context{Operation: "tail", WorkspaceDir: "/w", WorkspaceID: "w1"}).Log("said", nil)
			if draining {
				done := l.beginClose()
				close(opened)
				<-done
			} else {
				close(opened)
				l.Close()
			}
			closed := file.Close()

			// Assert: the close owes nothing, so the loop recorded the roll itself.
			if closed != nil || terminal.Len() != 0 {
				t.Errorf("close = %v, terminal = %q; want nothing left to say", closed, terminal.String())
			}
			body, err := os.ReadFile(file.Path())
			if err != nil {
				t.Fatal(err)
			}
			records := decodeRaw(t, string(body))
			rolltest.Require(t, records, rolltest.Record{Operation: "sidecar.log.roll_failed", Level: "error", Log: file.Path(), Cap: rolltest.Cap})
			undelivered := 0
			for _, r := range records {
				if r["operation"] == "tail" && r["context"].(map[string]any)["forward_undelivered"] == true {
					undelivered++
				}
			}
			if undelivered != 1 {
				t.Errorf("the undelivered record is in the log %d times, want once", undelivered)
			}
		})
	}
}

func TestALogThatFailsRightAfterItsRollSaysBoth(t *testing.T) {
	// Arrange: a descriptor that fails the roll and then the append.
	var terminal bytes.Buffer
	file, l, _ := fullLog(t, &terminal)
	if err := file.File().Close(); err != nil {
		t.Fatal(err)
	}

	// Act.
	got := func() (got any) {
		defer func() { got = recover() }()
		l.With(Context{Operation: "other"}).Log("said", nil)
		return nil
	}()

	// Assert.
	for where, text := range map[string]string{"panic": fmt.Sprint(got), "terminal": terminal.String()} {
		if !strings.Contains(text, "file already closed") || !strings.Contains(text, "stopped at "+sharedlogging.StepOpen) {
			t.Errorf("%s = %q, want the refused append and the failed roll", where, text)
		}
	}
}
