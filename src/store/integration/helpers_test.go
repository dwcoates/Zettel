// Package integration is the shim-store's black-box suite: it starts the REAL
// store binary on a private unix socket and drives it ONLY through store.v1
// Connect clients, acting as the two fake producers the store really has (a
// shim-shaped stream-plane producer and a sidecar-shaped file-plane producer).
//
// Nothing here reaches into the store's own packages: the store is a process,
// its contract is the Connect service, and its diagnostics are the
// JSONL log file it was told to write. Readiness and delivery are observed
// through real signals — a socket that accepts, a WriteBatch that returns its
// durable ack, a watch stream that delivers a frame — never through sleeps.
package integration

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	sharedlogging "zettel/logging"
	"zettel/logging/kernelevent/awaittest"
	"zettel/shim-store/internal/storeprocess"
	"zettel/shim-store/internal/testclose"
	"zettel/testrun/testenv"

	connect "connectrpc.com/connect"
	"golang.org/x/net/http2"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/proto/store/v1/storev1connect"
)

const (
	// storeCPUBudget bounds the CPU the live store may spend reaching a
	// condition (its socket accepting and `store.serve` logged, or a named
	// record) before the wait calls it stalled. A wait on a live process is
	// bounded by the process's OWN WORK, never by the wall clock: in a merge
	// gate's full run the store is one of many suites at a lowered niceness,
	// and on 2026-10-14 one boot sat in package init (3ms of CPU when it
	// runs) for over 2s of wall time, unscheduled, and failed a 2s wall bound
	// it was nowhere near exceeding on its own work. A store that is genuinely
	// stuck in a loop burns CPU and is caught by this budget at once; one
	// that is merely starved is waited for. Just over 2x the measured healthy
	// maximum (storeBootCPUMeasured), plus one tick of the CPU reading's
	// resolution (ps reports hundredths; /proc counts 10ms ticks).
	storeCPUBudget = 2*storeBootCPUMeasured + cpuReadingResolution
	// storeBootCPUMeasured is the most CPU a healthy boot was measured to
	// spend before it accepted and logged `store.serve`: 30ms, over the 234
	// boots of one `go test -v ./integration` run (median 20ms), each read
	// (storeprocess.CPU) as its wait ended.
	storeBootCPUMeasured = 30 * time.Millisecond
	// cpuReadingResolution is the granularity of storeprocess.CPU's reading.
	cpuReadingResolution = 10 * time.Millisecond
	// storeHangGuard bounds the wall clock of a wait on a live store whose CPU
	// stays under storeCPUBudget: a store the scheduler never runs at all.
	// It is a hang guard, not the readiness bound: the gate's own per-unit
	// bound sits above it. 2x the worst inflation measured in a gate run
	// (the store binary's build: 6.7s wall for 0.74s CPU, ~9x) applied to
	// the 0.62s healthy max.
	storeHangGuard = 12 * time.Second
	// shutdownTimeout bounds an orderly SIGTERM exit before the harness kills.
	// 2s is ~3x the observed healthy max for this package (0.62s, -race, go
	// test -v ./... baseline).
	shutdownTimeout = 2 * time.Second
	// callTimeout bounds one test's rpcs, so a hung store fails the test loudly
	// instead of hanging the suite. Same 2s basis as shutdownTimeout.
	callTimeout = 2 * time.Second
	// streamTimeout bounds one read of a watch stream. Same 2s basis as
	// shutdownTimeout.
	streamTimeout = 2 * time.Second

	// baseURL is a syntactic placeholder: every transport below dials the
	// unix socket, so the authority is never resolved.
	baseURL = "http://store.localhost"

	// streamProducerName and fileProducerName are the two producer strings the
	// store attributes writes to in its own logs.
	streamProducerName = "claude-shim:itest"
	fileProducerName   = "shim-claude-sidecar"
)

// storeBinary is the freshly built store, shared by every test in the binary.
var storeBinary string

func TestMain(m *testing.M) {
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		fmt.Fprintf(os.Stderr, "integration: setting ZETTEL_FORBID_VENDOR_CALLS: %v\n", err)
		os.Exit(1)
	}
	if err := os.Unsetenv("ZETTEL_LOG_LEVEL"); err != nil {
		fmt.Fprintf(os.Stderr, "integration: unsetting ZETTEL_LOG_LEVEL: %v\n", err)
		os.Exit(1)
	}

	// A TEST RUN BUILDS THE STORE ONCE (testenv.Programs) for every suite
	// that runs it; outside a run, this process builds it.
	binDir := ""
	removeBinDir := func() {
		if binDir == "" {
			return
		}
		if err := os.RemoveAll(binDir); err != nil {
			fmt.Fprintf(os.Stderr, "integration: removing the store binary dir: %v\n", err)
		}
	}
	built, err := testenv.ProgramOr(os.Getenv, "shim-store", func() (string, error) {
		dir, err := os.MkdirTemp("", "shim-store-itest-bin")
		if err != nil {
			return "", fmt.Errorf("temp dir for the store binary: %w", err)
		}
		binDir = dir
		out := filepath.Join(dir, "shim-store")
		// -buildvcs=false: a test build never asks git to stamp the binary
		// (no test runs real git, owner rule).
		build := exec.Command("go", "build", "-buildvcs=false", "-o", out, "./")
		build.Dir = ".."
		build.Stdout = os.Stderr
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			return "", fmt.Errorf("building the store binary: %w", err)
		}
		return out, nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "integration: %v\n", err)
		removeBinDir()
		os.Exit(1)
	}
	storeBinary = built

	code := m.Run()
	if err := endCanonicalStore(); err != nil {
		fmt.Fprintf(os.Stderr, "integration: %v\n", err)
		code = 1
	}
	removeBinDir()
	os.Exit(code)
}

