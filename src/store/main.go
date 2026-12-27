// Command shim-store is the Zettel record store: a singleton,
// launchd-managed service that owns the SQLite database and serves
// store.v1.ShimStore over a unix domain socket with Connect, and its
// read-only face, storeread.v1.StoreRead, over a second one. The daemon's
// relationship with the store is read-only: it dials the second socket alone,
// where no producer verb is served.
//
// Flags (every path is injectable, which is what lets a test point the whole
// stack at a temp dir):
//
//	--socket        UDS path to serve on   (env ZETTEL_STORE_SOCKET, else …/sock/store.sock)
//	--read-socket   UDS path to serve the read-only face on (beside --socket: …/store-read.sock)
//	--db            SQLite database path                          (…/store/events.db)
//	--log           size-capped rotating log file (…/log/shim-store.log)
//	--pprof         OPT-IN local-only profiling surface           (env ZETTEL_STORE_PPROF_ADDR)
//	--metrics-root  ALWAYS-ON metrics surface root (empty = off; the plist passes it)
//	--watch-buffer  per-subscriber watch frame buffer             (8192)
//
// THERE IS NO HEALTH MODE. The old -health-check/-health-request-id/
// -health-timeout trio died with the dial protocol: the store has no health
// verb by design, and agent-shim-doctor probes the Connect endpoints directly.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/logging"
	"zettel/shim-store/internal/server"

	sharedlogging "zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/pprofsurface"
	"zettel/logging/storesocket"
	"zettel/logging/zettelhome"
)

// shutdownGrace bounds the orderly drain: standing watches are ended first, so
// what remains is in-flight unary work.
const shutdownGrace = 5 * time.Second

// pprofBootFailureGrace bounds how long a FAILED boot holds an ENABLED
// profiling surface open.
//
// A surface that dies with the failure it was opened to explain never served
// its purpose: the boot order puts it ahead of the database precisely so a boot
// that cannot get past the database is diagnosable, and a store that exits in
// the same millisecond is not. So a failed boot keeps the surface serving until
// it has answered a request, or until this grace expires — never longer, and
// never at all unless an operator asked for the surface by name.
const pprofBootFailureGrace = 5 * time.Second

func main() {
	opts, err := parseOptions(os.Args[1:], os.Getenv)
	switch {
	case isBootstrapError(err):
		reportFatal(err, os.Stderr)
		os.Exit(1)
	case errors.Is(err, flag.ErrHelp):
		os.Exit(0)
	case err != nil:
		// The flag set has already said what it refused, beside its usage.
		os.Exit(2)
	}

	if err := run(opts.socket, opts.readSocket, opts.holder, opts.db, opts.log, opts.pprof, opts.metricsRoot, opts.watchBuffer); err != nil {
		reportFatal(err, os.Stderr)
		os.Exit(1)
	}
}

// options are what one command line and one environment resolve to, a field
// per flag.
type options struct {
	socket, readSocket, holder, db, log, pprof, metricsRoot string
	watchBuffer                                             int
}

