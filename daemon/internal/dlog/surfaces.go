package dlog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zettel/daemon/internal/dirpath"
	"zettel/daemon/internal/inflight"
	"zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/logsite"
	"zettel/logging/repeats"

	"golang.org/x/sys/unix"
)

// scanInterval is how often the periodic cap scan runs. The daemon's own
// writes are capped synchronously; this scan exists for the bytes the shim
// writes straight to the same inode through inherited fd 3, which the daemon
// never sees go by.
const scanInterval = 30 * time.Second

// surfaces is the Surfaces implementation: the run log, the one terminal
// mirror, and the per-workspace sink map that is this runtime's memory of
// which target each canonical link names.
type surfaces struct {
	runLog *runLog
	// logsDir is the state root's logs directory — the run log's own — and is
	// where every workspace sink's daemon-owned target is minted.
	logsDir string
	mirror  *mirror
	// stdio is the daemon's stdout and stderr when Emacs's detacher pointed
	// them at the stdio log, taken over so it rotates and ages like every
	// other daemon log; nil when they are anything else (see adoptStdio).
	stdio *stdioLog
	// retained are the directories besides logsDir the retention pass
	// prunes (RetainDirectory), under mu.
	retained []retainedDir
	// window is the process's live level: a level other than info reverts to
	// info by itself when its window ends (see admits).
	window *logging.Window
	pid    int
	now    func() time.Time
	// scheduler ends the window of a record's repeats (folding.go).
	scheduler clock.Scheduler

	// dirTurns and idTurns order the work on one directory's sinks, and on one
	// workspace's log files (turns.go).
	dirTurns turns
	idTurns  turns
	// onTurn is the tests' look at the turns: told each time a caller is about to
	// wait for the named one. nil outside a test.
	onTurn func(name string)

	// mu guards the fields below, and is held for map lookups and installs
	// ALONE: every record of every workspace takes it, so nothing under it
	// touches a file, the state database or another lock. The slow work on one
	// workspace's files is ordered by that workspace's turns (turns.go).
	mu sync.Mutex
	// lookup resolves a workspace directory to its daemon-minted
	// ids.WorkspaceID. It is bound once, after the state client is open, and
	// every workspace record's workspace_id and every minted sink name comes
	// from it. Unbound, a workspace sink cannot be resolved at all: the
	// surfaces REFUSE rather than attribute a record to a path-derived
	// stand-in.
	lookup     WorkspaceIDLookup
	workspaces map[string]*workspaceSinks
	// targets remembers each workspace sink's daemon-owned file for this
	// runtime's whole lifetime, so an EVICTED sink that is re-opened keeps
	// appending to the file the canonical link already names rather than
	// minting a second one and orphaning everything written before.
	targets map[string]string
	closed  bool

	// dropWarnOnce guards the ONE stderr warning that says workspace records
	// arriving after Close are being dropped.
	dropWarnOnce sync.Once
	// centralFallbacks are the workspace directories already reported as
	// unable to host a durable sink of their own. The report is made ONCE per
	// directory: the condition is a property of the workspace, not of the
	// record that met it, and a per-record report is the error flood this set
	// exists to prevent.
	centralFallbacks map[string]struct{}
	// clientCentral are the workspace directories whose FORWARDED CLIENT
	// RECORDS already went to the central sink because the directory is gone.
	// Its own set, not centralFallbacks: that report is DEBUG narration of
	// the daemon's own loggers, and a set shared with it would let a DEBUG
	// note swallow the one INFO this condition is owed. An entry is dropped
	// when the directory resolves again (a restored worktree), so a second
	// disappearance is stated afresh.
	clientCentral map[string]struct{}
	// detached are the workspace directories the daemon is REMOVING (or has
	// removed), by clean path: DetachDir adds one before the removal starts
	// and AttachDir drops it once a worktree is created there again. A sink
	// of a detached directory creates nothing inside it -- see DetachDir.
	detached map[string]struct{}
	// keys maps each cleaned SPELLING of a workspace directory to the sink key
	// it resolves to: dirpath.Canonical's answer, the on-disk spelling with
	// its case. Two spellings of one directory used to be two entries sharing
	// ONE canonical link on disk, so each one's records were appended to the
	// target the other had installed (realtest 7, 2026-09-24,
	// attribution-conflict). The canonicalization reads the directory tree, so
	// it is paid once per spelling and remembered here.
	keys map[string]string
	// canonical is dirpath.Canonical, injectable so a test can model a
	// case-folding volume.
	canonical func(string) (string, error)
	// stat and openSink are os.Stat and openSink, injectable so a test can hold
	// an open where it stands, or fail one.
	stat     func(string) (fs.FileInfo, error)
	openSink sinkOpener

	// counter is the bound record counter, read on every Warn and Error
	// record without taking mu, so the read never contends.
	counter atomic.Pointer[counterBox]
	// beforePrune is what every removal of log files runs first
	// (BindBeforePrune); nil when unbound.
	beforePrune atomic.Pointer[func(reason string)]

	scanEvery time.Duration
	// retainFirst and retainEvery schedule the retention pass (retention.go).
	retainFirst time.Duration
	retainEvery time.Duration
	stop        chan struct{}
	stopOnce    sync.Once
	scanDone    chan struct{}
	shimRolls   chan ShimRollRequest
}

// sinkOpener opens one workspace sink on disk (openSink).
type sinkOpener func(logsDir, workspaceDir, workspaceID, name, target string, linked bool) (*sink, error)

// workspaceSinks are one workspace's durable sinks, opened lazily: a
// workspace that never spawns a shim never grows a shim.log.
type workspaceSinks struct {
	dir string
	// id is the daemon-minted ids.WorkspaceID, the record's workspace_id and
	// the name of every target minted for this workspace.
	id string
	// dirHash is md5hex(dir)[:8], the kernel lock file's derivation, recorded
	// as ordinary evidence under workspace_dir_hash.
	dirHash string
	sinks   map[string]*sink
	// detached says the directory is being removed, so every sink this entry
	// opens from here on writes its target with no canonical link.
	detached bool
}

