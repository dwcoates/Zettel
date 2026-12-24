// Package runs is the test service's run registry: every run it starts, its
// output kept line by line on disk, and its end.
//
// A RUN OUTLIVES ITS WATCHERS, NEVER ITS SERVICE. The daemon starts a test
// gate's run here and watches it; a daemon deploy ends the watch and the new
// daemon watches the same run again by its id, from the line after its last,
// so the gate is never cut. The run's own process group lives exactly as
// long as this service: when the service stops, every run it was running is
// killed with it (Open settles each as lost), because nothing could read its
// output on any later life of the service.
//
// A RUN STARTED WITH A NO-WATCHER BOUND IS STOPPED once it has stood with no
// watcher that long: the registry is the one owner of that, so a caller that
// left and a daemon that exited need no telling apart. The bound counts from
// the start, and again each time the last watcher leaves. A run started with
// none is never stopped for it.
//
// SUCH A RUN IS ASKED TO END BEFORE IT IS KILLED. A measurement runs every
// build and test in a process group of its own, which a kill of the run's
// group does not reach, and keeps scratch directories only it removes. So its
// group is sent SIGTERM, which it answers by ending those groups and removing
// them, and is killed only once unwatchedKillGrace passes.
//
// Each run is a directory under the registry's root, named by its id:
//
//	input       the file the command reads, when its start gave one; removed
//	            once the run ends
//	run.json    what was started, and the process group it leads
//	output.log  every line the run wrote, standard output and error combined
//	end.json    how it ended; written once, last
package runs

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"zettel/logging/childgroup"
	"zettel/logging/clock"
	"zettel/logging/recordlog"
)

// Retention is how long an ended run's record is kept. A gate's merge
// resumes within minutes of a deploy; a day covers a queue held overnight.
const Retention = 24 * time.Hour

// unwatchedKillGrace is how long an unwatched run has to end on its SIGTERM
// before its group is killed: some three times what ending takes a
// measurement, which is reading what its killed processes wrote (bounded by
// 2s, testrun/internal/redundancy/proc) and removing its scratch directory
// (0.18s for one of 83 MB in 1,463 files, measured 2026-12-24).
const unwatchedKillGrace = 8 * time.Second

// ErrUnknownRun is a run id this registry holds no record of.
var ErrUnknownRun = errors.New("runs: no run of that id")

// Spec is what a run starts: ARGV in DIR, its environment the service's own
// scrubbed of every repository selector, plus ENV.
type Spec struct {
	Dir   string
	Argv  []string
	Env   []string
	Label string
	// Input, when not nil, is written to a file of the run's own whose path is
	// appended to ARGV; the file is removed once the run ends.
	Input []byte
	// UnwatchedBound is how long the run may stand with no watcher before it
	// is stopped; zero never stops it for that.
	UnwatchedBound time.Duration
}

// End is how a run ended.
type End struct {
	// Lost reports that the service stopped while the run ran; LostDetail
	// says so in one line. A lost run has no exit.
	Lost       bool   `json:"lost,omitempty"`
	LostDetail string `json:"lost_detail,omitempty"`
	// ExitCode is the command's exit code, -1 when a signal ended it.
	ExitCode int `json:"exit_code"`
	// Stopped reports that a Stop ended it.
	Stopped bool `json:"stopped,omitempty"`
	// UnwatchedBound, above zero, reports that the run stood with no watcher
	// that long and was stopped for it.
	UnwatchedBound time.Duration `json:"unwatched_bound,omitempty"`
	// CPU is the processor time the command and every descendant it waited
	// for spent; Wall how long the run took.
	CPU  time.Duration `json:"cpu"`
	Wall time.Duration `json:"wall"`
}

// Event is one thing a watcher is told: a line, or the run's end.
type Event struct {
	// Number and Text are a line, its place from one.
	Number uint64
	Text   string
	// End is set on the last event only.
	End *End
}

// record is run.json.
type record struct {
	Dir       string    `json:"dir"`
	Argv      []string  `json:"argv"`
	Label     string    `json:"label"`
	PGID      int       `json:"pgid"`
	StartedAt time.Time `json:"started_at"`
	// UnwatchedBound is the run's no-watcher bound, zero for none: the next
	// life of the service asks such a run to end before it kills it.
	UnwatchedBound time.Duration `json:"unwatched_bound,omitempty"`
}