// parseOptions reads the store's flags from args, taking the defaults the
// environment names from getenv. It is main's whole reading of the command
// line and the environment, so which of the two wins is tested without a
// process.
//
// AN EXPLICIT FLAG ALWAYS BEATS THE ENVIRONMENT, because a variable only ever
// supplies a flag's default value.
//
// A home that cannot be resolved is a bootstrap error. A command line the flag
// set refuses is returned after the flag set has written its complaint and the
// usage to stderr, and -h is flag.ErrHelp.
func parseOptions(args []string, getenv func(string) string) (options, error) {
	zettel, err := zettelhome.ResolveWith(getenv)
	if err != nil {
		return options{}, bootstrapError{err}
	}
	var opts options
	flags := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	flags.StringVar(&opts.socket, "socket", envStr(getenv, server.EnvSocket, zettel.Socket("store.sock")), "UDS path to serve store.v1.ShimStore on; defaults to $"+server.EnvSocket+" when set")
	flags.StringVar(&opts.db, "db", filepath.Join(zettel.Store(), "events.db"), "SQLite database path")
	flags.StringVar(&opts.log, "log", filepath.Join(zettel.Log(), "shim-store.log"), "log file path (size-capped, rotated into N generations)")
	flags.StringVar(&opts.pprof, "pprof", envStr(getenv, pprofEnvAddr, ""), "OPT-IN Go profiling surface: a unix socket path, or an explicitly loopback host:port (127.0.0.1:6061). Empty = OFF, which is the default; there is no always-on listener. The resolved surface is named in the store.pprof.enabled record at startup")
	flags.StringVar(&opts.metricsRoot, "metrics-root", "", "ALWAYS-ON metrics surface root: the store listens on an ephemeral loopback port and advertises it in targets/store.json under it. Empty = OFF; the launchd plist passes it")
	flags.IntVar(&opts.watchBuffer, "watch-buffer", server.DefaultWatchBuffer, "per-subscriber WatchAgentSession frame buffer; a subscriber that overflows it is ended and must re-open")
	flags.StringVar(&opts.holder, "holder", "", "the socket holder's control socket: the store takes both its listeners from it instead of binding them, so its sockets outlive every restart. Empty = the store binds its own sockets (a test harness's private store)")
	flags.StringVar(&opts.readSocket, "read-socket", "", "UDS path to serve storeread.v1.StoreRead, the read-only face, on; empty = beside --socket (store.sock → store-read.sock), which is where the daemon dials it")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if opts.readSocket == "" {
		opts.readSocket = storesocket.ReadPath(opts.socket)
	}
	return opts, nil
}

// reportFatal writes only bootstrap failures because all post-bootstrap errors
// have already reached the canonical logger and its stderr sink.
func reportFatal(err error, stderr io.Writer) {
	if !isBootstrapError(err) {
		return
	}
	payload, encodeErr := json.Marshal(map[string]any{
		"timestamp": sharedlogging.Timestamp(time.Now()),
		"runtime":   "store", "pid": os.Getpid(), "level": "error", "verbosity": "normal",
		"operation": "store.bootstrap", "message": "shim-store bootstrap failed",
		"context": map[string]any{"error": err.Error()},
	})
	if encodeErr != nil {
		panic(fmt.Sprintf("shim-store bootstrap log encode failed: %v", encodeErr))
	}
	if _, writeErr := stderr.Write(append(payload, '\n')); writeErr != nil {
		panic(fmt.Sprintf("shim-store bootstrap log write failed: %v", writeErr))
	}
}

// run wires up logging, the profiling surface, the database and the server,
// then blocks until a termination signal or a fatal serve error. Factored out
// of main so its wiring is exercised with temp paths in tests.
func run(socketPath, readSocketPath, holderPath, dbPath, logPath, pprofAddr, metricsRoot string, watchBuffer int) (err error) {
	log, closeLog, err := openLogger(socketPath, dbPath, logPath)
	if err != nil {
		return err
	}
	defer closeLog()
	defer logProcessExit(log, &err)
	reportBuild(log, defaultBuildReportDeps())
	return runWithLogger(socketPath, readSocketPath, holderPath, dbPath, pprofAddr, metricsRoot, watchBuffer, clock.System{}, log)
}

// bindListeners is storeListeners, reached through a variable so a test can
// deliver a signal at the instant the sockets are bound.
var bindListeners = storeListeners