// OpenSurfaces opens the daemon's log surfaces under the state root's logs
// directory. ZETTEL_LOG_LEVEL governs both persistence and the terminal
// mirror; a level other than info holds only inside the window
// ZETTEL_LOG_LEVEL_UNTIL names, and an invalid setting is a boot failure.
// A level that was asked for and not honored, or honored until a window's
// end, is stated at info in the run log.
//
// The run log's open failure is returned here and is a BOOT FATAL for the
// caller: a daemon that cannot write its own narrative cannot report what it
// then does wrong.
//
// It also answers the process's live log threshold, shared by every logger the
// surfaces hand out, for the one owner that raises it while the daemon runs: a
// profiling session (zettel/logging/profiling).
func OpenSurfaces(runLog string) (Surfaces, *logging.Window, error) {
	sel, err := logging.SelectLevel(os.Getenv(LevelEnvironment), os.Getenv(logging.UntilEnvironment), time.Now())
	if err != nil {
		return nil, nil, err
	}
	window := logging.NewWindow(sel, time.Now)
	s, err := openSurfacesWindow(runLog, window, os.Stderr, mirrorsErrorsOnly(os.Stderr))
	if err != nil {
		return nil, nil, err
	}
	if message, ok := sel.Note(); ok {
		s.Global().Log(LevelInfo, levelWindowOperation, message, Context(sel.Context()))
	}
	if err := s.adoptStdio(os.Stderr, []int{1, 2}, unix.Dup2); err != nil {
		return nil, nil, errors.Join(err, s.Close())
	}
	return s, window, nil
}

// adoptStdio takes over the stdio log when std is it, and ages it at once: a
// stdio log that grew past the cap before this daemon is rolled at boot rather
// than an hour into the run.
func (s *surfaces) adoptStdio(std *os.File, fds []int, dup func(oldfd, newfd int) error) error {
	l, source, err := adoptStdio(s.logsDir, std, fds, dup)
	if err != nil {
		return fmt.Errorf("take over the daemon's stdio log (boot fatal): %w", err)
	}
	if l == nil && source.name != "" {
		s.Global().Warn("daemon.dlog.stdio_unrecognized", "the daemon's stderr is a file in the logs directory that is not the stdio log, so nothing caps or ages it", Context{
			"stdio_log": filepath.Join(s.logsDir, StdioLogName), "stderr": source.name,
		})
		return nil
	}
	if l == nil {
		s.Global().Debug("daemon.dlog.stdio_not_adopted", "the daemon's stderr is not the stdio log, so nothing takes it over", Context{
			"stdio_log": filepath.Join(s.logsDir, StdioLogName),
		})
		return nil
	}
	s.mu.Lock()
	s.stdio = l
	s.mu.Unlock()
	var pass retentionPass
	retainStdio(s, l, s.now(), &pass)
	s.Global().Info("daemon.dlog.stdio_adopted", "took over the stdio log so it rotates and ages like every other daemon log", Context{
		"stdio_log": l.path, "stderr_was": source.name, "rolled": pass.stdioRolled, "removed": pass.removed,
	})
	return nil
}

// mirrorsErrorsOnly answers whether F, the daemon's stderr, gets ERROR records
// alone: everything when F is a terminal (a character device: a pty, or
// /dev/null), only errors otherwise.
//
// THE FULL MIRROR IS FOR SOMEONE WATCHING. Detached by Emacs, the daemon's
// stderr is logs/daemon.stdio.log, a regular file, and mirroring every record
// there made it a second, never-rotated copy of all logging: 6 GB on
// 2026-10-19, growing about 280 MB a day, since 2026-09-27. The run log and the
// workspace sinks hold every record already. What stderr must still carry,
// watched or not, is a failure: a boot that refuses goes loud there, and Emacs
// reads that file back to say why a daemon died.
func mirrorsErrorsOnly(f *os.File) bool {
	info, err := f.Stat()
	return err != nil || info.Mode()&os.ModeCharDevice == 0
}

// openSurfaces is OpenSurfaces at one fixed level with the terminal injected,
// which is how the level filter and the mirror's decoupling are tested.
func openSurfaces(runLogPath, configuredLevel string, terminal interface{ Write([]byte) (int, error) }) (*surfaces, error) {
	level, err := parseLevel(configuredLevel)
	if err != nil {
		return nil, err
	}
	return openSurfacesWindow(runLogPath, logging.FixedWindow(level), terminal, false)
}

// openSurfacesWindow opens the surfaces on a live level window.
func openSurfacesWindow(runLogPath string, window *logging.Window, terminal interface{ Write([]byte) (int, error) }, errorsOnly bool) (*surfaces, error) {
	if window == nil {
		panic("dlog: nil level window")
	}
	rl, err := openRunLog(runLogPath, RunLogBackups)
	if err != nil {
		return nil, fmt.Errorf("open the daemon run log (boot fatal): %w", err)
	}
	s := &surfaces{
		runLog:      rl,
		logsDir:     filepath.Dir(runLogPath),
		mirror:      newMirror(terminal, mirrorDepth, errorsOnly),
		window:      window,
		pid:         os.Getpid(),
		now:         time.Now,
		scheduler:   clock.System{},
		workspaces:  make(map[string]*workspaceSinks),
		targets:     make(map[string]string),
		detached:    make(map[string]struct{}),
		keys:        make(map[string]string),
		canonical:   dirpath.Canonical,
		stat:        os.Stat,
		openSink:    openSink,
		scanEvery:   scanInterval,
		retainFirst: retentionFirst,
		retainEvery: retentionEvery,
		stop:        make(chan struct{}),
		scanDone:    make(chan struct{}),
		shimRolls:   make(chan ShimRollRequest, 128),
	}
	rl.foldRepeats(s)
	inflight.Standing(func() { s.scanLoop() })
	return s, nil
}

// BindWorkspaceIDs installs the minted-workspace-id lookup. The daemon calls
// it once the state client is open; until then only Global records are
// possible, because Workspace, ShimSink and ClientLog all need the id.
func (s *surfaces) BindWorkspaceIDs(lookup WorkspaceIDLookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lookup = lookup
}

// Global is the service logger, backed by the size-rotated run log. The
// state root layout names no second global file, so the run log IS the global
// sink. Only events with no conceptual workspace may use it.
func (s *surfaces) Global() Logger {
	return &logger{s: s, dest: s.runLog, runtime: RuntimeDaemon}
}

// ErrWorkspaceDirGone marks a resolve whose workspace directory does not
// exist. It is a sentinel, and not a test for fs.ErrNotExist on whatever
// resolve returned, because a sink open failing with ENOENT (a logs directory
// that went away) is a broken sink, not a vanished workspace: only the stat of
// the workspace directory itself may say "gone".
var ErrWorkspaceDirGone = errors.New("the workspace directory is gone")

// errSurfacesClosed is resolve's refusal once Close has run. It is a sentinel
// because Workspace has to tell "this daemon is shutting down" apart from
// every other resolution failure.
var errSurfacesClosed = errors.New("log surfaces are closed")

// droppedSink is the destination a workspace logger gets when the surfaces are
// ALREADY CLOSED: every record is discarded, and the first one says so on
// stderr. LOGGING MAY NEVER FAIL AN RPC -- a late request that arrives while
// the daemon tears down still has to reach its handler and get the handler's
// own typed answer, so a closed sink costs the record, never the answer.
type droppedSink struct{ s *surfaces }

