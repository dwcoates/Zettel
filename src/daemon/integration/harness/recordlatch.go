package harness

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"zettel/logging"
	"zettel/logging/kernelevent"
)

// recordLatch reads one daemon process's warnings for every sweeper over it,
// the owner and each view, and closes each one's record latch the moment a
// record that fails its sweep is written.
//
// ONE FOLLOW FOR THE PROCESS'S WHOLE LIFE, however many views share it, and
// only the WARNINGS FILES are read: production writes a WARN or ERROR record
// nowhere else (zettel/logging warnings.go), so a debug or info record wakes
// nothing. A changed file is read from where it was last read, and the logs
// directory is listed again only when its entries changed. No record is
// missed: the directory is followed before it is listed, and each file before
// it is read (warningsReading.next).
type recordLatch struct {
	mu sync.Mutex
	// pid is the daemon's, 0 until it is started (setPID): no record can be
	// judged before.
	pid int
	// services are the services of the daemon's own whose records fail its
	// test as the daemon's do (followService).
	services []latchedService
	// warnings are every WARN or ERROR record read, in reading order; each
	// sweeper judges them from where it last did.
	warnings []LogRecord
	sweepers []*latchedSweeper
	// stop ends the reading and stopped closes once it has; nil while no
	// sweeper is latched.
	stop    context.CancelFunc
	stopped chan struct{}
	// failed is why the reading ended on its own; nil while it goes on.
	failed error
}

// latchedService is one service whose run log the latch reads beside the
// daemon's logs.
type latchedService struct {
	// label names the service in a fault ("the Watcher").
	label  string
	pid    int
	runLog string
}

// followService has the latch close on what S writes too. It is taken before
// the reading starts, since the reading follows the files it started with.
func (l *recordLatch) followService(t testing.TB, s latchedService) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stop != nil {
		t.Fatalf("harness: %s was started after the daemon's record latch, which would miss its faults", s.label)
	}
	l.services = append(l.services, s)
}

// writers names every process whose records are judged, by its pid. The caller
// holds l.mu.
func (l *recordLatch) writers() map[int]string {
	out := map[int]string{l.pid: "the daemon"}
	for _, s := range l.services {
		out[s.pid] = s.label
	}
	return out
}

// latchedSweeper is one Daemon's record latch.
type latchedSweeper struct {
	d      *Daemon
	t      testing.TB
	close  context.CancelCauseFunc
	judged int
	closed bool
}

// watchRecords answers a child of PARENT that ends, with the record as its
// cause, once this sweeper's daemon writes a WARN or ERROR record that d
// answers for (sweptRecords) and that d's declarations do not license. It
// stops when t does.
func (d *Daemon) watchRecords(t testing.TB, parent context.Context) context.Context {
	ctx, closeLatch := context.WithCancelCause(parent)
	s := &latchedSweeper{d: d, t: t, close: closeLatch}
	d.records.add(s)
	t.Cleanup(func() {
		d.records.remove(s)
		closeLatch(context.Canceled)
	})
	return ctx
}

// setPID names the process whose records are judged, and judges those read
// while it was not known.
func (l *recordLatch) setPID(pid int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pid = pid
	l.judge()
}

// add latches S, starting the reading with the first sweeper.
func (l *recordLatch) add(s *latchedSweeper) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweepers = append(l.sweepers, s)
	if l.stop != nil {
		if l.failed != nil {
			s.fault(l.failed)
			return
		}
		l.judge()
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	l.stop, l.stopped, l.warnings, l.failed = stop, stopped, nil, nil
	d := s.d
	runLogs := []string{d.RunLogPath()}
	for _, service := range l.services {
		runLogs = append(runLogs, service.runLog)
	}
	// The reads are the first sweeper's, which outlives the others: the
	// process's owner.
	go func() {
		defer close(stopped)
		if err := l.follow(ctx, s.t, d.StateDir, runLogs); ctx.Err() == nil {
			l.fail(stopped, err)
		}
	}()
}

// remove unlatches S, and ends the reading with the last sweeper.
func (l *recordLatch) remove(s *latchedSweeper) {
	l.mu.Lock()
	l.sweepers = slices.DeleteFunc(l.sweepers, func(o *latchedSweeper) bool { return o == s })
	if len(l.sweepers) > 0 {
		l.mu.Unlock()
		return
	}
	stop, stopped := l.stop, l.stopped
	l.stop = nil
	l.mu.Unlock()
	stop()
	<-stopped
}