// Registry holds every run this service started and the records of those it
// ended.
type Registry struct {
	root  string
	log   *recordlog.Logger
	clock func() time.Time
	// killGroup kills a run's process group (childgroup.KillGroup); a test
	// stands in for it to leave a member alive.
	killGroup func(pgid int) error
	// termGroup sends a run's process group SIGTERM (terminateGroup); a test
	// stands in for it.
	termGroup func(pgid int) error
	// after runs F once D has passed, answering a cancel (time.AfterFunc); a
	// test stands in for it to pass a no-watcher bound when it says.
	after func(d time.Duration, f func()) (cancel func())
	// writeInput writes a run's input file (writePrivate); a test stands in for
	// it to fail the write.
	writeInput func(path string, body []byte) error

	mu   sync.Mutex
	live map[string]*run
}

// run is one running run's live state.
type run struct {
	id   string
	pgid int
	// bound is the run's no-watcher bound, zero for none.
	bound time.Duration

	mu sync.Mutex
	// written is how many lines output.log holds; changed is closed and
	// replaced on every line and at the end, waking every watcher.
	written uint64
	changed chan struct{}
	end     *End
	stopped bool
	// exited is set once the run's leader has been reaped; settled once its
	// end is decided, after which its bound counts no more.
	exited  bool
	settled bool
	// watchers counts the watches of the run now open. armed is the arming the
	// no-watcher bound now counts from: it moves on each arm and disarm, so a
	// timer that fired just as a watcher arrived finds itself superseded.
	watchers int
	armed    uint64
	disarm   func()
	// unwatched is set once the bound passed and the run was told to end;
	// graceOver cancels the kill that follows it.
	unwatched bool
	graceOver func()
}

// Open opens the registry at ROOT. Every run a previous life of the service
// left running is killed and settled as lost, and every ended run past
// Retention is pruned.
func Open(root string, log *recordlog.Logger, clock func() time.Time) (*Registry, error) {
	const op = "tests.runs.open"
	if root == "" || log == nil || clock == nil {
		panic("runs: Open needs a root, a logger and a clock")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		log.Error(op, "the run registry's root could not be made", recordlog.Context{"root": root, "cause": err.Error()})
		return nil, err
	}
	r := &Registry{root: root, log: log, clock: clock, killGroup: childgroup.KillGroup, termGroup: terminateGroup, after: afterFunc, writeInput: writePrivate, live: map[string]*run{}}
	entries, err := os.ReadDir(root)
	if err != nil {
		log.Error(op, "the run registry's root could not be read", recordlog.Context{"root": root, "cause": err.Error()})
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			r.settleLeftover(e.Name())
		}
	}
	return r, nil
}

// settleLeftover settles one run a previous life left: lost when it never
// ended, pruned when it ended past Retention.
func (r *Registry) settleLeftover(id string) {
	const op = "tests.runs.open"
	fields := recordlog.Context{"run": id}
	if info, err := os.Stat(r.endPath(id)); err == nil {
		if r.clock().Sub(info.ModTime()) > Retention {
			if err := os.RemoveAll(r.dir(id)); err != nil {
				r.log.Error(op, "an ended run past its retention could not be pruned", withCause(fields, err))
				return
			}
			r.log.Debug(op, "pruned an ended run past its retention", fields)
		}
		return
	}
	rec, err := r.readRecord(id)
	if err == nil && rec.PGID > 0 {
		r.endLeftover(rec, fields)
	}
	r.removeInput(id, fields)
	end := End{Lost: true, LostDetail: "the test service stopped while the run was running"}
	if err := writeJSON(r.endPath(id), end); err != nil {
		r.log.Error(op, "a run a previous life of the service left running could not be settled as lost", withCause(fields, err))
		return
	}
	r.log.Info(op, "settled a run a previous life of the service left running as lost; its process group was ended", fields)
}

// endLeftover ends the group of a run a previous life left running: killed at
// once, or, for a run with a no-watcher bound, asked to end and killed once
// unwatchedKillGrace passes.
func (r *Registry) endLeftover(rec record, fields recordlog.Context) {
	const op = "tests.runs.open"
	kill := func() {
		if err := r.killGroup(rec.PGID); err != nil && !errors.Is(err, os.ErrProcessDone) {
			r.log.Error(op, "a run a previous life of the service left running could not be killed", withCause(fields, err))
		}
	}
	if rec.UnwatchedBound <= 0 {
		kill()
		return
	}
	if err := r.termGroup(rec.PGID); err != nil {
		if !errors.Is(err, os.ErrProcessDone) {
			r.log.Error(op, "a run a previous life of the service left running could not be told to end; it is killed at once", withCause(fields, err))
			kill()
		}
		return
	}
	r.after(unwatchedKillGrace, kill)
}

