package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"zettel/shim-store/internal/testclose"

	sharedlogging "zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
	"zettel/logging/pprofsurface"
	"zettel/logging/rolltest"
	"zettel/logging/zettelhome"
	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/logging"
	"zettel/shim-store/internal/server"
)

func TestMain(m *testing.M) {
	// Nothing in this process reaches a vendor, and the suite states so rather
	// than relying on that remaining true.
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	// Every database a test here opens is thrown away with it: no forced
	// flushes (db.UnsyncedFromEnv).
	if err := os.Setenv(db.EnvTestUnsyncedWrites, "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// storeRecords decodes the canonical JSONL a logger wrote.
func storeRecords(t *testing.T, sink *bytes.Buffer) []storeLogRecord {
	t.Helper()
	return decodeStoreRecords(t, sink)
}

func hasOperation(records []storeLogRecord, operation string) bool {
	for _, rec := range records {
		if rec.Operation == operation {
			return true
		}
	}
	return false
}

func TestParseOptions(t *testing.T) {
	// The defaults every case starts from: a home of its own, and nothing else
	// in the environment.
	defaults := options{
		socket:      "/z/sock/store.sock",
		readSocket:  "/z/sock/store-read.sock",
		db:          "/z/store/events.db",
		log:         "/z/log/shim-store.log",
		watchBuffer: 8192,
	}
	with := func(change func(*options)) options {
		opts := defaults
		change(&opts)
		return opts
	}
	tests := []struct {
		name string
		args []string
		env  map[string]string
		want options
	}{
		{name: "an empty command line takes the home's paths and the documented buffer", want: defaults},
		{
			name: "the environment names the socket when no flag does, and the read socket lies beside it",
			env:  map[string]string{server.EnvSocket: "/private/store.sock"},
			want: with(func(o *options) { o.socket, o.readSocket = "/private/store.sock", "/private/store-read.sock" }),
		},
		{
			name: "an explicit socket flag beats the environment",
			args: []string{"--socket", "/flag/store.sock"},
			env:  map[string]string{server.EnvSocket: "/private/store.sock"},
			want: with(func(o *options) { o.socket, o.readSocket = "/flag/store.sock", "/flag/store-read.sock" }),
		},
		{
			name: "an explicit read socket is taken as it is",
			args: []string{"--socket", "/flag/store.sock", "--read-socket", "/elsewhere/read.sock"},
			want: with(func(o *options) { o.socket, o.readSocket = "/flag/store.sock", "/elsewhere/read.sock" }),
		},
		{
			name: "the environment names the profiling surface when no flag does",
			env:  map[string]string{pprofEnvAddr: "127.0.0.1:6061"},
			want: with(func(o *options) { o.pprof = "127.0.0.1:6061" }),
		},
		{
			name: "every other flag reaches its own option",
			args: []string{"--db", "/d/e.db", "--log", "/l/s.log", "--pprof", "/p.sock", "--metrics-root", "/m", "--watch-buffer", "4", "--holder", "/h.sock"},
			env:  map[string]string{pprofEnvAddr: "127.0.0.1:6061"},
			want: with(func(o *options) {
				o.db, o.log, o.pprof, o.metricsRoot, o.watchBuffer, o.holder = "/d/e.db", "/l/s.log", "/p.sock", "/m", 4, "/h.sock"
			}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			getenv := func(name string) string {
				if name == zettelhome.Env {
					return "/z"
				}
				return tt.env[name]
			}

			// Act.
			got, err := parseOptions(tt.args, getenv)

			// Assert.
			if err != nil {
				t.Fatalf("parseOptions: %v", err)
			}
			if got != tt.want {
				t.Fatalf("parseOptions = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseOptionsRefusesAHomeThatIsNoAbsolutePathAsABootstrapFailure(t *testing.T) {
	// Arrange.
	getenv := func(name string) string {
		if name == zettelhome.Env {
			return "relative"
		}
		return ""
	}

	// Act.
	_, err := parseOptions(nil, getenv)

	// Assert: main reports a bootstrap error itself, as no logger exists yet.
	if !isBootstrapError(err) {
		t.Fatalf("parseOptions error = %v, want a bootstrap error", err)
	}
}

func TestParseOptionsReturnsACommandLineTheFlagSetRefuses(t *testing.T) {
	tests := []struct {
		name string
		args []string
		help bool
	}{
		{name: "an unknown flag", args: []string{"--no-such-flag"}},
		{name: "a watch buffer that is no number", args: []string{"--watch-buffer", "many"}},
		{name: "a request for help", args: []string{"-h"}, help: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			getenv := func(name string) string { return map[string]string{zettelhome.Env: "/z"}[name] }

			// Act.
			_, err := parseOptions(tt.args, getenv)

			// Assert: main exits 0 for help and 2 for the rest, and none of
			// them is reported as a failed bootstrap.
			if err == nil || isBootstrapError(err) || errors.Is(err, flag.ErrHelp) != tt.help {
				t.Fatalf("parseOptions error = %v, want the flag set's own refusal (help: %v)", err, tt.help)
			}
		})
	}
}

// failedBoot runs a store whose database cannot open, its profiling surface
// bound at the answered address, until its hold on that surface stands.
type failedBoot struct {
	surface string
	clock   *clocktest.Fake
	sink    *bytes.Buffer
	ended   chan error
}

// newFailedBoot stages the boot. The database path is a DIRECTORY, so db.Open
// must fail.
func newFailedBoot(t *testing.T) failedBoot {
	t.Helper()
	unopenable := filepath.Join(t.TempDir(), "events.db")
	if err := os.Mkdir(unopenable, 0o755); err != nil {
		t.Fatalf("stage an unopenable database: %v", err)
	}
	b := failedBoot{surface: storePprofSock(t), clock: clocktest.NewFake(t, time.Unix(0, 0)), sink: &bytes.Buffer{}, ended: make(chan error, 1)}
	log := logging.New(b.sink, &bytes.Buffer{}, true)
	socket, readSocket := shortSocketPath(t), shortSocketPath(t)
	go func() { b.ended <- runWithLogger(socket, readSocket, "", unopenable, b.surface, "", 0, b.clock, log) }()
	b.clock.AwaitArmed(pprofBootFailureGrace)
	return b
}

// end is how the boot ended, once its hold did.
func (b failedBoot) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-b.ended:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("the failed boot never let go of its profiling surface")
		return nil
	}
}

func TestRunWithLoggerOpensThePprofSurfaceBeforeTheDatabase(t *testing.T) {
	// Arrange. The profiling record's presence is proof that the surface was
	// already bound when the wedged open happened.
	boot := newFailedBoot(t)

	// Act.
	boot.clock.Advance(pprofBootFailureGrace)
	err := boot.end(t)

	// Assert.
	if err == nil {
		t.Fatal("runWithLogger = nil, want the database open to fail")
	}
	if !hasOperation(storeRecords(t, boot.sink), "store.pprof.enabled") {
		t.Fatalf("records = %+v, want the pprof surface recorded before the database failed", storeRecords(t, boot.sink))
	}
}

func TestAFailedBootHoldsItsPprofSurface(t *testing.T) {
	cases := []struct {
		name string
		// ends is what ends the hold.
		ends func(t *testing.T, boot failedBoot)
		want string
	}{
		{name: "until it answered a request", want: "the failed boot was profiled; exiting",
			ends: func(t *testing.T, boot failedBoot) {
				client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", boot.surface)
				}}}
				response, err := client.Get("http://store" + pprofsurface.Path)
				if err != nil {
					t.Fatalf("profile the failed boot: %v", err)
				}
				testclose.OrFail(t, response.Body)
			}},
		{name: "for the grace when nobody asks", want: "nobody profiled the failed boot within the grace; exiting grace_ms=5000",
			ends: func(_ *testing.T, boot failedBoot) { boot.clock.Advance(pprofBootFailureGrace) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			boot := newFailedBoot(t)

			// Act.
			tc.ends(t, boot)
			boot.end(t)

			// Assert.
			var last string
			for _, rec := range storeRecords(t, boot.sink) {
				if rec.Operation == "store.pprof.hold" {
					last = rec.Message
				}
			}
			if last != tc.want {
				t.Fatalf("the hold's last record = %q, want %q", last, tc.want)
			}
		})
	}
}

func TestRunWithLoggerRefusesAnUnsafePprofAddressBeforeTouchingTheDatabase(t *testing.T) {
	// Arrange. A wildcard bind would publish the store's stacks and heap.
	root := t.TempDir()
	sink := &bytes.Buffer{}
	log := logging.New(sink, &bytes.Buffer{}, true)

	// Act.
	err := runWithLogger(shortSocketPath(t), shortSocketPath(t), "", filepath.Join(root, "events.db"), "0.0.0.0:6061", "", 0, clocktest.NewFake(t, time.Unix(0, 0)), log)

	// Assert.
	if err == nil {
		t.Fatal("runWithLogger = nil, want the wildcard bind refused")
	}
	if _, statErr := os.Stat(filepath.Join(root, "events.db")); statErr == nil {
		t.Fatal("the database was created despite the refused profiling surface")
	}
}

func TestRunWithLoggerClosesTheMetricsSurfaceBeforeTheDatabase(t *testing.T) {
	// Arrange. The database and the metrics surface open, and the producers'
	// socket cannot bind (its directory is a file), so the store's teardown
	// runs with both open: the surface's last push counts the cross-session
	// messages from the database.
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("stage a non-directory: %v", err)
	}
	sink := &bytes.Buffer{}
	log := logging.New(sink, &bytes.Buffer{}, true)

	// Act.
	err := runWithLogger(filepath.Join(blocked, "store.sock"), shortSocketPath(t), "", filepath.Join(root, "events.db"), "", t.TempDir(), 0, clocktest.NewFake(t, time.Unix(0, 0)), log)

	// Assert.
	if err == nil {
		t.Fatal("runWithLogger = nil, want the producers' socket refused")
	}
	records := storeRecords(t, sink)
	if !hasOperation(records, "store.listen") {
		t.Fatalf("records = %+v, want the socket's refusal recorded", records)
	}
	if hasOperation(records, "store.metrics.peer-messages") {
		t.Fatalf("records = %+v, want the surface's last push to count the messages before the database closed", records)
	}
}