// follow reads the warnings files under STATEDIR as they are written, until
// ctx ends or a read or the watch fails.
func (l *recordLatch) follow(ctx context.Context, t testing.TB, stateDir string, runLogs []string) error {
	logs := filepath.Join(stateDir, "logs")
	// The state root is followed for the making of its logs directory.
	dirs := []string{stateDir, logs}
	f, err := newFollower(dirs...)
	if err != nil {
		return fmt.Errorf("harness: watch the daemon's logs for faults: %w", err)
	}
	defer f.Close()
	reading := &warningsReading{logs: logs, runLogs: runLogs, cursors: map[string]*logCursor{}, follow: func(files []string) error {
		return f.Follow(slices.Concat(dirs, files)...)
	}}
	change := kernelevent.Change{Paths: dirs}
	for {
		records, err := reading.next(t, change)
		if err != nil {
			return err
		}
		l.saw(records)
		if change, err = f.Wait(ctx); err != nil {
			return fmt.Errorf("harness: watch the daemon's logs for faults: %w", err)
		}
	}
}

// warningsReading reads one daemon's warnings files, each record once.
type warningsReading struct {
	logs    string
	runLogs []string
	// follow makes the warnings files what is followed beside their
	// directories.
	follow  func(files []string) error
	cursors map[string]*logCursor
}

// next answers the records CHANGE may have written that were not read before.
//
// A CHANGE OF THE DIRECTORY READS EVERY FILE. One made or replaced while the
// files are being followed is followed from then on, but what was written to
// it before that is reported by nothing: only a read after the follow sees it.
func (r *warningsReading) next(t testing.TB, change kernelevent.Change) ([]LogRecord, error) {
	written := change.Paths
	if change.Has(r.logs) {
		files, err := warningsFiles(r.logs, r.runLogs)
		if err != nil {
			return nil, fmt.Errorf("harness: list the daemon's logs for faults: %w", err)
		}
		if err := r.follow(files); err != nil {
			return nil, fmt.Errorf("harness: watch the daemon's logs for faults: %w", err)
		}
		written = files
	}
	var out []LogRecord
	for _, path := range written {
		if !isWarningsFile(path) {
			continue
		}
		c := r.cursors[path]
		if c == nil {
			c = &logCursor{path: path}
			r.cursors[path] = c
		}
		records, err := c.next(t)
		if err != nil {
			return nil, fmt.Errorf("harness: read the daemon's logs for faults: %w", err)
		}
		out = append(out, records...)
	}
	return out, nil
}

// warningsFiles answers each run log's warnings file, whether or not it is
// there yet, and every per-workspace daemon sink's in LOGS.
func warningsFiles(logs string, runLogs []string) ([]string, error) {
	targets, err := filepath.Glob(filepath.Join(logs, logging.WarningsPath("zettel-*-daemon-*.log")))
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(runLogs)+len(targets))
	for _, runLog := range runLogs {
		files = append(files, logging.WarningsPath(runLog))
	}
	return append(files, targets...), nil
}

// saw takes records just read and judges them.
func (l *recordLatch) saw(records []LogRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range records {
		if warningLevels[strings.ToLower(r.Level)] {
			l.warnings = append(l.warnings, r)
		}
	}
	l.judge()
}

// judge closes the latch of every sweeper that a record read since it last
// judged fails. The caller holds l.mu.
func (l *recordLatch) judge() {
	if l.pid == 0 {
		return
	}
	writers := l.writers()
	for _, s := range l.sweepers {
		fresh := l.warnings[s.judged:]
		s.judged = len(l.warnings)
		if cause := s.d.recordFault(writers, fresh); cause != nil {
			s.fault(cause)
		}
	}
}

// fail closes every latch with the reading's own failure, and each one taken
// after it (add): a latch that can no longer see a record must not look open.
//
// READING is the failed one's stopped: one whose last sweeper has left says
// nothing of the reading a later sweeper started.
func (l *recordLatch) fail(reading chan struct{}, cause error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stop == nil || l.stopped != reading {
		return
	}
	l.failed = cause
	for _, s := range l.sweepers {
		s.fault(cause)
	}
}

// fault closes the sweeper's latch, once.
func (s *latchedSweeper) fault(cause error) {
	if s.closed {
		return
	}
	s.closed = true
	s.t.Logf("harness: fault latch closed: %v", cause)
	s.close(cause)
}

// recordFault answers the first of RECORDS written by one of WRITERS, the
// processes judged by pid, that fails d's sweep.
func (d *Daemon) recordFault(writers map[int]string, records []LogRecord) error {
	for _, r := range records {
		writer, judged := writers[r.PID]
		if !judged || !warningLevels[strings.ToLower(r.Level)] {
			continue
		}
		if d.failsSweep(r) {
			return fmt.Errorf("%s wrote %s %s: %s%s, which no ExpectWarnings declared", writer, strings.ToUpper(r.Level), r.Operation, r.Message, contextSuffix(r))
		}
	}
	return nil
}