// Start starts SPEC and answers its id. A run whose command cannot be
// spawned is an error, and leaves no record.
func (r *Registry) Start(spec Spec) (string, error) {
	const op = "tests.runs.start"
	id, err := mintID()
	if err != nil {
		r.log.Error(op, "a run id could not be minted", recordlog.Context{"label": spec.Label, "cause": err.Error()})
		return "", err
	}
	fields := recordlog.Context{"run": id, "label": spec.Label, "dir": spec.Dir}
	if err := os.MkdirAll(r.dir(id), 0o755); err != nil {
		r.log.Error(op, "the run's directory could not be made", withCause(fields, err))
		return "", &StorageError{err: err}
	}
	out, err := os.OpenFile(r.outputPath(id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		r.log.Error(op, "the run's output could not be opened", withCause(fields, err))
		_ = os.RemoveAll(r.dir(id))
		return "", &StorageError{err: err}
	}
	argv := spec.Argv
	if spec.Input != nil {
		if err := r.writeInput(r.inputPath(id), spec.Input); err != nil {
			_ = out.Close()
			_ = os.RemoveAll(r.dir(id))
			r.log.Error(op, "the run's input file could not be written", withCause(fields, err))
			return "", &StorageError{err: err}
		}
		argv = append(append([]string(nil), spec.Argv...), r.inputPath(id))
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = spec.Dir
	cmd.Env = append(childgroup.ScrubRepositorySelectors(os.Environ()), spec.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// THE RUN WRITES INTO A PIPE OF ITS OWN, not exec's StdoutPipe, so the
	// leader's exit is read apart from the pipe's end (follow): a member of
	// the group still holding the pipe never keeps the leader unreaped.
	pipe, writeEnd, err := os.Pipe()
	if err != nil {
		_ = out.Close()
		_ = os.RemoveAll(r.dir(id))
		r.log.Error(op, "the run's output pipe could not be made", withCause(fields, err))
		return "", &StorageError{err: err}
	}
	cmd.Stdout = writeEnd
	cmd.Stderr = writeEnd
	started := r.clock()
	err = cmd.Start()
	// The child holds its own copy of the write end; this process's copy is
	// closed, so the pipe ends once every member of the group has let go.
	_ = writeEnd.Close()
	if err != nil {
		_ = pipe.Close()
		_ = out.Close()
		_ = os.RemoveAll(r.dir(id))
		r.log.Warn(op, "the run's command could not be started", withCause(fields, err))
		return "", &UnstartableError{err: err}
	}
	rec := record{Dir: spec.Dir, Argv: argv, Label: spec.Label, PGID: cmd.Process.Pid, StartedAt: started, UnwatchedBound: spec.UnwatchedBound}
	if err := writeJSON(r.recordPath(id), rec); err != nil {
		// A RUN WITH NO RECORD OF ITS GROUP could not be killed by the next
		// life of the service, so it is not left running.
		_ = childgroup.KillGroup(cmd.Process.Pid)
		_ = cmd.Wait()
		_ = pipe.Close()
		_ = out.Close()
		_ = os.RemoveAll(r.dir(id))
		r.log.Error(op, "the run's record could not be written; the run was killed", withCause(fields, err))
		return "", &StorageError{err: err}
	}
	live := &run{id: id, pgid: cmd.Process.Pid, bound: spec.UnwatchedBound, changed: make(chan struct{})}
	r.mu.Lock()
	r.live[id] = live
	r.mu.Unlock()
	r.log.Info(op, "started a run", recordlog.Context{"run": id, "label": spec.Label, "dir": spec.Dir, "pgid": cmd.Process.Pid,
		"unwatched_bound_seconds": spec.UnwatchedBound.Seconds()})
	// NOBODY WATCHES A RUN JUST STARTED, so its bound counts from here.
	live.mu.Lock()
	r.arm(live)
	live.mu.Unlock()
	go r.follow(live, cmd, pipe, out, started, fields)
	return id, nil
}

// follow copies the run's output into output.log line by line, waking every
// watcher on each, and records the run's end once it exits.
//
// A STOPPED RUN'S GROUP IS KILLED AGAIN ONCE ITS LEADER IS REAPED. Stop's kill
// can land while the leader is mid-fork, and the child it was forking can join
// the group after the kill read the group's members, holding the run's output
// pipe open forever. A reaped leader has finished every fork it made, so a
// kill of the group then reaches every member (reapLeader).
func (r *Registry) follow(live *run, cmd *exec.Cmd, pipe *os.File, out *os.File, started time.Time, fields recordlog.Context) {
	const op = "tests.runs.follow"
	defer pipe.Close()
	leader := make(chan error, 1)
	go r.reapLeader(live, cmd, leader, fields)
	reader := bufio.NewReader(pipe)
	var writeErr error
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				line += "\n"
			}
			if _, werr := out.WriteString(line); werr != nil && writeErr == nil {
				writeErr = werr
				r.log.Error(op, "a line of the run could not be recorded; the run goes on, and its watchers miss what follows", withCause(fields, werr))
			}
			if writeErr == nil {
				live.wake(func() { live.written++ })
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				r.log.Error(op, "the run's output could not be read to its end", withCause(fields, err))
			}
			break
		}
	}
	waitErr := <-leader
	end := End{ExitCode: -1, Wall: r.clock().Sub(started)}
	if state := cmd.ProcessState; state != nil {
		end.ExitCode = state.ExitCode()
		end.CPU = state.UserTime() + state.SystemTime()
	}
	if waitErr != nil {
		var exit *exec.ExitError
		if !errors.As(waitErr, &exit) {
			r.log.Error(op, "the run's exit could not be read", withCause(fields, waitErr))
		}
	}
	if err := out.Close(); err != nil {
		r.log.Error(op, "the run's output could not be closed", withCause(fields, err))
	}
	r.removeInput(live.id, fields)
	live.mu.Lock()
	end.Stopped = live.stopped || live.unwatched
	if live.unwatched {
		end.UnwatchedBound = live.bound
	}
	live.settled = true
	r.disarm(live)
	graceOver := live.graceOver
	live.mu.Unlock()
	if graceOver != nil {
		// THE RUN ENDED WITHIN ITS GRACE. A member that let go of its output
		// without ending is killed now.
		graceOver()
		if err := r.killGroup(live.pgid); err != nil && !errors.Is(err, os.ErrProcessDone) {
			r.log.Error(op, "what an unwatched run left of its group could not be killed", withCause(fields, err))
		}
	}
	if err := writeJSON(r.endPath(live.id), end); err != nil {
		r.log.Error(op, "the run's end could not be recorded; its watchers are told it from memory, and a later life of the service reads it as lost", withCause(fields, err))
	}
	r.log.Info(op, "the run ended", recordlog.Context{"run": live.id, "label": fields["label"], "exit_code": end.ExitCode,
		"stopped": end.Stopped, "wall_seconds": end.Wall.Seconds(), "cpu_seconds": end.CPU.Seconds()})
	live.wake(func() { live.end = &end })
	r.mu.Lock()
	delete(r.live, live.id)
	r.mu.Unlock()
}