// servingLog is a log sink that says when a store writing to it first records
// that it serves.
type servingLog struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	once    sync.Once
	serving chan struct{}
}

func (l *servingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if bytes.Contains(p, []byte(`"operation":"store.serve"`)) {
		l.once.Do(func() { close(l.serving) })
	}
	return l.buf.Write(p)
}

// storeRunHangGuard bounds a store run inside the test that never ends. The
// run is a boot and a drain, measured at 0.62s at most under a gate's load
// with the race detector on (integration's shutdownTimeout), and a gate has
// stretched a process's wall clock about ninefold (its storeHangGuard, whose
// value this is).
const storeRunHangGuard = 12 * time.Second

// TestASignalAsTheSocketsAreBoundIsAnswered: a caller that reaches the socket
// may signal the store at once, so SIGTERM is handled before there is a socket
// to reach. The signal is sent just before the sockets are bound, where a
// handler installed after them would never see it.
func TestASignalAsTheSocketsAreBoundIsAnswered(t *testing.T) {
	// Arrange. This process's own hold on both signals: an unhandled one would
	// end the test binary, and receiving one says it has been delivered.
	delivered := make(chan os.Signal, 2)
	signal.Notify(delivered, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(delivered)
	send := func(sig syscall.Signal) error {
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			return err
		}
		<-delivered
		return nil
	}
	bind := bindListeners
	t.Cleanup(func() { bindListeners = bind })
	bindListeners = func(holder, socket, readSocket string, log, readLog *logging.Logger) (net.Listener, net.Listener, error) {
		if err := send(syscall.SIGTERM); err != nil {
			return nil, nil, err
		}
		return bind(holder, socket, readSocket, log, readLog)
	}
	sink := &servingLog{serving: make(chan struct{})}
	log := logging.New(sink, &bytes.Buffer{}, true)
	socket, readSocket, database := shortSocketPath(t), shortSocketPath(t), filepath.Join(t.TempDir(), "events.db")
	ended := make(chan error, 1)

	// Act.
	go func() {
		ended <- runWithLogger(socket, readSocket, "", database, "", "", 0, clocktest.NewFake(t, time.Unix(0, 0)), log)
	}()

	// Assert. A store that missed the signal serves on, so one that serves is
	// sent SIGINT: what ended it is then read from its own record.
	guard := time.NewTimer(storeRunHangGuard)
	defer guard.Stop()
	var err error
	select {
	case err = <-ended:
	case <-sink.serving:
		if sendErr := send(syscall.SIGINT); sendErr != nil {
			t.Fatalf("sending SIGINT: %v", sendErr)
		}
		select {
		case err = <-ended:
		case <-guard.C:
			t.Fatalf("the store served on for %s through both signals", storeRunHangGuard)
		}
	case <-guard.C:
		t.Fatalf("the store neither served nor ended within %s", storeRunHangGuard)
	}
	if err != nil {
		t.Fatalf("runWithLogger = %v, want an orderly end", err)
	}
	var received []string
	for _, rec := range storeRecords(t, &sink.buf) {
		if rec.Operation == "store.shutdown" && strings.Contains(rec.Message, "received signal=") {
			received = append(received, rec.Message)
		}
	}
	if len(received) != 1 || !strings.Contains(received[0], "signal=terminated") {
		t.Fatalf("signals the store recorded = %q, want only the SIGTERM sent as the sockets were bound", received)
	}
}