func (d droppedSink) open(string) lineFile { return d }

func (droppedSink) folder() *repeats.Folder { return nil }

func (droppedSink) takeRolls() []logging.RollReport { return nil }

func (d droppedSink) write(line []byte) error {
	d.s.dropWarnOnce.Do(func() {
		fmt.Fprintf(os.Stderr,
			"Zettel daemon: LOG SURFACES CLOSED: workspace records arriving after Close are dropped\nfirst dropped record: %s",
			line)
	})
	return nil
}

// workspaceDest routes one workspace's records to that workspace's sink BY
// DIRECTORY, resolving the sink at write time instead of pinning the *sink the
// logger was built from.
//
// THE PIN WAS THE DEFECT. Long-lived components -- the topbar's publisher, the
// shim client supervisor, the stop path -- hold a workspace logger for as long
// as they run, and Evict releases the sink they were built on. Every record
// they wrote afterwards met a released handle, and eviction poisoned it, so
// ordinary INFO records about the workspace's own teardown came back as
// sink_failure errors. Resolving here instead lets openSink's remembered
// target do what it was written for: the sink re-opens and appends to the same
// file the canonical link already names.
type workspaceDest struct {
	s *surfaces
	// dir is already cleanDir'd, and is the surfaces' own map key.
	dir  string
	name string
}

// open resolves the sink. The two ways resolution can fail are
// both ordinary and neither is an error record:
//
//   - the surfaces are CLOSED, and the record is dropped with the one stderr
//     warning droppedSink documents, because the run log is closed too;
//   - the workspace DIRECTORY is gone -- a nuke, or a merge that removed the
//     worktree -- which is exactly the condition WorkspaceOrCentral names: the
//     record lands in the central sink and the condition is reported once per
//     directory at DEBUG.
func (d workspaceDest) open(level string) lineFile {
	_, sk, err := d.s.resolve(d.dir, sinkFor(d.name, level))
	if err == nil {
		return sk
	}
	if errors.Is(err, errSurfacesClosed) {
		return droppedSink{s: d.s}
	}
	d.s.noteCentralFallback(d.dir, err)
	return d.s.runLog.open(level)
}

// Workspace resolves the logger whose durable sink is the canonical
// <dir>/.claude/emacs/daemon.log. It fails rather than falling back to the
// global sink -- EXCEPT once the surfaces are closed, where it hands back a
// dropping logger so a request racing the daemon's shutdown is answered by its
// handler instead of failing inside logging.
func (s *surfaces) Workspace(dir string) (Logger, error) {
	ws, _, err := s.resolve(dir, "daemon")
	if errors.Is(err, errSurfacesClosed) {
		clean, cerr := cleanDir(dir)
		if cerr != nil {
			return nil, cerr
		}
		hash, herr := WorkspaceDirHash(clean)
		if herr != nil {
			return nil, herr
		}
		return &logger{
			s:       s,
			dest:    droppedSink{s: s},
			runtime: RuntimeDaemon,
			base:    Context{KeyWorkspaceDir: clean, KeyWorkspaceDirHash: hash},
		}, nil
	}
	if err != nil {
		return nil, err
	}
	// The sink resolve just opened is NOT captured: the destination re-resolves
	// by directory on every record, so a logger that outlives an eviction goes
	// on writing to the workspace's own log. Resolving here still refuses a
	// directory that cannot host a sink, which is the contract this surface's
	// callers depend on.
	return &logger{
		s:       s,
		dest:    workspaceDest{s: s, dir: ws.dir, name: "daemon"},
		runtime: RuntimeDaemon,
		base:    Context{KeyWorkspaceDir: ws.dir, KeyWorkspaceID: ws.id, KeyWorkspaceDirHash: ws.dirHash},
	}, nil
}

// counterBox holds the bound record counter so it can be swapped atomically.
type counterBox struct{ counter RecordCounter }

// BindBeforePrune implements Surfaces.
func (s *surfaces) BindBeforePrune(fn func(reason string)) {
	if fn == nil {
		s.beforePrune.Store(nil)
		return
	}
	s.beforePrune.Store(&fn)
}

// runBeforePrune runs the bound before-prune function and answers the leave to
// prune, or false when none is bound. It is called
// with no lock of the surfaces held: the function logs.
func (s *surfaces) runBeforePrune(reason string) (tallied, bool) {
	fn := s.beforePrune.Load()
	if fn == nil {
		return tallied{}, false
	}
	(*fn)(reason)
	return tallied{s: s}, true
}

// BindRecordCounter implements Surfaces.
func (s *surfaces) BindRecordCounter(counter RecordCounter) {
	s.counter.Store(&counterBox{counter: counter})
}

// count hands a durable Warn or Error record to the bound counter.
func (s *surfaces) count(runtime, level, operation string) {
	if level != LevelWarn && level != LevelError {
		return
	}
	box := s.counter.Load()
	if box == nil || box.counter == nil {
		return
	}
	box.counter.CountRecord(runtime, level, operation)
}

// WorkspaceOrCentral answers the logger for a workspace's records and is
// TOTAL: it always returns a logger.
//
// Workspace REFUSES when the directory cannot host a sink, and that refusal
// stays: a caller that must not proceed without the workspace's own durable
// sink still gets told. This surface is for the callers that merely RENDER,
// SWEEP or BOUND a workspace — work whose whole point is to keep running over
// every workspace the registry holds. For them a workspace whose directory is
// a scratch path, has been deleted, or does not exist yet is an ORDINARY
// outcome: the record goes to the central sink with `unroutable_workspace`
// naming the workspace it is about, and the condition is reported ONCE per
// directory at DEBUG rather than as an error beside every record.
func (s *surfaces) WorkspaceOrCentral(dir string) Logger {
	log, err := s.Workspace(dir)
	if err == nil {
		return log
	}
	s.noteCentralFallback(dir, err)
	return s.Global().With(Context{
		KeyWorkspaceDir:        dir,
		KeyUnroutableWorkspace: dir,
	})
}

// noteCentralFallback reports one workspace's move to the central sink, the
// first time that workspace moves there. The lock is released before the
// record is written so the write cannot re-enter the surfaces' own mutex.
func (s *surfaces) noteCentralFallback(dir string, cause error) {
	key := dir
	if clean, err := cleanDir(dir); err == nil {
		key = clean
	}
	s.mu.Lock()
	if s.centralFallbacks == nil {
		s.centralFallbacks = make(map[string]struct{})
	}
	_, reported := s.centralFallbacks[key]
	s.centralFallbacks[key] = struct{}{}
	s.mu.Unlock()
	if reported {
		return
	}
	s.Global().Debug("daemon.dlog.central_fallback",
		"the workspace cannot host a durable sink; its records go to the central sink",
		Context{
			KeyWorkspaceDir:        dir,
			KeyUnroutableWorkspace: dir,
			"cause":                cause.Error(),
		})
}