// reapLeader waits for the run's leader to exit and hands Wait's answer to
// LEADER. A run stopped by then has its group killed again: the leader's
// forks have all finished, so no member the stop's kill missed is left
// holding the output pipe (follow).
func (r *Registry) reapLeader(live *run, cmd *exec.Cmd, leader chan<- error, fields recordlog.Context) {
	const op = "tests.runs.reap"
	err := cmd.Wait()
	var stopped bool
	live.wake(func() {
		live.exited = true
		stopped = live.stopped
	})
	if stopped {
		if kerr := r.killGroup(live.pgid); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
			r.log.Error(op, "a stopped run's group could not be killed once its leader exited; a member left holds its output open",
				withCause(recordlog.Context{"run": live.id, "label": fields["label"], "pgid": live.pgid}, kerr))
		}
	}
	leader <- err
}

// wake applies CHANGE under the run's lock and wakes every watcher.
func (l *run) wake(change func()) {
	l.mu.Lock()
	change()
	old := l.changed
	l.changed = make(chan struct{})
	l.mu.Unlock()
	close(old)
}

// arm starts the count of LIVE's no-watcher bound, when it has one and can
// still be stopped. live.mu is held.
func (r *Registry) arm(live *run) {
	if live.bound <= 0 || live.watchers > 0 || live.settled || live.stopped || live.unwatched {
		return
	}
	r.disarm(live)
	armed := live.armed
	live.disarm = r.after(live.bound, func() { r.expire(live, armed) })
}