func TestOpenLoggerReturnsABootstrapErrorBeforeThePersistentSinkExists(t *testing.T) {
	// Arrange.
	t.Setenv("ZETTEL_LOG_LEVEL", "info")
	parent := t.TempDir()
	blocked := filepath.Join(parent, "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("stage a non-directory: %v", err)
	}

	// Act.
	_, _, err := openLogger(filepath.Join(parent, "store.sock"), filepath.Join(parent, "events.db"), filepath.Join(blocked, "store.log"))

	// Assert.
	if err == nil {
		t.Fatal("openLogger succeeded with a non-directory parent")
	}
	if !isBootstrapError(err) {
		t.Fatalf("error %T = %v, want a bootstrap error", err, err)
	}
}

func TestOpenLoggerRejectsAnInvalidLogLevelBeforeCreatingTheSink(t *testing.T) {
	// Arrange.
	t.Setenv("ZETTEL_LOG_LEVEL", "verbose")
	root := t.TempDir()
	logPath := filepath.Join(root, "log", "shim-store.log")

	// Act.
	_, _, err := openLogger(filepath.Join(root, "store.sock"), filepath.Join(root, "events.db"), logPath)

	// Assert.
	if err == nil {
		t.Fatal("openLogger succeeded with an invalid ZETTEL_LOG_LEVEL")
	}
	if !isBootstrapError(err) {
		t.Fatalf("error %T = %v, want a bootstrap error", err, err)
	}
	if _, statErr := os.Stat(filepath.Dir(logPath)); !os.IsNotExist(statErr) {
		t.Fatalf("log directory stat = %v, want no state created", statErr)
	}
}