// ---- the store process harness ----

// storeOptions are the knobs a test needs over one store process. Zero values
// mean "the store's own default": the flag is not passed at all.
type storeOptions struct {
	// dbPath overrides the generated database path: a rival's, or one a boot
	// cannot open.
	dbPath string
	// watchBuffer, when > 0, is passed as --watch-buffer.
	watchBuffer int
	// pprofAddr, when non-empty, is passed as --pprof.
	pprofAddr string
	// noWait starts the process without waiting for the socket, for a boot
	// that must never serve.
	noWait bool
}

// storeProcess is one test's hold on a store: its own testing.T over a run
// that the canonical store's cases share.
type storeProcess struct {
	t *testing.T
	*storeRun
}

// storeRun is one running (or crashed) store, with everything a test needs to
// talk to it, start its successor, and read what it logged.
type storeRun struct {
	opts       storeOptions
	socket     string
	dbPath     string
	logPath    string
	stderrPath string
	// lockDir is ZETTEL_LOCK_DIR for the child: a private directory, so the
	// boot's build-report write (zettel/logging/buildreport) never lands in
	// the owner's real $ZETTEL_HOME/run.
	lockDir string

	cmd  *exec.Cmd
	done chan struct{}
	// startedAt is when cmd started, for the readiness report.
	startedAt time.Time

	mu sync.Mutex
	// exitErr is how the process ended, and captureErr whether the file its
	// stderr was captured in failed to close.
	exitErr    error
	captureErr error
}

// newStoreRun is a store not started yet, its files under WORK.
func newStoreRun(socket, work string, opts storeOptions) *storeRun {
	dbPath := opts.dbPath
	if dbPath == "" {
		dbPath = filepath.Join(work, "events.db")
	}
	return &storeRun{
		opts:       opts,
		socket:     socket,
		dbPath:     dbPath,
		logPath:    filepath.Join(work, "shim-store.log"),
		stderrPath: filepath.Join(work, "shim-store.stderr"),
		lockDir:    filepath.Join(work, "run"),
	}
}

// startStore runs a store of the test's own on a private socket and, unless
// the test asked otherwise, waits until it accepts connections. It is for a
// test whose subject is the process's own life or its options; every other
// test takes the canonical store (canonicalStore).
func startStore(t *testing.T, opts storeOptions) *storeProcess {
	t.Helper()

	s := &storeProcess{t: t, storeRun: newStoreRun(shortSocketPath(t), t.TempDir(), opts)}
	s.launch()
	t.Cleanup(func() {
		if err := s.storeRun.stop(); err != nil {
			t.Error(err)
		}
	})
	if !opts.noWait {
		s.awaitReady()
	}
	return s
}

// canonical is the ONE store the suite's cases share, each on a book or a run
// of its own ("Integration tests share one canonical process, each case on its
// own slice"). The first case to ask starts it and TestMain ends it.
var canonical struct {
	mu  sync.Mutex
	run *storeRun
	dir string
}

// canonicalStore is the test's hold on the canonical store, once it serves.
func canonicalStore(t *testing.T) *storeProcess {
	t.Helper()
	s := &storeProcess{t: t, storeRun: canonicalRun(t)}
	s.awaitReady()
	return s
}

// canonicalRun answers the canonical store's run, starting it for the first
// case that asks.
func canonicalRun(t *testing.T) *storeRun {
	t.Helper()
	canonical.mu.Lock()
	defer canonical.mu.Unlock()
	if canonical.run != nil {
		return canonical.run
	}
	if canonical.dir == "" {
		dir, err := os.MkdirTemp("", "ar-store-")
		if err != nil {
			t.Fatalf("creating the canonical store's directory: %v", err)
		}
		canonical.dir = dir
	}
	run := newStoreRun(filepath.Join("/tmp", filepath.Base(canonical.dir)+".sock"), canonical.dir, storeOptions{})
	(&storeProcess{t: t, storeRun: run}).launch()
	canonical.run = run
	return run
}

// endCanonicalStore stops the canonical store, when a case started it, and
// answers what was wrong with its life: an unclean exit, or an error record,
// which no case that shares it may provoke.
func endCanonicalStore() error {
	run := canonical.run
	if run == nil {
		// No case asked, or its launch failed and left the directory alone.
		return os.RemoveAll(canonical.dir)
	}
	stopErr := run.stop()
	if exitErr := run.exit(); exitErr != nil {
		stopErr = errors.Join(stopErr, fmt.Errorf("the canonical store did not exit cleanly: %w", exitErr))
	}
	records, err := run.readLog()
	if err != nil {
		stopErr = errors.Join(stopErr, err)
	}
	for _, rec := range records {
		if rec.Level == "error" {
			stopErr = errors.Join(stopErr, fmt.Errorf("the canonical store recorded an error: %s: %s %v", rec.Operation, rec.Message, rec.Context))
		}
	}
	if stopErr != nil {
		stopErr = fmt.Errorf("%w\nstderr:\n%s", stopErr, run.stderrText())
	}
	return errors.Join(stopErr, os.RemoveAll(canonical.dir))
}