// runWithLogger owns errors that reach the process orchestration after logging
// is available. db.Open and server.Listen retain their lower-layer ownership.
// CLK counts the hold of a failed boot's profiling surface and the drain's grace.
func runWithLogger(socketPath, readSocketPath, holderPath, dbPath, pprofAddr, metricsRoot string, watchBuffer int, clk clock.Source, log *logging.Logger) (err error) {
	// OPENED BEFORE THE DATABASE, so a store wedged recreating its schema or
	// on a cold-cache first read of a large database is still profilable.
	pprofSurface, err := openPprofSurface(pprofAddr, log)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := pprofSurface.Close(); closeErr != nil {
			log.Log(logging.Fields{Operation: "store.pprof.close", Level: "error"}, "closing pprof surface failed: {cause}", logging.Values{"cause": closeErr.Error()})
		}
	}()
	// THE METRICS SURFACE opens beside it and advertises at once: launchd
	// never runs two stores, so this process owns the role from boot.
	metricsSurface, err := openMetricsSurface(metricsRoot, dbPath, log)
	if err != nil {
		return err
	}
	// CLOSED ONCE, by whichever of its two defers runs first: this one on a
	// boot that fails before the database opens, the one below otherwise.
	closeMetrics := sync.OnceFunc(func() { closeMetricsSurface(metricsSurface, log) })
	defer closeMetrics()
	// RUNTIME PROFILING is armed beside the surface: a session the collector
	// opens (tools/diagnose/profile-zettel.sh) starts it on SIGWINCH without a restart.
	stopProfiling, err := startRuntimeProfiling(log, os.Getenv)
	if err != nil {
		return err
	}
	defer stopProfiling()
	// Registered AFTER the close above, so it runs BEFORE it: the surface is
	// still listening while a failed boot is held open to be profiled.
	defer func() {
		if err != nil {
			holdPprofForDiagnosis(pprofSurface, clk, log)
		}
	}()

	// THE SIGNAL HANDLER IS INSTALLED BEFORE ANYTHING IS BINDABLE OR OPENABLE.
	//
	// Installed after Listen, there was a window in which the socket already
	// ACCEPTED — the kernel queues connections from the listen(2) call onward,
	// so a supervisor or a test that waits for the socket sees a ready store —
	// while SIGTERM still had its default disposition and killed the process
	// outright. The listener never closed, so the socket file survived, and the
	// successor met a corpse it had to reclaim. Notify is cheap and the channel
	// is buffered, so a signal arriving during db.Open or Listen simply waits
	// there and is answered by the select below the moment serving starts.
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigc)

	// ONE STORE PER DATABASE, held by the kernel before the database opens:
	// with its sockets owned by a holder, a live socket path no longer tells
	// one store from another, so the database's own lock does.
	release, err := lockDatabase(dbPath, log)
	if err != nil {
		return err
	}
	defer release()

	database, err := db.Open(dbPath, log.With(logging.Fields{Component: "db"}))
	if err != nil {
		return err
	}
	defer joinClose(&err, database.Close)
	// THE CROSS-SESSION MESSAGE COUNT is read from the database it counts, so
	// it is served from the moment the database is open.
	if err := registerPeerMessages(metricsSurface, database, log); err != nil {
		return err
	}
	if err := registerDatabaseMetrics(metricsSurface, database, log); err != nil {
		return err
	}
	rewriteMetrics, err := registerRewriteMetrics(metricsSurface, log)
	if err != nil {
		return err
	}
	// THE METRICS SURFACE CLOSES BEFORE THE DATABASE. Its close pushes every
	// series one last time and ends the scrapes it serves, and the
	// cross-session message count is read from this database; closed after
	// it, the last push read a closed database and recorded
	// `store.metrics.peer-messages` "sql: database is closed" at ERROR on an
	// orderly shutdown (2026-11-15). Deferred after database.Close's, so it
	// runs first.
	defer closeMetrics()

	// THE LEDGER SWEEP RUNS FOR AS LONG AS THE STORE SERVES, AND STOPS BEFORE
	// THE DATABASE CLOSES. Its defer is registered AFTER database.Close's, so
	// it runs first: a sweep batch still in flight against a closed handle
	// would be a storage error on a perfectly orderly shutdown. It writes
	// through the same serialized write slot every producer's batch does, one
	// bounded batch at a time, so it can delay a producer by one batch and
	// never by a whole sweep.
	defer startJob(func(ctx context.Context) { database.SweepWriteLedger(ctx, db.DefaultLedgerSweepInterval) })()

	// THE CHECKPOINT JOB RUNS BESIDE THE SWEEP, AND STOPS BEFORE THE DATABASE
	// CLOSES for the same reason. The write connection has no autocheckpoint,
	// so this job is what folds the WAL back into the database while the store
	// serves, beside the copies a rewrite of the file makes. It copies beside the writer, except for one short
	// copy when the log has passed its bound (internal/db/checkpoint.go).
	defer startJob(func(ctx context.Context) { database.RunCheckpoints(ctx, db.CheckpointPolicy{}) })()

	// THE TEXT OF AN OPEN BLOCK IS IN MEMORY, and this job writes it into its row
	// while the block stays open. What it has not written yet is written as the
	// store goes, once the job has stopped and before the database closes: both
	// servers are down by then, so no more text arrives.
	defer joinClose(&err, func() error { return flushOpenText(clk, database.FlushOpenText) })
	defer startJob(database.RunOpenTextWrites)()

	// THE REWRITE JOB STOPS FIRST of them all. A rewrite that is stopped puts the
	// store back on its file, and then the open blocks' texts are written and the
	// others end as on any other shutdown. Its error means that this process can
	// no longer serve the database, which awaitEnd ends the store on.
	rewrites, stopRewrites := startRewrites(database, rewriteMetrics.observe)
	defer joinClose(&err, stopRewrites)

	// THE READ-ONLY FACE ON A SOCKET OF ITS OWN, from a server holding only
	// the database's read-only face: a client there reaches no producer verb
	// whatever it sends, which is how the daemon's relationship with the store
	// stays read-only.
	readLog := log.With(logging.Fields{Component: "read-server"})
	ln, readLn, err := bindListeners(holderPath, socketPath, readSocketPath, log, readLog)
	if err != nil {
		return err
	}
	srv := server.New(database, log.With(logging.Fields{Component: "server"}), watchBuffer)
	readSrv := server.NewRead(database.ReadOnly(), readLog)
	if err := registerRequestMetrics(metricsSurface, srv, readSrv, log); err != nil {
		return err
	}

	// BOTH SERVERS SEND THEIR END HERE, and the store stands or falls as one:
	// either one ending (a signal, a serve error, or a database that can no
	// longer be served) shuts the other down too, so no store is left serving one
	// face without the other.
	errc := make(chan error, 2)
	go func() { errc <- srv.Serve(ln) }()
	go func() { errc <- readSrv.Serve(readLn) }()

	first, unusable := awaitEnd(sigc, errc, rewrites, log)
	ctx, cancel := clk.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if shutdownErr := errors.Join(srv.Shutdown(ctx), readSrv.Shutdown(ctx)); shutdownErr != nil {
		return errors.Join(unusable, servingFailure(first), shutdownErr)
	}
	// Serve returns http.ErrServerClosed once the drain completes; that is the
	// orderly outcome and is not an error.
	ended := errors.Join(unusable, servingFailure(first))
	remaining := 2
	if first != nil {
		remaining = 1
	}
	for range remaining {
		ended = errors.Join(ended, servingFailure(<-errc))
	}
	return ended
}