// ShimSink borrows the already-open shim log sink and its warnings twin for
// one workspace, to be passed as the spawned shim's descriptors. The handle is
// non-closeable.
func (s *surfaces) ShimSink(dir string) (Borrowed, error) {
	files := make([]*os.File, 0, 2)
	var ws *workspaceSinks
	for _, name := range []string{"shim", logging.WarningsSink("shim")} {
		resolved, sk, err := s.resolve(dir, name)
		if err != nil {
			return nil, err
		}
		ws = resolved
		rolled, err := sk.rotateShim()
		s.recordRolls(sk)
		if err != nil {
			return nil, err
		}
		if rolled {
			log, err := s.Workspace(ws.dir)
			if err != nil {
				return nil, err
			}
			log.Info("daemon.dlog.shim_rotated", "rotated a shim log while rolling the workspace's shim", Context{
				"sink":       name + ".log",
				"target":     sk.target,
				"generation": sk.target + ".1",
			})
		}
		f, err := sk.borrowFile()
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	warnLog, err := s.Workspace(ws.dir)
	if err != nil {
		return nil, err
	}
	return &borrowed{f: files[0], warnings: files[1], log: warnLog, name: "shim.log"}, nil
}

// ShimRollRequests exposes the hard-ceiling requests emitted by the cap scan.
func (s *surfaces) ShimRollRequests() <-chan ShimRollRequest { return s.shimRolls }

// ClientLog persists a console-less client's diagnostic record into that
// client's sink inside the owning workspace. The record keeps the client's
// own runtime and its own identity; the daemon only converts the foreign
// timestamp into the local zone every runtime's records are compared in.
func (s *surfaces) ClientLog(dir string, rec ClientRecord) error {
	prepared, admitted, err := s.prepareClient(rec)
	if err != nil || !admitted {
		return err
	}
	return s.reopening(func() (lineFile, error) {
		file, fields, err := s.clientFile(dir, prepared)
		if err != nil {
			return nil, err
		}
		return file, s.writeClient(file, prepared, fields)
	})
}

// clientFile answers the file a client's record about the workspace at DIR
// lands in, and the fields that name the workspace there.
//
// A WORKSPACE WHOSE DIRECTORY IS GONE STILL OWNS ITS RECORDS. A client
// (the sidecar tailing a transcript, a webapp tab left open) can go on
// reporting about a workspace whose worktree was deleted underneath it;
// the record has no per-workspace sink to land in, and refusing it failed
// the rpc at ERROR for every record while the client retried and wrote it
// to its own global sink at WARN. It is not a fault of the rpc: the
// record lands in the CENTRAL sink, still naming its workspace, and the
// condition is stated once per workspace. Every other resolve failure
// stays a failure.
func (s *surfaces) clientFile(dir string, p preparedClient) (lineFile, Context, error) {
	ws, sk, err := s.resolve(dir, sinkFor(p.sink, p.rec.Level))
	if err == nil {
		return sk, Context{KeyWorkspaceDir: ws.dir, KeyWorkspaceID: ws.id, KeyWorkspaceDirHash: ws.dirHash}, nil
	}
	if !errors.Is(err, ErrWorkspaceDirGone) {
		return nil, nil, err
	}
	gone, gerr := s.goneWorkspace(dir)
	if gerr != nil {
		return nil, nil, gerr
	}
	s.noteClientCentral(gone, p.rec.ClientKind, err)
	return s.runLog.open(p.rec.Level), Context{
		KeyWorkspaceDir: gone.dir, KeyWorkspaceID: gone.id, KeyWorkspaceDirHash: gone.dirHash,
		KeyUnroutableWorkspace: gone.dir,
	}, nil
}

// CentralClientLog persists a record that belongs to no workspace (the
// webhost's) into the central sink, naming the webhost as its source.
func (s *surfaces) CentralClientLog(rec ClientRecord) error {
	prepared, admitted, err := s.prepareClient(rec)
	if err != nil || !admitted {
		return err
	}
	return s.reopening(func() (lineFile, error) {
		file := s.runLog.open(rec.Level)
		return file, s.writeClient(file, prepared, Context{KeyClientSource: ClientSourceWebhost})
	})
}

// preparedClient is a forwarded client record checked and stamped, ready to
// be written to whichever sink owns it.
type preparedClient struct {
	rec     ClientRecord
	sink    string
	runtime string
	at      time.Time
	stamped bool
}

// prepareClient checks REC and stamps its instant. ADMITTED is false for a
// record below the level the daemon keeps, which is not written and is no
// error.
func (s *surfaces) prepareClient(rec ClientRecord) (preparedClient, bool, error) {
	name, runtime, err := clientSink(rec.ClientKind)
	if err != nil {
		return preparedClient{}, false, err
	}
	if !validLevel(rec.Level) {
		return preparedClient{}, false, fmt.Errorf("client record level %q is not one of debug, info, warn, error", rec.Level)
	}
	if rec.Operation == "" {
		return preparedClient{}, false, fmt.Errorf("client record operation is empty")
	}
	if !s.admits(rec.Level) {
		return preparedClient{}, false, nil
	}
	at, stamped, err := clientInstant(rec.Timestamp, s.now)
	if err != nil {
		return preparedClient{}, false, err
	}
	return preparedClient{rec: rec, sink: name, runtime: runtime, at: at, stamped: stamped}, true, nil
}

// writeClient writes a prepared record to FILE with FIELDS merged over the
// client's own context, and mirrors it to the terminal, unless it repeats one
// of the same client's written a moment ago (folding.go).
func (s *surfaces) writeClient(file lineFile, p preparedClient, fields Context) error {
	ctx := merge(p.rec.Context, fields)
	if p.stamped {
		// The client sent no instant; say whose clock the timestamp is,
		// rather than let it read as the client's own.
		ctx["timestamp_source"] = "daemon_arrival"
	}
	// pid is deliberately 0 (omitted): a forwarded record carries the sending
	// runtime's identity, and the daemon's pid would misattribute it.
	verbosity := VerbosityNormal
	if p.rec.Verbose {
		verbosity = VerbosityVerbose
	}
	id := repeats.Identity{
		Runtime: p.runtime, Level: p.rec.Level, Verbosity: verbosity, Operation: p.rec.Operation,
		Site: p.rec.Site, Template: p.rec.Template, Message: p.rec.Message,
	}
	rest := promote(ctx, &id)
	line, err := land(file, id, p.at, p.rec.Message, rest, nil)
	if err != nil || line == nil {
		return err
	}
	s.count(p.runtime, p.rec.Level, p.rec.Operation)
	s.mirror.enqueue(p.rec.Level, line)
	return nil
}

// goneWorkspace answers the identity a record about a workspace whose
// directory is gone carries: its sink key, its minted id and its directory
// hash, exactly as a resolvable one's records carry them. NOTHING IS OPENED
// AND NOTHING IS REMEMBERED: the entry is not added to the sink map, so the
// directory is stat-ed afresh on the next record and a restored worktree gets
// its own sinks back. A workspace the registry cannot name is still a refusal.
func (s *surfaces) goneWorkspace(dir string) (workspaceIdentity, error) {
	clean, err := s.sinkKey(dir)
	if err != nil {
		return workspaceIdentity{}, err
	}
	return s.identity(clean)
}

// noteClientCentral states, ONCE per workspace directory, that its forwarded
// client records go to the central sink because the directory is gone. It is
// INFO: a workspace whose worktree was removed is an ordinary state of the
// registry, not a fault, and the per-record report is the flood this exists
// to prevent. The lock is released before the record is written so the write
// cannot re-enter the surfaces' own mutex.
func (s *surfaces) noteClientCentral(ws workspaceIdentity, clientKind string, cause error) {
	s.mu.Lock()
	if s.clientCentral == nil {
		s.clientCentral = make(map[string]struct{})
	}
	_, reported := s.clientCentral[ws.dir]
	s.clientCentral[ws.dir] = struct{}{}
	s.mu.Unlock()
	if reported {
		return
	}
	s.Global().Info("daemon.dlog.client_central_fallback",
		"the workspace's directory is gone; its forwarded client records go to the central sink",
		Context{
			KeyWorkspaceDir:        ws.dir,
			KeyWorkspaceID:         ws.id,
			KeyUnroutableWorkspace: ws.dir,
			"client_kind":          clientKind,
			"cause":                cause.Error(),
		})
}

// Evict closes one workspace's sinks when the workspace closes. The canonical
// links and their targets stay on disk: a reader keeps resolving them, and a
// later runtime makes its own target rather than trusting this one.
//
// AN OPEN UNDER WAY IS WAITED FOR, by the directory's turn, and what it opened
// is closed with the rest.
func (s *surfaces) Evict(dir string) error {
	clean, err := s.sinkKey(dir)
	if err != nil {
		return err
	}
	end := s.take(&s.dirTurns, clean)
	s.mu.Lock()
	ws, ok := s.workspaces[clean]
	delete(s.workspaces, clean)
	s.mu.Unlock()
	end()
	if !ok {
		return nil
	}
	return s.letGo(ws)
}

// DetachDir tells the surfaces that the daemon is about to REMOVE a workspace
// directory. From the moment it returns, no sink of that directory creates,
// re-points or reads anything inside it: the sinks already open forget their
// canonical links, and every sink opened later writes its daemon-owned target
// under logsDir with no link at all. Records keep flowing to the same targets.
//
// IT EXISTS BECAUSE A SINK OPEN RE-CREATED A REMOVED WORKTREE. A merge's
// teardown ran `git worktree remove --force`, a late sidecar record for the
// merged workspace opened its first `sidecar.log` one instant later, and the
// open's MkdirAll of `<worktree>/.claude/emacs` brought the directory back:
// the teardown's own check then found the worktree "still present after
// removal" and recorded two ERRORs (TestHandoverTransfersAtFreeness,
// 2026-09-23, 7ms apart). The mark is taken in the directory's turn, which every
// sink open of it holds: an open under way is waited for, and the next one finds
// the mark. So a link is either created before the removal starts — and is
// removed with the directory — or never.
func (s *surfaces) DetachDir(dir string) error {
	clean, err := s.sinkKey(dir)
	if err != nil {
		return err
	}
	end := s.take(&s.dirTurns, clean)
	s.mu.Lock()
	s.detached[clean] = struct{}{}
	var sinks []*sink
	if ws, open := s.workspaces[clean]; open {
		ws.detached = true
		for _, sk := range ws.sinks {
			sinks = append(sinks, sk)
		}
	}
	s.mu.Unlock()
	// A SINK FORGETS ITS LINK OFF mu: a write of its own may hold it.
	for _, sk := range sinks {
		sk.detach()
	}
	end()
	s.Global().Debug("daemon.dlog.dir_detached",
		"a workspace directory the daemon is removing was detached from its log sinks; nothing is created inside it from here on",
		Context{KeyWorkspaceDir: clean, "open_sinks": len(sinks)})
	return nil
}

// AttachDir lifts a DetachDir once a worktree has been created at the same
// path again, so the new workspace's sinks carry their canonical links. An
// entry left from the removed workspace is dropped with its descriptors: the
// directory now belongs to a workspace that must resolve afresh. An open under
// way is waited for, by the directory's turn, and its entry is dropped too.
func (s *surfaces) AttachDir(dir string) error {
	clean, err := s.sinkKey(dir)
	if err != nil {
		return err
	}
	end := s.take(&s.dirTurns, clean)
	s.mu.Lock()
	_, was := s.detached[clean]
	delete(s.detached, clean)
	var stale *workspaceSinks
	if ws, ok := s.workspaces[clean]; ok && ws.detached {
		stale = ws
		delete(s.workspaces, clean)
	}
	s.mu.Unlock()
	end()
	if !was {
		return nil
	}
	s.Global().Debug("daemon.dlog.dir_attached",
		"a worktree was created at a detached workspace directory; its sinks link into it again",
		Context{KeyWorkspaceDir: clean, "dropped_entry": stale != nil})
	if stale != nil {
		return s.letGo(stale)
	}
	return nil
}

// Close flushes and closes every sink the daemon opened.
//
// AN OPEN UNDER WAY IS WAITED FOR, and installs nothing: it finds the surfaces
// closed, closes what it opened, and its record is dropped as every record after
// Close is (droppedSink). The run log closes after it, so no open is left to
// write there.
func (s *surfaces) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.awaitTurns()

	s.mu.Lock()
	workspaces := make([]*workspaceSinks, 0, len(s.workspaces))
	for _, ws := range s.workspaces {
		workspaces = append(workspaces, ws)
	}
	s.workspaces = make(map[string]*workspaceSinks)
	s.mu.Unlock()

	s.stopOnce.Do(func() { close(s.stop) })
	<-s.scanDone

	// WHAT A FILE KEPT OF ITS ROLLS IS RECORDED BEFORE THE RUN LOG CLOSES: it is
	// where the records of a workspace let go of land, and its own.
	var errs []error
	for _, ws := range workspaces {
		errs = append(errs, s.letGo(ws))
	}
	s.recordRolls(runLogRecords{s.runLog})
	s.recordRolls(runLogWarnings{s.runLog})
	errs = append(errs, s.runLog.close())
	s.mu.Lock()
	stdio := s.stdio
	s.mu.Unlock()
	if stdio != nil {
		errs = append(errs, stdio.close())
	}
	s.mirror.close()
	return errors.Join(errs...)
}