// launch starts one instance of the store against this run's fixed paths.
// restartAfterKill calls it again, which is what makes durability observable.
func (s *storeProcess) launch() {
	s.t.Helper()

	args := []string{
		"--db", s.dbPath,
		"--log", s.logPath,
		"--socket", s.socket,
	}
	if s.opts.watchBuffer > 0 {
		args = append(args, "--watch-buffer", strconv.Itoa(s.opts.watchBuffer))
	}
	if s.opts.pprofAddr != "" {
		args = append(args, "--pprof", s.opts.pprofAddr)
	}

	stderr, err := os.OpenFile(s.stderrPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		s.t.Fatalf("opening the store's stderr capture %q: %v", s.stderrPath, err)
	}

	cmd := exec.Command(storeBinary, args...)
	// A PROFILING RUN PROFILES THE STORE'S WHOLE LIFE into the test's own
	// directory (testenv.ExitProfile); each launch writes its own pid's file.
	profileEnv, _ := testenv.ExitProfile(s.t)
	cmd.Env = append(storeprocess.Env(s.socket, s.lockDir), profileEnv...)
	cmd.Stdout = stderr
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		testclose.OrFail(s.t, stderr)
		s.t.Fatalf("starting the store: %v", err)
	}

	s.cmd = cmd
	s.startedAt = time.Now()
	s.done = make(chan struct{})
	s.mu.Lock()
	s.exitErr = nil
	s.mu.Unlock()

	go func(run *storeRun, done chan struct{}) {
		exitErr := cmd.Wait()
		captureErr := stderr.Close()
		run.mu.Lock()
		run.exitErr = exitErr
		run.captureErr = errors.Join(run.captureErr, captureErr)
		run.mu.Unlock()
		close(done)
	}(s.storeRun, s.done)
}

// awaitReady waits until the store accepts and has logged `store.serve`,
// failing at once if the process died instead of coming up, and as stalled once
// the store has spent storeCPUBudget of its own CPU without getting there
// (storeProcess.await).
func (s *storeProcess) awaitReady() {
	s.t.Helper()

	firstAccept := time.Duration(-1)
	accepts := func() bool {
		conn, err := net.Dial("unix", s.socket)
		if err != nil {
			return false
		}
		if firstAccept < 0 {
			firstAccept = time.Since(s.startedAt)
		}
		if err := conn.Close(); err != nil {
			s.t.Fatalf("closing the readiness probe: %v", err)
		}
		return true
	}
	stalled, err := s.await(func() bool {
		// THE SOCKET ACCEPTS BEFORE STARTUP HAS FINISHED LOGGING: it is
		// bound, then `store.server.new` and `store.serve` are written. A
		// test that takes its log mark on the dial alone can count those
		// startup records as its own rpc's under load, so ready means this
		// process has also logged `store.serve`.
		return accepts() && s.loggedServe()
	})
	if err != nil {
		s.t.Fatalf("waiting for the store to accept on %q: %v\nstderr:\n%s", s.socket, err, s.stderrText())
	}
	if stalled == "" {
		return
	}
	// WHERE THE TIME WENT is the whole diagnosis of a missed boot: an exec
	// that never ran, a database open that stalled, or a serve record that
	// never landed are different faults.
	//
	// AND A LIVE STORE IS ASKED WHERE IT IS. Seen 2026-10-06 in a full-suite
	// run, here and in two e2e stores at once: the log ends at
	// store.buildreport and the schema record a quiet boot writes 3ms later
	// never comes. The Go runtime's SIGQUIT dump of every goroutine lands in
	// the stderr quoted below.
	//
	// THE SOCKET IS DIALED ONCE MORE, since a store that listened and then
	// stalled wrote nothing that would have had the wait dial it.
	late := firstAccept < 0 && accepts()
	startup := storeprocess.DescribeStartup(s.startedAt, firstAccept, s.cmd.Process.Pid, s.logRecords())
	if late {
		startup += "\n  (that dial was made as the wait ended, so the socket may have accepted since any moment after the last record above)"
	}
	dump := storeprocess.DumpOnStall(s.cmd.Process, s.done, storeprocess.DumpBound)
	s.t.Fatalf("the store did not accept on %q: %s\n%s\n%s\nstderr:\n%s",
		s.socket, stalled, startup, dump, s.stderrText())
}

// await waits until COND holds on this live store (awaitOutcome), logging how
// long reaching it took. A store that exits first fails the test at once.
func (s *storeProcess) await(cond func() bool) (string, error) {
	s.t.Helper()
	outcome, err := s.awaitOutcome(cond)
	if errors.Is(err, storeprocess.ErrExited) {
		s.t.Fatalf("the store exited before the condition held: %v\nstderr:\n%s", s.exit(), s.stderrText())
	}
	if err != nil {
		return "", err
	}
	if outcome.Stalled == "" {
		s.t.Logf("the store reached its condition after %s wall", outcome.Wall.Round(time.Millisecond))
	}
	return outcome.Stalled, nil
}