func TestOpenLoggerCreatesTheDurableSink(t *testing.T) {
	// Arrange.
	t.Setenv("ZETTEL_LOG_LEVEL", "info")
	root := t.TempDir()
	logPath := filepath.Join(root, "log", "shim-store.log")

	// Act.
	log, closeLog, err := openLogger(filepath.Join(root, "sock", "store.sock"), filepath.Join(root, "store", "events.db"), logPath)
	if err != nil {
		t.Fatalf("openLogger = %v, want nil", err)
	}
	defer closeLog()
	log.Log(logging.Fields{Operation: "test"}, "hello", nil)

	// Assert.
	body, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	if !strings.Contains(string(body), `"operation":"test"`) {
		t.Fatalf("log = %q, want the record persisted", body)
	}
}

func TestOpenLoggerLeavesTheDatabaseDirectoryToTheDatabase(t *testing.T) {
	// Arrange. Creating the --db parent here would make an unopenable database
	// a BOOTSTRAP failure, ahead of the profiling surface that exists to make
	// exactly that failure diagnosable.
	t.Setenv("ZETTEL_LOG_LEVEL", "info")
	root := t.TempDir()
	dbPath := filepath.Join(root, "store", "events.db")

	// Act.
	_, closeLog, err := openLogger(filepath.Join(root, "sock", "store.sock"), dbPath, filepath.Join(root, "log", "shim-store.log"))
	if err != nil {
		t.Fatalf("openLogger = %v, want nil", err)
	}
	defer closeLog()

	// Assert.
	if _, statErr := os.Stat(filepath.Dir(dbPath)); !os.IsNotExist(statErr) {
		t.Fatalf("stat %q = %v, want the database directory left uncreated", filepath.Dir(dbPath), statErr)
	}
}