// resolve finds (or opens) one named sink of one workspace. A sink this runtime
// holds costs map lookups. One it does not is opened in the directory's turn
// (turns.go), which every other caller of that directory waits for, and which
// no other workspace's record meets.
func (s *surfaces) resolve(dir, name string) (*workspaceSinks, *sink, error) {
	clean, err := cleanDir(dir)
	if err != nil {
		return nil, nil, err
	}
	ws, sk, err := s.held(clean, name)
	if err != nil || sk != nil {
		return ws, sk, err
	}
	key, err := s.sinkKey(clean)
	if err != nil {
		return nil, nil, err
	}
	end := s.take(&s.dirTurns, key)
	defer end()
	// THE CALLER WHOSE TURN CAME BEFORE MAY HAVE OPENED IT.
	ws, sk, err = s.held(clean, name)
	if err != nil || sk != nil {
		return ws, sk, err
	}
	return s.openInTurn(key, name)
}

// held answers the open sink NAME of the workspace at CLEAN, a cleaned spelling,
// from map lookups alone. It answers a nil sink when this runtime holds none,
// and refuses once the surfaces are closed.
func (s *surfaces) held(clean, name string) (*workspaceSinks, *sink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, errSurfacesClosed
	}
	ws, ok := s.workspaces[s.keys[clean]]
	if !ok {
		return nil, nil, nil
	}
	return ws, ws.sinks[name], nil
}