// servingFailure is a server's end as a failure: nil for none and for the
// orderly http.ErrServerClosed.
func servingFailure(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// startJob runs one of the store's jobs for as long as the store serves. The
// function it returns ends the job and waits for it to be done; deferred after
// the database's close, it runs before it.
func startJob(job func(ctx context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		job(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// flushOpenTextTimeout bounds the write of the open blocks' texts as the store
// goes: one commit of a few rows. MEASURED 2026-12-23 11:00-18:00 on the live
// store, whose log records every write batch over 250ms: the slowest one held
// the write slot 684ms. The bound is 2.9 times that, and inside what is left of
// the 20s launchd gives the store to stop, after shutdownGrace. A flush that
// runs it out loses at most the text since the job's last write, which the
// shim is asked for again.
const flushOpenTextTimeout = 2 * time.Second

func flushOpenText(clk clock.Source, flush func(ctx context.Context) error) error {
	ctx, cancel := clk.WithTimeout(context.Background(), flushOpenTextTimeout)
	defer cancel()
	if err := flush(ctx); err != nil {
		return fmt.Errorf("writing the open blocks' texts as the store stops, bounded at %s: %w", flushOpenTextTimeout, err)
	}
	return nil
}

// joinClose runs a deferred close and joins its failure onto the run's result,
// so a store whose database failed to close never reports a clean exit. The
// closer owns the failure's record (db.Close logs its own error with the pool
// it was closing); this only carries the error to logProcessExit and the exit
// status.
func joinClose(err *error, close func() error) {
	if closeErr := close(); closeErr != nil {
		*err = errors.Join(*err, closeErr)
	}
}

// pprofEnvAddr is the environment variable the profiling surface's address
// defaults from. Unset or empty means the capability is OFF, the shipped state.
//
// It is the store's own rather than the daemon's or the sidecar's: these
// services are long-lived on one machine, and a shared variable would silently
// open several profiling listeners, the second of which would fail to bind the
// first's socket, whenever an operator meant to profile just one of them.
const pprofEnvAddr = "ZETTEL_STORE_PPROF_ADDR"

// openPprofSurface binds the opt-in profiling surface and records the decision
// either way.
//
// BOTH OUTCOMES ARE LOGGED. "Off" is the shipped state and must be
// distinguishable from "on but nobody can find the address", and an enabled
// surface is only usable if its record names the exact socket or port a
// `go tool pprof` invocation should target. A configured surface that cannot
// bind is a hard error: an operator who asked for profiles and silently got
// none is the failure this addition exists to end.
func openPprofSurface(addr string, log *logging.Logger) (*pprofsurface.Surface, error) {
	surface, err := pprofsurface.Open(addr)
	if err != nil {
		return nil, err
	}
	if surface == nil {
		log.LogVerbose(logging.Fields{Operation: "store.pprof.disabled", Level: "debug"},
			"Go profiling surface is off env={env} flag=--pprof", logging.Values{"env": pprofEnvAddr})
		return nil, nil
	}
	log.Log(logging.Fields{Operation: "store.pprof.enabled", Level: "warn", Socket: surface.Address()},
		"Go profiling surface is LISTENING; it exposes goroutine stacks, the command line and heap contents network={network} address={address} url={url} env={env}",
		logging.Values{"network": surface.Network(), "address": surface.Address(), "url": surface.URL(), "env": pprofEnvAddr})
	go func() {
		if serveErr := surface.Serve(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Log(logging.Fields{Operation: "store.pprof.serve", Level: "error"}, "pprof surface serve ended: {cause}", logging.Values{"cause": serveErr.Error()})
		}
	}()
	return surface, nil
}

// holdPprofForDiagnosis keeps an enabled profiling surface serving after the
// boot failed, until it has answered a request or the grace expires.
//
// IT IS A NO-OP WHEN THE SURFACE IS OFF, which is the shipped state: an
// ordinary failed boot still exits at once. Only an operator who asked for
// profiles by name pays this wait, and it is what makes the surface's
// before-the-database boot order mean anything.
func holdPprofForDiagnosis(surface *pprofsurface.Surface, clk clock.Source, log *logging.Logger) {
	if surface == nil {
		log.LogVerbose(logging.Fields{Operation: "store.pprof.hold", Level: "debug"},
			"the boot failed with no profiling surface to hold open", nil)
		return
	}
	log.Log(logging.Fields{Operation: "store.pprof.hold", Level: "warn", Socket: surface.Address()},
		"the boot failed; holding the profiling surface open so it can be profiled url={url} grace_ms={grace_ms}", logging.Values{"url": surface.URL(), "grace_ms": pprofBootFailureGrace.Milliseconds()})
	expired := clk.NewTimer(pprofBootFailureGrace)
	defer expired.Stop()
	select {
	case <-surface.Served():
		log.Log(logging.Fields{Operation: "store.pprof.hold", Level: "warn", Socket: surface.Address()},
			"the failed boot was profiled; exiting", nil)
	case <-expired.C:
		log.Log(logging.Fields{Operation: "store.pprof.hold", Level: "warn", Socket: surface.Address()},
			"nobody profiled the failed boot within the grace; exiting grace_ms={grace_ms}", logging.Values{"grace_ms": pprofBootFailureGrace.Milliseconds()})
	}
}

// envStr returns the environment variable's value, or def when it is unset or
// empty. $ZETTEL_STORE_SOCKET is --socket's default through it, so a test
// harness points every participant at a private store without editing a command
// line.
func envStr(getenv func(string) string, name, def string) string {
	if v := getenv(name); v != "" {
		return v
	}
	return def
}

// logProcessExit is shim-store's one deferred exit trace: whatever caused
// runWithLogger to return — a clean signal-driven shutdown, a runtime failure,
// or a panic — is the last record this process writes, so a truncated log still
// names why the process is gone.
//
// It re-panics after logging rather than recovering: a panic here is an
// invariant violation (server.New's nil-dependency guard, for instance), and
// this trace exists to narrate the crash, not to turn it into a normal exit.
func logProcessExit(log *logging.Logger, err *error) {
	if r := recover(); r != nil {
		log.Log(logging.Fields{Operation: "exit", Level: "error"}, "shim-store exiting: panic: {panic}", logging.Values{"panic": fmt.Sprint(r)})
		panic(r)
	}
	if *err != nil {
		log.Log(logging.Fields{Operation: "exit", Level: "error"}, "shim-store exiting: {cause}", logging.Values{"cause": (*err).Error()})
		return
	}
	log.Log(logging.Fields{Operation: "exit"}, "shim-store exiting cleanly", nil)
}

// openLogger creates shim-store's only persistent diagnostic sink. Directory
// and file-open failures occur before that sink exists and are bootstrap-only.
//
// IT CREATES ONLY ITS OWN DIRECTORY. Pre-creating the database's and the
// socket's directories here would move their failures ahead of the profiling
// surface, which is the one thing the boot order exists to prevent: an
// unopenable --db has to fail at db.Open, with pprof already serving. Each of
// those paths is created by the layer that owns it (db.OpenWithOptions,
// server.Listen).
func openLogger(socketPath, dbPath, logPath string) (*logging.Logger, func(), error) {
	selection, err := sharedlogging.SelectLevel(os.Getenv("ZETTEL_LOG_LEVEL"),
		os.Getenv(sharedlogging.UntilEnvironment), time.Now())
	if err != nil {
		return nil, nil, bootstrapError{err}
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return nil, nil, bootstrapError{fmt.Errorf("creating dir for %q: %w", logPath, err)}
	}
	// WARN AND ERROR RECORDS GO TO THEIR OWN FILE (zettel/logging
	// warnings.go), each file rotated and aged on its own.
	lf, err := sharedlogging.OpenRotatingPair(logPath, sharedlogging.DefaultCapBytes, sharedlogging.DefaultBackups)
	if err != nil {
		return nil, nil, bootstrapError{fmt.Errorf("opening log %q: %w", logPath, err)}
	}
	log := logging.NewDurableOnlyWindow(lf, os.Stderr, sharedlogging.NewWindow(selection, time.Now))
	log = log.With(logging.Fields{Component: "store", DatabasePath: dbPath, Socket: socketPath})
	log.NoteLevelSelection(selection)
	stopExpiringLog := sharedlogging.StartExpiring(lf.Log, reportLogExpiry(log, logPath))
	stopExpiringWarnings := sharedlogging.StartExpiring(lf.Warnings, reportLogExpiry(log, sharedlogging.WarningsPath(logPath)))
	return log, func() {
		stopExpiringLog()
		stopExpiringWarnings()
		sharedlogging.CloseReporting(os.Stderr, "shim-store", lf.Close)
	}, nil
}

// reportLogExpiry records one hourly aging of the store's own log
// (zettel/logging retention.go): a failure at error, and anything it rolled
// or removed at info. A pass that found nothing to age writes nothing.
func reportLogExpiry(log *logging.Logger, logPath string) func(sharedlogging.ExpireResult, error) {
	return func(result sharedlogging.ExpireResult, err error) {
		log.RecordRolls()
		if err != nil {
			log.Log(logging.Fields{Operation: "store.log.retention_failed", Level: "error", Path: logPath, ErrorCause: err.Error()},
				"the store's log could not be aged by the {retention} retention: {cause}", logging.Values{"retention": sharedlogging.DefaultRetention.String(), "cause": err.Error()})
			return
		}
		if !result.Changed() {
			return
		}
		log.Log(logging.Fields{Operation: "store.log.retention", Path: logPath},
			"aged the store's log by the {retention} retention: rolled_current={rolled_current} removed={removed} {removed_files}",
			logging.Values{"retention": sharedlogging.DefaultRetention.String(), "rolled_current": result.RolledCurrent, "removed": len(result.Removed), "removed_files": result.Removed})
	}
}

// bootstrapError marks the only failures that may be reported before the
// canonical logger exists.
type bootstrapError struct{ err error }

func (e bootstrapError) Error() string { return e.err.Error() }

func isBootstrapError(err error) bool {
	var target bootstrapError
	return errors.As(err, &target)
}