func TestHoldPprofForDiagnosisReturnsWhenTheFailedBootIsProfiled(t *testing.T) {
	// Arrange. The surface outlives the boot failure it exists to explain.
	sink := &bytes.Buffer{}
	log := logging.New(sink, &bytes.Buffer{}, true)
	surface, err := pprofsurface.Open("127.0.0.1:0")
	if err != nil {
		t.Fatalf("opening the surface: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- surface.Serve() }()
	defer func() {
		if closeErr := surface.Close(); closeErr != nil {
			t.Errorf("close surface: %v", closeErr)
		}
		if serveErr := <-served; serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			t.Errorf("serve: %v", serveErr)
		}
	}()

	// Act. The profile request is the signal; nothing waits on elapsed time.
	response, err := http.Get("http://" + surface.Address() + pprofsurface.Path)
	if err != nil {
		t.Fatalf("GET the profiling index: %v", err)
	}
	testclose.OrFail(t, response.Body)
	holdPprofForDiagnosis(surface, clock.System{}, log)

	// Assert.
	if !strings.Contains(sink.String(), "the failed boot was profiled") {
		t.Fatalf("log = %q, want the profiled-then-exiting record", sink.String())
	}
}

func TestHoldPprofForDiagnosisHoldsNothingWhenTheSurfaceIsOff(t *testing.T) {
	// Arrange. Off is the shipped state, and an ordinary failed boot may not
	// pay a grace for a surface nobody asked for.
	sink := &bytes.Buffer{}
	log := logging.New(sink, &bytes.Buffer{}, true)

	// Act.
	holdPprofForDiagnosis(nil, clock.System{}, log)

	// Assert.
	if strings.Contains(sink.String(), "holding the profiling surface open") {
		t.Fatalf("log = %q, want no hold recorded", sink.String())
	}
}

func TestReportFatalWritesABootstrapFailureAsJSON(t *testing.T) {
	// Arrange. This is the one path that may report before the logger exists.
	var stderr bytes.Buffer

	// Act.
	reportFatal(bootstrapError{errors.New("opening log: permission denied")}, &stderr)

	// Assert.
	var record map[string]any
	if err := json.Unmarshal(stderr.Bytes(), &record); err != nil {
		t.Fatalf("bootstrap failure is not JSON: %v: %q", err, stderr.String())
	}
	if record["operation"] != "store.bootstrap" || record["level"] != "error" {
		t.Fatalf("record = %#v, want the store.bootstrap error record", record)
	}
}

func TestReportFatalStaysSilentForAPostBootstrapFailure(t *testing.T) {
	// Arrange. Everything after bootstrap already reached the canonical log.
	var stderr bytes.Buffer

	// Act.
	reportFatal(errors.New("runtime failure"), &stderr)

	// Assert.
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want nothing: the canonical logger owns this failure", stderr.String())
	}
}