// disarm ends the count of LIVE's no-watcher bound. live.mu is held.
func (r *Registry) disarm(live *run) {
	if live.disarm != nil {
		live.disarm()
		live.disarm = nil
	}
	live.armed++
}

// expire ends LIVE, its no-watcher bound having passed since arming ARMED: its
// group is sent SIGTERM, and killed once unwatchedKillGrace passes. A watcher
// that arrived since, or the run's end, disarmed it.
//
// A RUN WHOSE COMMAND HAS ALREADY EXITED ENDS AS IT EXITED: only the members
// its group left holding the output open are ended.
func (r *Registry) expire(live *run, armed uint64) {
	const op = "tests.runs.unwatched"
	live.mu.Lock()
	defer live.mu.Unlock()
	// EVERY ARRIVAL AND THE END DISARM, so a timer that fired as one landed
	// finds its arming superseded.
	if armed != live.armed || live.stopped {
		return
	}
	live.unwatched = !live.exited
	fields := recordlog.Context{"run": live.id, "pgid": live.pgid, "unwatched_bound_seconds": live.bound.Seconds()}
	if err := r.termGroup(live.pgid); err != nil && !errors.Is(err, os.ErrProcessDone) {
		r.log.Error(op, "a run nobody watched within its bound could not be told to end; it is killed after its grace", withCause(fields, err))
	} else {
		r.log.Info(op, "told a run nobody watched within its bound to end", fields)
	}
	live.graceOver = r.after(unwatchedKillGrace, func() { r.killUnwatched(live) })
}

// killUnwatched kills LIVE's group, its grace having passed. A kill that fails
// leaves the run going and its bound counting again, so it is tried again and
// the run's end is said as whatever really ends it.
func (r *Registry) killUnwatched(live *run) {
	const op = "tests.runs.unwatched"
	live.mu.Lock()
	defer live.mu.Unlock()
	if live.settled {
		return
	}
	fields := recordlog.Context{"run": live.id, "pgid": live.pgid, "unwatched_grace_seconds": unwatchedKillGrace.Seconds()}
	if err := r.killGroup(live.pgid); err != nil && !errors.Is(err, os.ErrProcessDone) {
		r.log.Error(op, "a run nobody watched within its bound could not be killed; it goes on", withCause(fields, err))
		live.unwatched, live.graceOver = false, nil
		r.arm(live)
		return
	}
	r.log.Info(op, "killed an unwatched run that had not ended within its grace", fields)
}

// watch counts one watch of LIVE open, and answers the call that counts it
// closed: while any is open the no-watcher bound does not count.
func (r *Registry) watch(live *run) (closed func()) {
	live.mu.Lock()
	live.watchers++
	r.disarm(live)
	live.mu.Unlock()
	return func() {
		live.mu.Lock()
		live.watchers--
		r.arm(live)
		live.mu.Unlock()
	}
}

// Stop kills run ID's process group. A run already ended is left as it
// ended.
func (r *Registry) Stop(id string) error {
	const op = "tests.runs.stop"
	r.mu.Lock()
	live, running := r.live[id]
	r.mu.Unlock()
	if !running {
		if _, err := os.Stat(r.endPath(id)); err == nil {
			r.log.Debug(op, "a stop reached a run that had already ended; it is left as it ended", recordlog.Context{"run": id})
			return nil
		}
		return ErrUnknownRun
	}
	live.mu.Lock()
	live.stopped = true
	live.mu.Unlock()
	if err := r.killGroup(live.pgid); err != nil && !errors.Is(err, os.ErrProcessDone) {
		r.log.Error(op, "the run's process group could not be killed", recordlog.Context{"run": id, "pgid": live.pgid, "cause": err.Error()})
		return err
	}
	r.log.Info(op, "stopped a run; its process group was killed", recordlog.Context{"run": id, "pgid": live.pgid})
	return nil
}