// awaitOutcome is every wait on this live store: storeprocess.Await with the
// store's own CPU reading and budgets, looking again at each record the store
// writes to its log and at each file made or removed beside its socket.
//
// THE LOG IS WHAT SAYS TO DIAL AGAIN. A socket raises no event when it starts
// accepting: its file appears at the bind, a moment before the listen, and is
// itself nothing a watch can open. The store writes its serve records after the
// listen, so their write is a change that follows every accept.
func (s *storeProcess) awaitOutcome(cond func() bool) (storeprocess.Outcome, error) {
	pid := s.cmd.Process.Pid
	log := awaittest.Log(s.logPath)
	pace := time.NewTicker(storeprocess.CPUPace)
	defer pace.Stop()
	return storeprocess.Await(storeprocess.Wait{
		Cond:   cond,
		Paths:  func() []string { return append(log(), filepath.Dir(s.socket)) },
		Retry:  awaittest.NewRetry(s.t.Logf),
		CPU:    func() (time.Duration, error) { return storeprocess.CPU(pid) },
		Pace:   pace.C,
		Exited: s.done,
		Budget: storeCPUBudget,
		Guard:  storeHangGuard,
	})
}

// signalOnFirstAccept delivers one signal to the store the moment its socket
// first accepts: whatever the boot still has to do is not waited for, and
// neither is this harness's own reading of the store's CPU time.
func (s *storeProcess) signalOnFirstAccept(sig syscall.Signal) {
	s.t.Helper()
	sent := false
	stalled, err := s.await(func() bool {
		conn, err := net.Dial("unix", s.socket)
		if err != nil {
			return false
		}
		s.signal(sig)
		sent = true
		if err := conn.Close(); err != nil {
			s.t.Fatalf("closing the accept probe: %v", err)
		}
		return true
	})
	if sent {
		// A store that has already left has no CPU time to read, and how it
		// left is the caller's to judge.
		return
	}
	if err != nil || stalled != "" {
		s.t.Fatalf("the store never accepted on %q: %v %s\nstderr:\n%s", s.socket, err, stalled, s.stderrText())
	}
}

// loggedServe reports whether the running process has written its
// `store.serve` record, the last one startup writes.
func (s *storeProcess) loggedServe() bool {
	s.t.Helper()
	return len(s.ownRecords("store.serve")) > 0
}

// ownRecords are the records of one operation the process running now wrote,
// a predecessor on the same log left out.
func (s *storeProcess) ownRecords(operation string) []storeprocess.LogRecord {
	s.t.Helper()
	pid := s.cmd.Process.Pid
	var own []storeprocess.LogRecord
	for _, rec := range recordsAtOperation(s.logRecords(), operation) {
		if rec.PID == pid {
			own = append(own, rec)
		}
	}
	return own
}

// onlyRecord is the ONE record of an operation the process running now wrote,
// failing the test when there is not exactly one, or it is at another level.
func (s *storeProcess) onlyRecord(operation, level string) storeprocess.LogRecord {
	s.t.Helper()
	own := s.ownRecords(operation)
	if len(own) != 1 {
		s.t.Fatalf("%s records = %d, want exactly 1: %v\nstderr:\n%s", operation, len(own), own, s.stderrText())
	}
	if own[0].Level != level {
		s.t.Fatalf("the %s record is at %q, want %q: %+v", operation, own[0].Level, level, own[0])
	}
	return own[0]
}

// signal delivers one signal to the running store.
func (s *storeProcess) signal(sig syscall.Signal) {
	s.t.Helper()
	if err := s.cmd.Process.Signal(sig); err != nil {
		s.t.Fatalf("signalling the store with %v: %v", sig, err)
	}
}

// stop asks the store to exit and waits for it, killing only if it will not.
// It answers a stderr capture that failed to close; how the process ended is
// exit's.
func (r *storeRun) stop() error {
	select {
	case <-r.done:
	default:
		_ = r.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-r.done:
		case <-time.After(shutdownTimeout):
			_ = r.cmd.Process.Kill()
			<-r.done
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.captureErr != nil {
		return fmt.Errorf("closing the store's stderr capture %q: %w", r.stderrPath, r.captureErr)
	}
	return nil
}

// awaitExit blocks until the store has exited and returns its exit error.
func (s *storeProcess) awaitExit() error {
	s.t.Helper()
	select {
	case <-s.done:
		return s.exit()
	case <-time.After(shutdownTimeout):
		s.t.Fatalf("the store did not exit within %s\nstderr:\n%s", shutdownTimeout, s.stderrText())
		return nil
	}
}

// awaitRefusedBoot blocks until a store whose boot must fail has exited, and
// returns its exit error. One that puts up its socket was let in, and fails the
// test at once. The wait holds a whole boot, so it is bounded as every boot is:
// by the store's own CPU, never by the wall clock.
func (s *storeProcess) awaitRefusedBoot() error {
	s.t.Helper()
	outcome, err := s.awaitOutcome(s.socketExists)
	if err == nil && outcome.Stalled == "" {
		s.t.Fatalf("the store whose boot must fail is serving at %q\nstderr:\n%s", s.socket, s.stderrText())
	}
	if err == nil {
		s.t.Fatalf("the store whose boot must fail did not exit: %s\nstderr:\n%s", outcome.Stalled, s.stderrText())
	}
	// A process that has just gone has no CPU time to read, and its exit is
	// what this waits for. The kernel says which it is: a reading that failed
	// on a live store fails the test as itself.
	if !errors.Is(err, storeprocess.ErrExited) && !errors.Is(s.cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
		s.t.Fatalf("waiting for the store whose boot must fail: %v\nstderr:\n%s", err, s.stderrText())
	}
	return s.awaitExit()
}

func (r *storeRun) exit() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exitErr
}