func TestLogProcessExitNamesACleanExit(t *testing.T) {
	// Arrange.
	var file, stderr bytes.Buffer
	log := logging.New(&file, &stderr, false).With(logging.Fields{Component: "store"})
	var err error

	// Act.
	logProcessExit(log, &err)

	// Assert.
	record := decodeStoreRecords(t, &file)[0]
	if record.Operation != "exit" || record.Level != "info" || record.Message != "shim-store exiting cleanly" {
		t.Fatalf("record = %#v, want a clean exit trace", record)
	}
}

func TestLogProcessExitNamesAFailedExit(t *testing.T) {
	// Arrange.
	var file, stderr bytes.Buffer
	log := logging.New(&file, &stderr, false).With(logging.Fields{Component: "store"})
	err := errors.New("accept failed")

	// Act.
	logProcessExit(log, &err)

	// Assert.
	record := decodeStoreRecords(t, &file)[0]
	if record.Level != "error" || record.Message != "shim-store exiting: accept failed" {
		t.Fatalf("record = %#v, want the failure named in the exit trace", record)
	}
}

// TestLogProcessExitLogsThenRepanics proves the exit trace narrates a panic
// without recovering it: logProcessExit must stay deferred directly (not
// wrapped) for its own recover() to observe the panic, so this drives it
// through a real deferred panic rather than a plain call.
func TestLogProcessExitLogsThenRepanics(t *testing.T) {
	// Arrange.
	var file, stderr bytes.Buffer
	log := logging.New(&file, &stderr, false).With(logging.Fields{Component: "store"})
	var recovered any

	// Act.
	func() {
		defer func() { recovered = recover() }()
		func() {
			var err error
			defer logProcessExit(log, &err)
			panic("invariant violated")
		}()
	}()

	// Assert.
	if recovered != "invariant violated" {
		t.Fatalf("re-panicked value = %v, want the original panic to survive the trace", recovered)
	}
	record := decodeStoreRecords(t, &file)[0]
	if record.Level != "error" || record.Message != "shim-store exiting: panic: invariant violated" {
		t.Fatalf("record = %#v, want the panic narrated", record)
	}
}

func TestStoppingAJobEndsItAndWaitsForIt(t *testing.T) {
	// Arrange
	ended := false
	stop := startJob(func(ctx context.Context) {
		<-ctx.Done()
		ended = true
	})

	// Act
	stop()

	// Assert: read without a lock, since stop returns only once the job has.
	if !ended {
		t.Fatal("stop returned before the job was done")
	}
}

func TestAFlushOfTheOpenTextsIsBoundedAndSaysSo(t *testing.T) {
	// Arrange
	broken := errors.New("disk I/O error")
	var bounded bool

	// Act
	err := flushOpenText(clock.System{}, func(ctx context.Context) error {
		_, bounded = ctx.Deadline()
		return broken
	})

	// Assert
	if !bounded || !errors.Is(err, broken) || !strings.Contains(err.Error(), flushOpenTextTimeout.String()) {
		t.Fatalf("flushOpenText = %v (bounded: %v), want the failure and the bound it ran under", err, bounded)
	}
}