// Watch tells EMIT every line of run ID from line FROM on (one when zero),
// in order, then each new one as the run writes it, then the run's end. It
// returns when the end was told, when EMIT fails, or when ctx ends.
func (r *Registry) Watch(ctx context.Context, id string, from uint64, emit func(Event) error) error {
	if from == 0 {
		from = 1
	}
	r.mu.Lock()
	live, running := r.live[id]
	r.mu.Unlock()
	if running {
		defer r.watch(live)()
	}
	file, err := os.Open(r.outputPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return ErrUnknownRun
	}
	if err != nil {
		return &StorageError{err: err}
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var number uint64
	// readTo tells every complete line through line LIMIT.
	readTo := func(limit uint64) error {
		for number < limit {
			line, err := reader.ReadString('\n')
			if err != nil {
				return &StorageError{err: fmt.Errorf("line %d of %d: %w", number+1, limit, err)}
			}
			number++
			if number >= from {
				if err := emit(Event{Number: number, Text: line[:len(line)-1]}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if !running {
		end, err := r.readEnd(id)
		if errors.Is(err, os.ErrNotExist) {
			// ENDED BETWEEN THE TWO READS: its end is written before it
			// leaves the live set, so a run neither live nor ended is the
			// end's write having failed. Its watchers were told from memory.
			return &StorageError{err: fmt.Errorf("run %s is neither running nor ended", id)}
		}
		if err != nil {
			return &StorageError{err: err}
		}
		for {
			line, err := reader.ReadString('\n')
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return &StorageError{err: err}
			}
			number++
			if number >= from {
				if err := emit(Event{Number: number, Text: line[:len(line)-1]}); err != nil {
					return err
				}
			}
		}
		return emit(Event{End: &end})
	}
	for {
		live.mu.Lock()
		written, end, changed := live.written, live.end, live.changed
		live.mu.Unlock()
		if err := readTo(written); err != nil {
			return err
		}
		if end != nil {
			return emit(Event{End: end})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// StorageError is a run's record that could not be written or read.
type StorageError struct{ err error }

func (e *StorageError) Error() string { return "runs: storage: " + e.err.Error() }
func (e *StorageError) Unwrap() error { return e.err }

// UnstartableError is a run whose command could not be spawned.
type UnstartableError struct{ err error }

func (e *UnstartableError) Error() string { return "runs: unstartable: " + e.err.Error() }
func (e *UnstartableError) Unwrap() error { return e.err }

func (r *Registry) dir(id string) string        { return filepath.Join(r.root, id) }
func (r *Registry) recordPath(id string) string { return filepath.Join(r.root, id, "run.json") }
func (r *Registry) outputPath(id string) string { return filepath.Join(r.root, id, "output.log") }
func (r *Registry) inputPath(id string) string  { return filepath.Join(r.root, id, "input") }
func (r *Registry) endPath(id string) string    { return filepath.Join(r.root, id, "end.json") }

func (r *Registry) readRecord(id string) (record, error) {
	var rec record
	body, err := os.ReadFile(r.recordPath(id))
	if err != nil {
		return rec, err
	}
	return rec, json.Unmarshal(body, &rec)
}

func (r *Registry) readEnd(id string) (End, error) {
	var end End
	body, err := os.ReadFile(r.endPath(id))
	if err != nil {
		return end, err
	}
	return end, json.Unmarshal(body, &end)
}

// removeInput removes run ID's input file, if its start gave one.
func (r *Registry) removeInput(id string, fields recordlog.Context) {
	if err := os.Remove(r.inputPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		r.log.Error("tests.runs.input", "an ended run's input file could not be removed", withCause(fields, err))
	}
}

// terminateGroup sends every process of group PGID SIGTERM; a group with none
// left is os.ErrProcessDone.
func terminateGroup(pgid int) error {
	err := syscall.Kill(-pgid, syscall.SIGTERM)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// writePrivate writes a run's input file, readable by the service alone.
func writePrivate(path string, body []byte) error { return os.WriteFile(path, body, 0o600) }

// afterFunc is the registry's clock of a no-watcher bound.
func afterFunc(d time.Duration, f func()) func() {
	t := clock.System{}.AfterFunc(d, f)
	return func() { t.Stop() }
}

// writeJSON writes V to PATH through a temporary file and a rename, so a
// reader never sees half of it.
func writeJSON(path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func mintID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func withCause(fields recordlog.Context, err error) recordlog.Context {
	out := make(recordlog.Context, len(fields)+1)
	for k, v := range fields {
		out[k] = v
	}
	out["cause"] = err.Error()
	return out
}