// restartAfterKill ends the store with SIGKILL and starts a successor on the
// SAME database over the socket its predecessor abandoned. There is no orderly
// shutdown and therefore no listener close, so the socket file is LEFT ON DISK
// exactly as a crashed store leaves it: the only path that reaches the reclaim
// branch, because an orderly exit unlinks the socket on its way out.
func (s *storeProcess) restartAfterKill() {
	s.t.Helper()
	if err := s.cmd.Process.Kill(); err != nil {
		s.t.Fatalf("killing the store: %v", err)
	}
	<-s.done
	if !s.socketExists() {
		s.t.Fatalf("SIGKILL left no socket at %q; the reclaim path is not being exercised", s.socket)
	}
	s.launch()
	s.awaitReady()
}

func (r *storeRun) stderrText() string {
	data, err := os.ReadFile(r.stderrPath)
	if err != nil {
		return fmt.Sprintf("<stderr unreadable: %v>", err)
	}
	return string(data)
}

// socketExists reports whether the store's socket file is still on disk, which
// is how an orderly exit's cleanup is observed.
func (r *storeRun) socketExists() bool {
	_, err := os.Stat(r.socket)
	return err == nil
}

// shortSocketPath keeps the unix path inside the platform's ~104-byte limit;
// a path under t.TempDir() is routinely too long on macOS.
func shortSocketPath(t *testing.T) string {
	t.Helper()

	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatalf("generating a socket name: %v", err)
	}
	name := "ar-" + hex.EncodeToString(raw[:]) + ".sock"

	path := filepath.Join(os.TempDir(), name)
	if len(path) > 100 {
		path = filepath.Join("/tmp", name)
	}
	if len(path) > 100 {
		t.Fatalf("no short enough socket path available (got %q, %d bytes)", path, len(path))
	}
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Errorf("removing socket %q: %v", path, err)
		}
	})
	return path
}

// ---- transports and clients ----

func unixDialContext(socket string) func(context.Context, string, string) (net.Conn, error) {
	var d net.Dialer
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(ctx, "unix", socket)
	}
}

// h2cHTTPClient speaks prior-knowledge HTTP/2 over the unix socket.
func h2cHTTPClient(socket string) *http.Client {
	dial := unixDialContext(socket)
	return &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				return dial(ctx, network, addr)
			},
		},
	}
}

// client is the suite's default store client: h2c, binary protobuf codec.
func (s *storeProcess) client() storev1connect.ShimStoreClient {
	return storev1connect.NewShimStoreClient(h2cHTTPClient(s.socket), baseURL)
}

// ---- the store's log file ----

// logRecords parses the store's whole log (readLog). A line that will not
// parse is a defect in the store's log sink and fails the test rather than
// being skipped.
func (s *storeProcess) logRecords() []storeprocess.LogRecord {
	s.t.Helper()
	records, err := s.readLog()
	if err != nil {
		s.t.Fatal(err)
	}
	return records
}

// readLog parses the whole log, the log file and its warnings file merged in
// timestamp order: the store writes every warn and error record only to the
// warnings file (src/proto/vocab/log-warnings-sink.json).
func (r *storeRun) readLog() ([]storeprocess.LogRecord, error) {
	var records []storeprocess.LogRecord
	for _, path := range []string{r.logPath, sharedlogging.WarningsPath(r.logPath)} {
		read, err := logFileRecords(path)
		if err != nil {
			return nil, err
		}
		records = append(records, read...)
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].Timestamp < records[j].Timestamp })
	return records, nil
}

// logFileRecords parses one of the store's log files; an absent one holds none.
func logFileRecords(path string) ([]storeprocess.LogRecord, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the store log: %w", err)
	}
	var records []storeprocess.LogRecord
	for i, text := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(text) == "" {
			continue
		}
		var rec storeprocess.LogRecord
		if err := json.Unmarshal([]byte(text), &rec); err != nil {
			return nil, fmt.Errorf("store log %q line %d is not JSON: %w\nline: %s", path, i+1, err, text)
		}
		records = append(records, rec)
	}
	return records, nil
}

// recordsAtOperation filters records by their stable operation name.
//
// A LEVEL FILTER ALONE IS NOT AN ASSERTION. "Some warn was logged" passes for a
// reclaimed socket or a slow query as readily as for the thing under test, so
// every warning subject narrows to the operation it means.
func recordsAtOperation(records []storeprocess.LogRecord, operation string) []storeprocess.LogRecord {
	var out []storeprocess.LogRecord
	for _, rec := range records {
		if rec.Operation == operation {
			out = append(out, rec)
		}
	}
	return out
}

// ---- fake producers ----

// producer is a fake store producer: the shim-shaped stream-plane writer or
// the sidecar-shaped file-plane writer. It builds well-formed store.v1
// envelopes around well-formed conversation.v1 facts and nothing else — there
// is no real shim and no real sidecar anywhere in this suite.
type producer struct {
	name string
	file bool
	cli  storev1connect.ShimStoreClient
}

// streamProducer writes as the shim does: plane stream, never a cursor.
func streamProducer(cli storev1connect.ShimStoreClient) *producer {
	return &producer{name: streamProducerName, file: false, cli: cli}
}

// fileProducer writes as the sidecar does: plane file, cursor riding the batch.
func fileProducer(cli storev1connect.ShimStoreClient) *producer {
	return &producer{name: fileProducerName, file: true, cli: cli}
}