func TestJoinCloseLeavesACleanRunCleanWhenTheCloseSucceeds(t *testing.T) {
	// Arrange.
	var err error

	// Act.
	joinClose(&err, func() error { return nil })

	// Assert.
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestJoinCloseFailsACleanRunWhoseCloseFailed(t *testing.T) {
	// Arrange.
	var err error
	closeErr := errors.New("the close failed")

	// Act.
	joinClose(&err, func() error { return closeErr })

	// Assert.
	if !errors.Is(err, closeErr) {
		t.Fatalf("err = %v, want the close failure", err)
	}
}

func TestJoinCloseKeepsTheRunsOwnFailureAlongsideAFailedClose(t *testing.T) {
	// Arrange.
	runErr := errors.New("the run failed")
	err := runErr
	closeErr := errors.New("the close failed")

	// Act.
	joinClose(&err, func() error { return closeErr })

	// Assert.
	if !errors.Is(err, runErr) || !errors.Is(err, closeErr) {
		t.Fatalf("err = %v, want both the run's failure and the close failure", err)
	}
}

func TestOpenLoggerStartsALeftoverDebugLevelAtInfo(t *testing.T) {
	// Arrange. A debug level with no window is a leftover, never a setting.
	t.Setenv("ZETTEL_LOG_LEVEL", "debug")
	t.Setenv("ZETTEL_LOG_LEVEL_UNTIL", "")
	root := t.TempDir()
	logPath := filepath.Join(root, "log", "shim-store.log")

	// Act.
	log, closeLog, err := openLogger(filepath.Join(root, "sock", "store.sock"), filepath.Join(root, "store", "events.db"), logPath)
	if err != nil {
		t.Fatalf("openLogger = %v, want nil", err)
	}
	defer closeLog()
	log.LogVerbose(logging.Fields{Operation: "tail"}, "dropped", nil)

	// Assert.
	body, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	if strings.Contains(string(body), `"operation":"tail"`) {
		t.Fatalf("log = %q, want the debug record dropped", body)
	}
	if !strings.Contains(string(body), `"outcome":"no_expiry"`) {
		t.Fatalf("log = %q, want the ignored level noted", body)
	}
}

func TestOpenLoggerRejectsAMalformedLevelWindow(t *testing.T) {
	// Arrange.
	t.Setenv("ZETTEL_LOG_LEVEL", "debug")
	t.Setenv("ZETTEL_LOG_LEVEL_UNTIL", "soon")
	root := t.TempDir()

	// Act.
	_, _, err := openLogger(filepath.Join(root, "store.sock"), filepath.Join(root, "events.db"), filepath.Join(root, "log", "shim-store.log"))

	// Assert.
	if !isBootstrapError(err) {
		t.Fatalf("error %T = %v, want a bootstrap error", err, err)
	}
}

func TestReportLogExpiry(t *testing.T) {
	cases := []struct {
		name      string
		result    sharedlogging.ExpireResult
		err       error
		wantOp    string
		wantLevel string
	}{
		{name: "a failure is recorded at error", err: errors.New("remove refused"), wantOp: "store.log.retention_failed", wantLevel: "error"},
		{name: "a removal is recorded at info", result: sharedlogging.ExpireResult{Removed: []string{"/l/shim-store.log.5"}}, wantOp: "store.log.retention", wantLevel: "info"},
		{name: "nothing aged records nothing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			var sink bytes.Buffer
			log := logging.New(&sink, &bytes.Buffer{}, true)

			// Act.
			reportLogExpiry(log, "/l/shim-store.log")(tc.result, tc.err)

			// Assert.
			records := rawStoreRecords(t, &sink)
			if tc.wantOp == "" {
				if len(records) != 0 {
					t.Fatalf("records = %v, want none", records)
				}
				return
			}
			if len(records) != 1 || records[0]["operation"] != tc.wantOp || records[0]["level"] != tc.wantLevel {
				t.Fatalf("records = %v, want one %s at %s", records, tc.wantOp, tc.wantLevel)
			}
			ctx, _ := records[0]["context"].(map[string]any)
			if ctx["path"] != "/l/shim-store.log" {
				t.Errorf("context %v, want the log's path", ctx)
			}
			if tc.err != nil && ctx["error"] != tc.err.Error() {
				t.Errorf("context %v, want the cause", ctx)
			}
		})
	}
}