// isClosed says whether Close has begun.
func (s *surfaces) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// openInTurn opens the sink NAME of the workspace whose sink key is KEY, with
// its twin (openPair), and installs both. The directory's turn is held, and mu
// is not: what is slow here (the directory's stat, the id lookup, the opens)
// makes only this directory's records wait.
//
// NOTHING IS INSTALLED UNTIL BOTH FILES ARE OPEN, and then all of it at once: an
// open that fails leaves no entry and no sink, and the workspace's next record
// tries again.
func (s *surfaces) openInTurn(key, name string) (*workspaceSinks, *sink, error) {
	who, detached, err := s.identityInTurn(key)
	if err != nil {
		return nil, nil, err
	}
	end := s.take(&s.idTurns, who.id)
	defer end()

	// READ IN THE WORKSPACE'S TURN: a discard that had it before may have
	// dropped the entry and forgotten the targets.
	base, twin := strings.CutSuffix(name, logging.WarningsSink(""))
	s.mu.Lock()
	ws, ok := s.workspaces[key]
	target := s.targets[who.id+"/"+base]
	s.mu.Unlock()
	if !ok {
		ws = &workspaceSinks{dir: who.dir, id: who.id, dirHash: who.dirHash, sinks: make(map[string]*sink, len(SinkNames)), detached: detached}
	}
	pair, err := s.openPair(ws, base, target)
	if err != nil {
		return nil, nil, err
	}
	if err := s.install(ws, pair); err != nil {
		return nil, nil, err
	}
	if twin {
		return ws, pair[1].sk, nil
	}
	return ws, pair[0].sk, nil
}

// identityInTurn answers the identity of the workspace whose sink key is KEY and
// whether its directory is detached: the standing entry's, or for a directory
// this runtime holds nothing for, one resolved afresh. The directory's turn is
// held.
func (s *surfaces) identityInTurn(key string) (workspaceIdentity, bool, error) {
	s.mu.Lock()
	ws, ok := s.workspaces[key]
	_, detached := s.detached[key]
	s.mu.Unlock()
	if ok {
		return workspaceIdentity{dir: ws.dir, id: ws.id, dirHash: ws.dirHash}, ws.detached, nil
	}
	// A DETACHED DIRECTORY IS NOT STAT-ED: the daemon is removing it, so
	// its absence is the expected answer and not a reason to refuse. Its
	// records still reach the workspace's own targets under logsDir.
	if !detached {
		// THE DIRECTORY IS STAT-ED ONCE, ON THE FIRST RESOLVE, AND NEVER
		// AGAIN. A workspace already carrying open sinks keeps them: the
		// records live in logsDir and the workspace holds only a symlink to
		// them, so a directory that goes away underneath an open sink costs
		// nothing. The daemon REMOVES that directory itself when a merge
		// lands, and re-stat-ing here made every later per-workspace rpc on
		// the merged workspace -- the footer and the feed its own roster
		// still lists under recently_merged -- fail with "no such file or
		// directory" and record an ERROR for a teardown the daemon ordered.
		info, err := s.stat(key)
		if errors.Is(err, fs.ErrNotExist) {
			return workspaceIdentity{}, false, fmt.Errorf("resolve workspace %q for its log sink: %w: %w", key, ErrWorkspaceDirGone, err)
		}
		if err != nil {
			return workspaceIdentity{}, false, fmt.Errorf("resolve workspace %q for its log sink: %w", key, err)
		}
		if !info.IsDir() {
			return workspaceIdentity{}, false, fmt.Errorf("resolve workspace %q for its log sink: not a directory", key)
		}
	}
	who, err := s.identity(key)
	return who, detached, err
}

// openedSink is one sink openPair opened, not yet installed.
type openedSink struct {
	name string
	sk   *sink
}

// openPair opens ws's sink NAME on TARGET (a fresh or standing one when empty)
// and its warnings twin, whose target is the sink's by the one rule every reader
// applies (logging.WarningsPath). It installs neither. Both turns are held.
//
// A SINK AND ITS WARNINGS TWIN OPEN TOGETHER, so a twin exists whenever its sink
// does. Opened on its first warning instead, a twin whose workspace directory
// had gone meanwhile could not open, and the warning lost its workspace to the
// central sink.
func (s *surfaces) openPair(ws *workspaceSinks, name, target string) ([2]openedSink, error) {
	if !ws.detached {
		// A NEW SINK OF A LINKED WORKSPACE IS A MkdirAll INSIDE ITS DIRECTORY,
		// so it is never opened once that directory is gone: the open would
		// RESURRECT the deleted worktree as a bare `.claude/emacs` tree, and a
		// later OpenWorkspace would then find a directory, skip restoring the
		// worktree, and spawn a shim in a directory that is no checkout. Sinks
		// already open are untouched (their records live in logsDir), which
		// is why this is checked only here and not on every resolve.
		if _, err := s.stat(ws.dir); errors.Is(err, fs.ErrNotExist) {
			return [2]openedSink{}, fmt.Errorf("resolve workspace %q for its %s log sink: %w: %w", ws.dir, name, ErrWorkspaceDirGone, err)
		}
	}
	sk, err := s.openOne(ws, name, target)
	if err != nil {
		return [2]openedSink{}, err
	}
	twinName := logging.WarningsSink(name)
	twin, err := s.openOne(ws, twinName, logging.WarningsPath(sk.target))
	if err != nil {
		// THE TARGET IS REMEMBERED THOUGH ITS SINK IS NOT: its file is on disk,
		// and the next attempt appends to it instead of minting a second one.
		s.mu.Lock()
		s.targets[ws.id+"/"+name] = sk.target
		s.mu.Unlock()
		return [2]openedSink{}, errors.Join(err, sk.close())
	}
	return [2]openedSink{{name: name, sk: sk}, {name: twinName, sk: twin}}, nil
}