// writeClass is the queue this producer's writes take, as the real producer
// states it: the shim writes interactive, the sidecar writes bulk.
func (p *producer) writeClass() *storev1.WriteClass {
	if p.file {
		return bulkClass()
	}
	return interactiveClass()
}

func interactiveClass() *storev1.WriteClass {
	return &storev1.WriteClass{WriteClass: &storev1.WriteClass_Interactive{Interactive: &storev1.WriteClassInteractive{}}}
}

func bulkClass() *storev1.WriteClass {
	return &storev1.WriteClass{WriteClass: &storev1.WriteClass_Bulk{Bulk: &storev1.WriteClassBulk{}}}
}

func (p *producer) plane() *storev1.Plane {
	if p.file {
		return &storev1.Plane{Plane: &storev1.Plane_File{File: &storev1.PlaneFile{}}}
	}
	return &storev1.Plane{Plane: &storev1.Plane_Stream{Stream: &storev1.PlaneStream{}}}
}

// testConversionVersion is the conversion version a file-plane fixture is
// stamped with, as the sidecar stamps every entry it writes.
const testConversionVersion = 1

// conversionVersion is StoreEntry.conversion_version as this producer's plane
// states it: set on the file plane, unset on the stream plane.
func (p *producer) conversionVersion() *uint32 {
	if !p.file {
		return nil
	}
	v := uint32(testConversionVersion)
	return &v
}

// currentConversion is the conversion a cursor advance states when its file is
// read under the current version with nothing to re-derive.
func currentConversion() *storev1.CursorConversion {
	return &storev1.CursorConversion{
		Version: testConversionVersion,
		State:   &storev1.CursorConversion_Current{Current: &storev1.CursorConversionCurrent{}},
	}
}

// agentEntry wraps one StoreAgentUpdate in this producer's envelope.
func (p *producer) agentEntry(writeID, upsertKey string, update *storev1.StoreAgentUpdate) *storev1.StoreEntry {
	return &storev1.StoreEntry{
		Plane:             p.plane(),
		WriteId:           writeID,
		UpsertKey:         upsertKey,
		ConversionVersion: p.conversionVersion(),
		Entry:             &storev1.StoreEntry_AgentUpdate{AgentUpdate: update},
	}
}

// attempt sends one batch and answers anything but the durable-ack success arm
// as an error.
func (p *producer) attempt(ctx context.Context, batch *storev1.EntryBatch) error {
	resp, err := p.cli.WriteBatch(ctx, connect.NewRequest(&storev1.WriteBatchRequest{
		Producer:   p.name,
		Batch:      batch,
		WriteClass: p.writeClass(),
	}))
	if err != nil {
		return fmt.Errorf("WriteBatch transport error: %w", err)
	}
	if failure := resp.Msg.GetFailure(); failure != nil {
		return fmt.Errorf("WriteBatch refused a well-formed batch: %s", failure.GetDetail())
	}
	if resp.Msg.GetSuccess() == nil {
		return fmt.Errorf("WriteBatch answered neither success nor failure: %v", resp.Msg)
	}
	return nil
}

// write sends one batch and asserts its durable ack.
func (p *producer) write(ctx context.Context, t *testing.T, entries ...*storev1.StoreEntry) {
	t.Helper()
	p.writeWithCursor(ctx, t, nil, entries...)
}

// writeWithCursor sends one batch with a cursor advance riding it and asserts
// its durable ack.
func (p *producer) writeWithCursor(ctx context.Context, t *testing.T, cursor *storev1.CursorState, entries ...*storev1.StoreEntry) {
	t.Helper()
	if err := p.attempt(ctx, &storev1.EntryBatch{Entries: entries, CursorAdvance: cursor}); err != nil {
		t.Fatal(err)
	}
}

// responseEntry is one ordinary line of an agent's book, labelled LABEL. Its
// ids carry the book, so cases sharing the canonical store never share one.
func (p *producer) responseEntry(book, label string) *storev1.StoreEntry {
	key := book + "-" + label
	return p.agentEntry("w-"+key, "u-"+key, frameLine(agentID(book), responseFrame(book, "act-"+key, label)))
}

// ---- conversation.v1 fact builders ----
//
// Every builder fills every non-optional field of every message it touches:
// the store's validation invariant refuses a zero-value placeholder, so a
// helper that left one unset would test the refusal path by accident.

func agentID(value string) *conversationv1.AgentId {
	return &conversationv1.AgentId{Value: value}
}

func activityID(value string) *conversationv1.AgentActivityId {
	return &conversationv1.AgentActivityId{Value: value}
}

func startedAt(atMS int64) *conversationv1.AgentActivityStartedAt {
	return &conversationv1.AgentActivityStartedAt{AtMs: atMS}
}