func rawStoreRecords(t *testing.T, sink *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(sink.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func TestOpenLoggerWritesAWarningOnlyToTheWarningsFile(t *testing.T) {
	// Arrange.
	t.Setenv("ZETTEL_LOG_LEVEL", "info")
	root := t.TempDir()
	logPath := filepath.Join(root, "log", "shim-store.log")
	log, closeLog, err := openLogger(filepath.Join(root, "sock", "store.sock"), filepath.Join(root, "store", "events.db"), logPath)
	if err != nil {
		t.Fatalf("openLogger = %v, want nil", err)
	}

	// Act.
	log.Log(logging.Fields{Operation: "test.warning", Level: "warn"}, "a warning", nil)
	log.Log(logging.Fields{Operation: "test.info"}, "an info record", nil)
	closeLog()

	// Assert.
	body, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	warnings, err := os.ReadFile(sharedlogging.WarningsPath(logPath))
	if err != nil {
		t.Fatalf("read the warnings file: %v", err)
	}
	if strings.Contains(string(body), "test.warning") || !strings.Contains(string(body), "test.info") {
		t.Fatalf("log = %q, want the info record and no warning", body)
	}
	if !strings.Contains(string(warnings), "test.warning") || strings.Contains(string(warnings), "test.info") {
		t.Fatalf("warnings = %q, want the warning alone", warnings)
	}
}

func TestARollThatFailsIsRecordedAndTheStoreGoesOnLogging(t *testing.T) {
	// Arrange: a log at its cap, and a directory where its replacement goes.
	t.Setenv("ZETTEL_LOG_LEVEL", "")
	root := t.TempDir()
	logPath := filepath.Join(root, "shim-store.log")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(logPath, sharedlogging.DefaultCapBytes); err != nil {
		t.Fatal(err)
	}
	rolltest.Block(t, logPath)
	log, closeLog, err := openLogger(filepath.Join(root, "store.sock"), filepath.Join(root, "events.db"), logPath)
	if err != nil {
		t.Fatal(err)
	}

	// Act: a record the sink refused would panic.
	log.Log(logging.Fields{Operation: "store.test"}, "said", nil)
	closeLog()

	// Assert
	raw, err := os.ReadFile(sharedlogging.WarningsPath(logPath))
	if err != nil {
		t.Fatal(err)
	}
	records := rawStoreRecords(t, bytes.NewBuffer(raw))
	rolltest.Require(t, records, rolltest.Record{Operation: "store.log.roll_failed", Level: "error", Log: logPath, Cap: sharedlogging.DefaultCapBytes})
	if info, err := os.Stat(logPath); err != nil || info.Size() <= sharedlogging.DefaultCapBytes {
		t.Errorf("stat = %v, %v; want the record in the file the log was on", info, err)
	}
}

func TestAnExpirysFailedRollIsRecorded(t *testing.T) {
	// Arrange: an expired log whose roll fails.
	file, err := sharedlogging.OpenRotating(filepath.Join(t.TempDir(), "shim-store.log"), rolltest.Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	rolltest.Fill(t, file, 0)
	now := time.Now()
	old := now.Add(-sharedlogging.DefaultRetention - time.Hour)
	if err := os.Chtimes(file.Path(), old, old); err != nil {
		t.Fatal(err)
	}
	rolltest.Block(t, file.Path())
	log := logging.New(file, io.Discard, true)

	// Act
	reportLogExpiry(log, file.Path())(file.Expire(now))

	// Assert
	body, err := os.ReadFile(file.Path())
	if err != nil {
		t.Fatal(err)
	}
	records := rawStoreRecords(t, bytes.NewBuffer(body))
	rolltest.Require(t, records, rolltest.Record{Operation: "store.log.roll_failed", Level: "error", Log: file.Path(), Cap: rolltest.Cap})
	if len(records) != 2 {
		t.Errorf("records = %v, want the failed roll alone after what the log held", records)
	}
}