// openOne opens ws's sink NAME on TARGET.
func (s *surfaces) openOne(ws *workspaceSinks, name, target string) (*sink, error) {
	sk, err := s.openSink(s.logsDir, ws.dir, ws.id, name, target, !ws.detached)
	if err != nil {
		return nil, fmt.Errorf("open %s.log for workspace %s: %w", name, ws.id, err)
	}
	if _, twin := strings.CutSuffix(name, logging.WarningsSink("")); !twin && !isShimSink(name) {
		sk.foldRepeats(s)
	}
	sk.dirHash = ws.dirHash
	return sk, nil
}

// install records PAIR as ws's open sinks, and ws as its directory's entry, in
// one step, and reports each open. Both turns are held. Surfaces closed while
// the pair was opening install nothing: the pair is closed and the caller is
// refused as every caller after Close is.
func (s *surfaces) install(ws *workspaceSinks, pair [2]openedSink) error {
	var remembered [2]bool
	s.mu.Lock()
	closed := s.closed
	if !closed {
		for i, opened := range pair {
			target := ws.id + "/" + opened.name
			remembered[i] = s.targets[target] != ""
			s.targets[target] = opened.sk.target
			ws.sinks[opened.name] = opened.sk
		}
		s.workspaces[ws.dir] = ws
		delete(s.clientCentral, ws.dir)
	}
	s.mu.Unlock()
	if closed {
		return errors.Join(errSurfacesClosed, pair[0].sk.close(), pair[1].sk.close())
	}
	for i, opened := range pair {
		s.reportSinkOpened(ws, opened.name, opened.sk, remembered[i])
	}
	return nil
}

// workspaceIdentity is what every record about a workspace carries: its sink
// key, its daemon-minted id and its directory hash.
type workspaceIdentity struct {
	dir, id, dirHash string
}

// identity resolves one sink key's identity. It is the ONE derivation, for an
// entry the surfaces keep and for a gone directory they keep nothing for. It
// reads the state database, so mu is not held.
func (s *surfaces) identity(key string) (workspaceIdentity, error) {
	id, err := s.mintedID(key)
	if err != nil {
		return workspaceIdentity{}, err
	}
	hash, err := WorkspaceDirHash(key)
	if err != nil {
		return workspaceIdentity{}, err
	}
	return workspaceIdentity{dir: key, id: id, dirHash: hash}, nil
}

// mintedID resolves a workspace directory to its daemon-minted
// ids.WorkspaceID. There is NO fallback: an unbound lookup and a lookup that
// cannot name the workspace are both refusals, recorded by the caller that
// asked for the sink, because a record attributed to a path-derived
// stand-in would split one workspace into two in every reader.
func (s *surfaces) mintedID(dir string) (string, error) {
	s.mu.Lock()
	lookup := s.lookup
	s.mu.Unlock()
	if lookup == nil {
		return "", fmt.Errorf(
			"resolve the minted workspace id for %q: no workspace id lookup is bound to the log surfaces", dir)
	}
	id, err := lookup(dir)
	if err != nil {
		return "", fmt.Errorf("resolve the minted workspace id for %q: %w", dir, err)
	}
	if id == "" {
		return "", fmt.Errorf("resolve the minted workspace id for %q: the lookup named no workspace", dir)
	}
	return id, nil
}

// reportSinkOpened records the id scheme every sink name and every record of
// this workspace carries, so a reader that meets an older md5-named target
// beside a newer minted-id one can tell from the log which is which.
func (s *surfaces) reportSinkOpened(ws *workspaceSinks, name string, sk *sink, remembered bool) {
	origin := "minted_target"
	switch {
	case remembered:
		origin = "runtime_memory"
	case !sk.mintedTarget:
		origin = "standing_canonical_link"
	}
	s.Global().Info("daemon.dlog.sink_opened", "opened a workspace log sink", Context{
		KeyWorkspaceDir:     ws.dir,
		KeyWorkspaceID:      ws.id,
		KeyWorkspaceDirHash: ws.dirHash,
		"sink":              name + ".log",
		"target":            sk.target,
		"target_origin":     origin,
		"id_scheme":         "daemon_minted_workspace_id",
	})
}

// scanLoop runs the periodic cap scan and the retention pass until Close.
func (s *surfaces) scanLoop() {
	defer close(s.scanDone)
	t := clock.System{}.NewTicker(s.scanEvery)
	defer t.Stop()
	retain := clock.System{}.NewTimer(s.retainFirst)
	defer retain.Stop()
	for {
		select {
		case <-t.C:
			s.scanOnce()
		case <-retain.C:
			s.retainOnce(s.now())
			retain.Reset(s.retainEvery)
		case <-s.stop:
			return
		}
	}
}

// sinkEntry is one open sink with the workspace and name it is held under.
type sinkEntry struct {
	ws   *workspaceSinks
	name string
	sk   *sink
}

// openSinks snapshots every open sink under mu, so a periodic pass can work
// through them without holding mu while it touches files.
func (s *surfaces) openSinks() []sinkEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := make([]sinkEntry, 0, len(s.workspaces)*len(SinkNames))
	for _, ws := range s.workspaces {
		for name, sk := range ws.sinks {
			entries = append(entries, sinkEntry{ws: ws, name: name, sk: sk})
		}
	}
	return entries
}

// scanOnce enforces the cap on every open sink from the file's real size,
// which is the only way the shim's fd-3 writes are ever counted.
func (s *surfaces) scanOnce() {
	for _, e := range s.openSinks() {
		s.scanSink(e)
	}
}

// scanSink scans E's sink, which may have been closed since it was listed.
func (s *surfaces) scanSink(e sinkEntry) {
	result, err := e.sk.scan()
	if err != nil {
		s.reportSinkFailure(e.ws, e.name, err)
		return
	}
	if result.marked {
		s.reportShimMarked(e.ws, e.sk, result.size)
	}
	if !result.hardFirst {
		return
	}
	log, err := s.reportShimHardCeiling(e.ws, e.sk, result)
	if err != nil {
		e.sk.retryHardReport()
		return
	}
	s.enqueueShimRoll(ShimRollRequest{
		Dir:       e.ws.dir,
		LogID:     e.ws.id,
		SizeBytes: result.size,
		HardBytes: result.hardAt,
		Log:       log,
	})
}