// responseFrame is the suite's ordinary `update` frame: one settled response
// whose markdown IS the line's label, so page assertions read as text.
func responseFrame(agent, actID, markdown string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{
		AgentId: agentID(agent),
		Result: &conversationv1.AgentFrame_Update{
			Update: &conversationv1.AgentUpdate{
				Update: &conversationv1.AgentUpdate_Activity{
					Activity: &conversationv1.AgentActivity{
						ActivityId: activityID(actID),
						Item: &conversationv1.AgentActivity_Response{
							Response: &conversationv1.AgentResponse{
								Result: &conversationv1.AgentResponse_Success{
									Success: &conversationv1.AgentResponseSuccess{
										Prose: &conversationv1.AgentResponseProse{Markdown: markdown},
										Authorship: &conversationv1.AgentResponseSuccess_FromModel{
											FromModel: &conversationv1.AgentResponseFromModel{},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func bashCommand(line string) *conversationv1.AgentBashCommand {
	return &conversationv1.AgentBashCommand{
		Line: line,
		Sandbox: &conversationv1.AgentBashCommand_Sandboxed{
			Sandboxed: &conversationv1.AgentBashSandboxed{},
		},
	}
}

// bashStart is a detached run's opening frame.
func bashStart(line string, at int64) *conversationv1.AgentBash {
	return &conversationv1.AgentBash{
		Result: &conversationv1.AgentBash_Start{
			Start: &conversationv1.AgentBashStart{
				Command:   bashCommand(line),
				StartedAt: startedAt(at),
			},
		},
	}
}

// bashTail is a detached run's rendered tail — what the sidecar writes as it
// copies the spool, one row the run's every write supersedes (owner ruling
// 2026-09-23: output beyond what is rendered is not stored).
func bashTail(text string) *conversationv1.AgentBash {
	return &conversationv1.AgentBash{
		Result: &conversationv1.AgentBash_Tail{Tail: &conversationv1.AgentBashTail{Text: text}},
	}
}

// bashSuccess is a detached run's terminal frame.
func bashSuccess(line string, exitCode int32) *conversationv1.AgentBash {
	return &conversationv1.AgentBash{
		Result: &conversationv1.AgentBash_Success{
			Success: &conversationv1.AgentBashSuccess{
				Command: bashCommand(line),
				Outcome: &conversationv1.AgentBashSuccess_Completed{
					Completed: &conversationv1.AgentBashCompleted{
						Output: &conversationv1.AgentBashOutput{
							Form: &conversationv1.AgentBashOutput_Text{
								Text: &conversationv1.AgentBashOutputText{
									Stdout: "ok\n",
									Stderr: "",
									Extent: &conversationv1.AgentBashOutputText_Whole{
										Whole: &conversationv1.AgentBashOutputWhole{},
									},
								},
							},
						},
						Termination: &conversationv1.AgentBashTermination{
							How: &conversationv1.AgentBashTermination_Exited{
								Exited: &conversationv1.AgentBashExited{Code: exitCode},
							},
						},
					},
				},
			},
		},
	}
}

// ---- store.v1 envelope builders ----

func frameItem(f *conversationv1.AgentFrame) *storev1.StoreAgentItem {
	return &storev1.StoreAgentItem{Item: &storev1.StoreAgentItem_AgentFrame{AgentFrame: f}}
}

// frameLine makes an agent's frame a page line of that agent's own book.
func frameLine(topLevel *conversationv1.AgentId, f *conversationv1.AgentFrame) *storev1.StoreAgentUpdate {
	return &storev1.StoreAgentUpdate{
		TopLevel: topLevel,
		AgentInfo: &storev1.StoreAgentUpdate_ServeableFrame{
			ServeableFrame: &storev1.StorePageLine{
				Book:      &storev1.StorePageLine_PageAgentId{PageAgentId: f.GetAgentId()},
				AgentItem: frameItem(f),
			},
		},
	}
}

// bashRun wraps a detached shell run's frame with the unit id that announced
// it. Structurally never a page line.
func bashRun(runActID string, frame *conversationv1.AgentBash) *storev1.StoreAgentUpdate {
	return &storev1.StoreAgentUpdate{
		AgentInfo: &storev1.StoreAgentUpdate_Bash{
			Bash: &storev1.StoreAgentBash{
				Run:   activityID(runActID),
				Frame: frame,
			},
		},
	}
}

func cursorState(fileID, path string, offset int64, carry []byte) *storev1.CursorState {
	return &storev1.CursorState{
		FileId:     fileID,
		Path:       path,
		Offset:     offset,
		Carry:      carry,
		Conversion: currentConversion(),
	}
}

// ---- read-side call helpers ----

// callContext bounds one test's rpcs.
func callContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	t.Cleanup(cancel)
	return ctx
}

// openSession opens a reading session: the repaint when knownThrough is nil,
// the catch-up from it otherwise.
func openSession(ctx context.Context, t *testing.T, cli storev1connect.ShimStoreClient, agent string, knownThrough *storev1.StoreItemPointer) *storev1.OpenAgentSessionSuccess {
	t.Helper()
	req := &storev1.OpenAgentSessionRequest{Agent: agentID(agent)}
	if knownThrough != nil {
		req.Opening = &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: knownThrough}
	}
	resp, err := cli.OpenAgentSession(ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("OpenAgentSession transport error: %v", err)
	}
	success := resp.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("OpenAgentSession answered %v, want its success arm", resp.Msg)
	}
	return success
}

// sidecarCursors is every cursor the store holds.
func sidecarCursors(ctx context.Context, t *testing.T, cli storev1connect.ShimStoreClient) []*storev1.CursorState {
	t.Helper()
	resp, err := cli.GetSidecarCursors(ctx, connect.NewRequest(&storev1.GetSidecarCursorsRequest{}))
	if err != nil {
		t.Fatalf("GetSidecarCursors transport error: %v", err)
	}
	success := resp.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("GetSidecarCursors answered %v, want its success arm", resp.Msg)
	}
	return success.GetCursors()
}

// tail is one open server stream plus the cancellation that ends it.
//
// A STANDING TAIL IS ENDED BY CANCELLING IT, NEVER BY Close ALONE. A Connect
// client's Close DRAINS the response body, and a book's stream never ends on
// its own — so a bare Close would block until the caller's own deadline, which
// is exactly what a real consumer must avoid too. Every tail therefore gets
// its own child context, and Close cancels it first.
type tail[T any] struct {
	*connect.ServerStreamForClient[T]
	cancel context.CancelFunc
	// label reduces one frame to what tests assert on.
	label func(*T) string
}

// Close ends the tail. The cancellation the harness itself issued is not a
// failure to report; anything else is.
func (w *tail[T]) Close() error {
	w.cancel()
	err := w.ServerStreamForClient.Close()
	if err == nil || errors.Is(err, context.Canceled) || connect.CodeOf(err) == connect.CodeCanceled {
		return nil
	}
	return err
}

// openTail opens a stream through CALL and closes it with the test.
func openTail[T any](ctx context.Context, t *testing.T, label func(*T) string, call func(context.Context) (*connect.ServerStreamForClient[T], error)) *tail[T] {
	t.Helper()
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := call(streamCtx)
	if err != nil {
		cancel()
		t.Fatalf("opening the stream: %v", err)
	}
	w := &tail[T]{ServerStreamForClient: stream, cancel: cancel, label: label}
	t.Cleanup(func() { testclose.OrFail(t, w) })
	return w
}

// watchBook opens the tail for a book's token. A retirement's label never
// equals a line's.
func watchBook(ctx context.Context, t *testing.T, cli storev1connect.ShimStoreClient, token *storev1.AgentSessionToken) *tail[storev1.WatchAgentSessionResponse] {
	t.Helper()
	return openTail(ctx, t, func(m *storev1.WatchAgentSessionResponse) string {
		if retired := m.GetRetired(); retired != nil {
			return "retired:" + lineText(retired.GetLine())
		}
		return lineText(m.GetLine().GetLine())
	}, func(ctx context.Context) (*connect.ServerStreamForClient[storev1.WatchAgentSessionResponse], error) {
		return cli.WatchAgentSession(ctx, connect.NewRequest(&storev1.WatchAgentSessionRequest{Watch: token}))
	})
}

// watchBashRun opens the tail for one run. Unlike a book's, it has a NATURAL
// END, the run's terminal.
func watchBashRun(ctx context.Context, t *testing.T, cli storev1connect.ShimStoreClient, run string) *tail[storev1.WatchBashRunResponse] {
	t.Helper()
	return openTail(ctx, t, func(m *storev1.WatchBashRunResponse) string { return bashRowText(m.GetRow()) },
		func(ctx context.Context) (*connect.ServerStreamForClient[storev1.WatchBashRunResponse], error) {
			return cli.WatchBashRun(ctx, connect.NewRequest(&storev1.WatchBashRunRequest{Run: activityID(run)}))
		})
}

// receive reads the tail's next frames until it holds WANT of them, or, with
// no WANT, until the stream ends. It answers their labels and what ended the
// stream. The stream's own delivery is the synchronization primitive: there is
// no polling and no sleeping anywhere in this path.
func (w *tail[T]) receive(t *testing.T, want int) (labels []string, ended bool, err error) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for want == 0 || len(labels) < want {
			if !w.Receive() {
				ended, err = true, w.Err()
				return
			}
			labels = append(labels, w.label(w.Msg()))
		}
	}()
	select {
	case <-done:
		return labels, ended, err
	case <-time.After(streamTimeout):
		t.Fatalf("the stream neither delivered %d frames nor ended within %s", want, streamTimeout)
		return nil, false, nil
	}
}

// next answers the labels of the tail's next N frames, failing on a stream
// that ends short of them.
func (w *tail[T]) next(t *testing.T, n int) []string {
	t.Helper()
	labels, ended, err := w.receive(t, n)
	if ended {
		t.Fatalf("the stream ended after %d of %d frames %v: %v", len(labels), n, labels, err)
	}
	return labels
}

// awaitEnd reads the tail to its end, answering the labels left and the
// error it ended with. A stream that never ends fails the test rather than
// hanging the suite.
func (w *tail[T]) awaitEnd(t *testing.T) ([]string, error) {
	t.Helper()
	labels, _, err := w.receive(t, 0)
	return labels, err
}

// ---- labels ----

// lineText is one page line's label, as responseFrame gave it.
func lineText(line *storev1.StorePageLine) string {
	return line.GetAgentItem().GetAgentFrame().GetUpdate().GetActivity().GetResponse().GetSuccess().GetProse().GetMarkdown()
}

// bashRowText reduces one run row to the arm it carries.
func bashRowText(row *storev1.StoreAgentBash) string {
	frame := row.GetFrame()
	switch {
	case frame.GetStart() != nil:
		return "start:" + frame.GetStart().GetCommand().GetLine()
	case frame.GetTail() != nil:
		return "tail:" + frame.GetTail().GetText()
	case frame.GetSuccess() != nil:
		return "success"
	default:
		return fmt.Sprintf("an unexpected row: %v", row)
	}
}

// pageTexts is an opened page's labels, newest first.
func pageTexts(page *storev1.AgentSessionPage) []string {
	out := make([]string, 0, len(page.GetLines()))
	for _, at := range page.GetLines() {
		out = append(out, lineText(at.GetLine()))
	}
	return out
}

func assertTexts(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %d lines %q, want %d lines %q", what, len(got), got, len(want), want)
	}
}