func (s *surfaces) reportShimMarked(ws *workspaceSinks, sk *sink, size int64) {
	log, err := s.Workspace(ws.dir)
	if err != nil {
		s.emergency(RuntimeDaemon, err, nil)
		return
	}
	log.Info("daemon.dlog.shim_rotation_marked", "marked shim.log to rotate with the workspace's next shim process", Context{
		"target": sk.target, "size_bytes": size, "cap_bytes": sk.cap,
	})
}

func (s *surfaces) reportShimHardCeiling(ws *workspaceSinks, sk *sink, found scanResult) (Logger, error) {
	log, err := s.Workspace(ws.dir)
	if err != nil {
		s.emergency(RuntimeDaemon, err, nil)
		return nil, fmt.Errorf("bind the hard-ceiling record to workspace %q: %w", ws.dir, err)
	}
	log.Error("daemon.dlog.shim_hard_ceiling", "shim.log reached its hard ceiling; forcing a shim roll at the next free turn boundary", Context{
		"target": sk.target, "size_bytes": found.size, "cap_bytes": sk.cap, "hard_ceiling_bytes": found.hardAt,
	})
	return log, nil
}

// enqueueShimRoll never drops a hard-ceiling request. Close unblocks a scan
// whose consumer has already stopped, so shutdown cannot hang behind logging.
func (s *surfaces) enqueueShimRoll(req ShimRollRequest) {
	select {
	case s.shimRolls <- req:
	case <-s.stop:
	}
}

// reportSinkFailure records a poisoned sink as a workspace-attributed error.
// It goes to that workspace's daemon.log, never to the global sink; if the
// daemon.log is itself the poisoned sink, the emergency output is the one
// permitted exception, because the canonical sink cannot record its own
// failure.
func (s *surfaces) reportSinkFailure(ws *workspaceSinks, name string, cause error) {
	rec := newSiteRecord(s.now(), RuntimeDaemon, LevelError,
		"daemon.dlog.sink_poisoned",
		logsite.Msg("a workspace log sink failed cap maintenance and stopped accepting records"),
		Context{
			KeyWorkspaceDir:     ws.dir,
			KeyWorkspaceID:      ws.id,
			KeyWorkspaceDirHash: ws.dirHash,
			"sink":              name + ".log",
			"cause":             cause.Error(),
		}, s.pid)
	line := rec.marshal()
	s.mirror.enqueue(rec.Level, line)

	err := s.reopening(func() (lineFile, error) {
		_, sk, err := s.resolve(ws.dir, sinkFor("daemon", rec.Level))
		if err != nil {
			return nil, errors.Join(cause, err)
		}
		return sk, sk.write(line)
	})
	if err != nil {
		s.emergency(RuntimeDaemon, err, line)
	}
}

// closeWorkspace closes every sink of one workspace, and answers every one that
// failed to. What the sinks kept of their rolls is the caller's to record.
func closeWorkspace(ws *workspaceSinks) error {
	var errs []error
	for _, sk := range ws.sinks {
		errs = append(errs, sk.close())
	}
	return errors.Join(errs...)
}

// sinkKey answers the sink key of one spelling of a workspace directory: the
// on-disk spelling dirpath.Canonical reads, remembered per spelling. A spelling
// it cannot canonicalize is refused, never keyed as given: keyed as given, it is
// exactly the second entry over one directory this key exists to make
// unrepresentable.
//
// THE DIRECTORY TREE IS READ WITH NO LOCK HELD, so two callers meeting one
// spelling together may both read it. The first answer installed is every
// caller's, so one spelling never has two keys.
func (s *surfaces) sinkKey(dir string) (string, error) {
	clean, err := cleanDir(dir)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	key, ok := s.keys[clean]
	s.mu.Unlock()
	if ok {
		return key, nil
	}
	key, err = s.canonical(clean)
	if err != nil {
		return "", fmt.Errorf("resolve the sink key of workspace directory %q: %w", clean, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if installed, ok := s.keys[clean]; ok {
		return installed, nil
	}
	s.keys[clean] = key
	return key, nil
}

// cleanDir is the one spelling of a workspace directory used as a map key and
// as the workspace_id input, so a record and a lock file agree.
func cleanDir(dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("workspace directory is empty: a workspace-owned record has no sink to resolve")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve workspace directory %q: %w", dir, err)
	}
	return filepath.Clean(abs), nil
}

// clientSink maps a client kind onto the sink it owns and the runtime its
// records are written under. emacs is absent deliberately: Emacs owns
// emacs.log and the daemon never writes it.
func clientSink(kind string) (name, runtime string, err error) {
	switch kind {
	case RuntimeWebapp:
		return "webapp", RuntimeWebapp, nil
	case RuntimeSidecar:
		return "sidecar", RuntimeSidecar, nil
	default:
		return "", "", fmt.Errorf(
			"client kind %q has no daemon-owned sink: the daemon persists only webapp and sidecar records (Emacs owns emacs.log, the shim writes shim.log itself)",
			kind)
	}
}

// validLevel reports whether a client-supplied level is one of the four.
func validLevel(level string) bool {
	switch level {
	case LevelDebug, LevelInfo, LevelWarn, LevelError:
		return true
	default:
		return false
	}
}

// clientInstant parses a forwarded record's timestamp. A foreign runtime may
// send a UTC instant or any other offset; it is parsed as ordinary RFC 3339
// and rendered in the local zone, so a webapp line interleaves with the daemon
// lines around it. An unparseable timestamp is an error, never a silently
// substituted one.
func clientInstant(raw string, now func() time.Time) (at time.Time, stamped bool, err error) {
	if raw == "" {
		return now(), true, nil
	}
	parsed, perr := time.Parse(time.RFC3339, raw)
	if perr != nil {
		return time.Time{}, false, fmt.Errorf("parse client record timestamp %q as RFC 3339: %w", raw, perr)
	}
	return parsed.Local(), false, nil
}

// WorkspaceUnlessGone resolves dir's workspace logger through s, as
// Surfaces.Workspace does, EXCEPT that a directory since removed is ordinary:
// a merged or nuked workspace keeps its row with its worktree removed, and its
// records go to the central sink naming it (Surfaces.WorkspaceOrCentral). Any
// other refusal is the caller's. GONE says the logger is that central one.
func WorkspaceUnlessGone(s Surfaces, dir string) (log Logger, gone bool, err error) {
	log, err = s.Workspace(dir)
	if errors.Is(err, ErrWorkspaceDirGone) {
		return s.WorkspaceOrCentral(dir), true, nil
	}
	return log, false, err
}
