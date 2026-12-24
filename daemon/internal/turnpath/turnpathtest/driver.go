// Package turnpathtest drives the daemon's turn path (internal/turnpath) in
// memory: a test submits a prompt, serves the frames a shim would, and reads
// what the feed, the footer, the roster row and the held tray show, in about
// the time the parts themselves take. No daemon, shim process, repository or
// log file is made.
//
//	d := turnpathtest.New(t)
//	ws := d.OpenWorkspace("feature")
//	running := ws.Submit("first")
//	ws.Submit("second")          // held: the first turn still runs
//	ws.Expect("with the second held", turnpathtest.Shown{...})
//	ws.Answer("done")            // the first turn ends; the second is sent
//
// EVERYTHING IS PRODUCTION'S OWN but the outside: the Path is built by
// turnpath.New, exactly as cmd/zettel builds it, the session watcher is the
// real one, and the state client is the real one on an in-memory database. The
// shim (shim.go) and the components turnpath.Deps names (outside.go) are fakes.
//
// EVERY CALL OF THE DRIVER IS ONE STEP, and a step is over once everything it
// caused is done: every frame it served is routed, and no work counted in
// flight is left (internal/inflight, which the daemon's own idle barrier
// waits on). So a test reads a view straight after a call, and nothing here
// waits on time: the clock (Outside.Clock) moves only when the test calls
// Advance.
//
// WHAT A TEST SERVES: Say, Answer, Fail and End for the main agent, and Serve,
// ServeIn, ServeUpdate and ServeBash for any other frame, whose usual shapes
// are in frames.go. The shim says nothing by itself but its opening frames,
// each started turn's prompt, and the end of a turn the queue interrupted: a
// changed model or permission mode, for one, is the test's to serve.
//
// WHAT IT HAS NO WAY TO DO: cut a watch's stream, or end a session once it is
// up. A test of either belongs to internal/sessionwatcher or to the daemon's
// integration suite.
//
// ONE DRIVER RUNS AT A TIME IN A TEST PROCESS: work no workspace owns is counted
// for the whole process, so a test that uses a driver never calls t.Parallel.
//
// A STEP FAILS AT ITS CAUSE. A WARN or an ERROR record the test did not expect
// (ExpectWarnings) fails the step that wrote it, naming the record.
package turnpathtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/turnpath"
)

// stepBound bounds one step. A step takes a few milliseconds of CPU (a frame
// routes and draws in well under one, measured 2026-11-20), so this is the
// fallback for a hang, never the channel a failure takes.
const stepBound = 10 * time.Second

// Driver is one turn path and everything outside it.
type Driver struct {
	*Outside
	// Path is the turn path under test. A test calls its parts through Do, so
	// that what the call causes is over when it returns.
	Path *turnpath.Path

	t      *testing.T
	ctx    context.Context
	serves *serves

	mu         sync.Mutex
	workspaces map[ids.WorkspaceID]*Workspace
	// expected is the operations of the warnings the test expects, and
	// anyWarning set when the test judges every record itself.
	expected   []string
	anyWarning bool
}

// New builds a turn path in memory. It ends with the test.
func New(t *testing.T) *Driver {
	t.Helper()
	return NewWith(t, nil)
}

// NewWith is New with CHANGE made to the turn path's dependencies before it is
// built, for a test whose subject is one of them.
func NewWith(t *testing.T, change func(*turnpath.Deps)) *Driver {
	t.Helper()
	d, deps := newDriver(t)
	if change != nil {
		change(&deps)
	}
	path, err := turnpath.New(deps)
	if err != nil {
		t.Fatalf("turnpathtest: build the turn path: %v", err)
	}
	d.Path = path
	return d
}

// Deps answers a complete set of the turn path's dependencies, for a test of
// the constructor itself.
func Deps(t *testing.T) turnpath.Deps {
	t.Helper()
	_, deps := newDriver(t)
	return deps
}

// newDriver builds the driver and the dependencies its path is built with.
func newDriver(t *testing.T) (*Driver, turnpath.Deps) {
	t.Helper()
	outside := newOutside(t)
	ctx, cancel := context.WithCancel(context.Background())
	d := &Driver{
		Outside: outside, t: t, ctx: ctx, serves: newServes(),
		workspaces: map[ids.WorkspaceID]*Workspace{},
	}
	// THE SESSIONS END BEFORE THE STATE CLOSES (cleanups run newest first), so
	// no part writes to a closed database.
	t.Cleanup(func() {
		d.closeSessions()
		outside.closePacing()
		cancel()
	})
	return d, outside.deps(ctx, t, d.sessions)
}

// sessions is turnpath.Deps.Sessions: the driver's workspaces, as the watchers
// and the queue reach them.
func (d *Driver) sessions(wiring turnpath.SessionWiring) (turnpath.Sessions, error) {
	up := func(ws ids.WorkspaceID) bool {
		_, ok := d.watcher(ws)
		return ok
	}
	return turnpath.Sessions{
		State:   wiring.State,
		History: histories{of: d.shimOf, told: d.Told},
		Client: func(ws ids.WorkspaceID) (promptqueue.Sender, bool) {
			shim, ok := d.shimOf(ws)
			if !ok || !up(ws) {
				return nil, false
			}
			return sender{shim: shim}, true
		},
		Watcher: func(ws ids.WorkspaceID) (promptqueue.Watcher, bool) {
			w, ok := d.watcher(ws)
			return w, ok
		},
		Revive: func(ctx context.Context, ws ids.WorkspaceID) error {
			w, ok := d.workspace(ws)
			if !ok {
				return fmt.Errorf("turnpathtest: no workspace %s to revive", ws)
			}
			d.Told.note("Sessions.Revive", ws, nil)
			return w.bringUp(ctx, wiring)
		},
		SessionStarted: up,
		SessionAbsent:  func(ws ids.WorkspaceID) bool { return !up(ws) },
		StandDowns:     func(ids.WorkspaceID) uint64 { return 0 },
		ColdGate: func(ids.WorkspaceID) (string, promptqueue.GateState) {
			return "", promptqueue.GateNone
		},
		TurnBanners: turnBanners{d.Told},
		Commits:     commits{d.Told},
	}, nil
}

func (d *Driver) workspace(ws ids.WorkspaceID) (*Workspace, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w, ok := d.workspaces[ws]
	return w, ok
}

func (d *Driver) shimOf(ws ids.WorkspaceID) (*shim, bool) {
	w, ok := d.workspace(ws)
	if !ok {
		return nil, false
	}
	return w.shim, true
}

func (d *Driver) watcher(ws ids.WorkspaceID) (sessionwatcher.Watcher, bool) {
	w, ok := d.workspace(ws)
	if !ok {
		return nil, false
	}
	return w.sessionWatcher()
}

// closeSessions closes every session's watcher and waits for the work left in
// flight.
func (d *Driver) closeSessions() {
	d.mu.Lock()
	workspaces := make([]*Workspace, 0, len(d.workspaces))
	for _, w := range d.workspaces {
		workspaces = append(workspaces, w)
	}
	d.mu.Unlock()
	err := d.step(func(context.Context) error {
		for _, w := range workspaces {
			if watcher, ok := w.sessionWatcher(); ok {
				if err := watcher.Close(); err != nil {
					return fmt.Errorf("close the session watcher of %s: %w", w.ID, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		d.t.Errorf("turnpathtest: end the sessions: %v", err)
	}
}

// ---- warnings ----

// ExpectWarnings names operations whose warnings and errors the test
// provokes. A test names them BEFORE the step that writes them: an unexpected
// one fails its step at once.
func (d *Driver) ExpectWarnings(operations ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expected = append(d.expected, operations...)
}

// JudgesItsOwnWarnings lets every warning stand, for a test that asserts on
// the whole set of them itself.
func (d *Driver) JudgesItsOwnWarnings() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.anyWarning = true
}

// Warnings answers every warning and error written so far, in order.
func (d *Driver) Warnings() []dlog.Record {
	return dlog.FilterRecords(d.Log.Records(), dlog.RecordQuery{Match: isWarning})
}

func isWarning(r dlog.Record) bool {
	return r.Level == dlog.LevelWarn || r.Level == dlog.LevelError
}

// unexpected reports a warning no declaration covers.
func (d *Driver) unexpected(r dlog.Record) bool {
	if !isWarning(r) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.anyWarning && !slices.Contains(d.expected, r.Operation)
}

// ---- steps ----

// Do runs ACT as one step: it returns once everything ACT caused is over. ACT
// runs on a goroutine of its own, so it answers its failure rather than
// failing the test itself. WHAT names the step in a failure.
func (d *Driver) Do(what string, act func(ctx context.Context) error) {
	d.t.Helper()
	if err := d.step(act); err != nil {
		d.t.Fatalf("turnpathtest: %s: %v", what, err)
	}
}

// Advance moves the clock by BY, running every callback that came due, as one
// step.
func (d *Driver) Advance(by time.Duration) {
	d.t.Helper()
	d.Do("advance the clock by "+by.String(), func(context.Context) error {
		d.Clock.Advance(by)
		return nil
	})
}

// step runs ACT and serves what the shims owe until nothing is left in
// flight. An unexpected record is the answer whatever else failed: it is the
// cause, and a serve or an act that failed is what followed from it.
func (d *Driver) step(act func(context.Context) error) error {
	err := d.runStep(act)
	if r, bad := dlog.FindRecord(d.Log.Records(), dlog.RecordQuery{Match: d.unexpected}); bad {
		return unexpectedRecord(r, err)
	}
	return err
}

func (d *Driver) runStep(act func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(d.ctx, stepBound)
	// THE STEP'S OWN WAITS END WITH IT: both watch ctx, and neither is counted
	// in flight, since the step is what waits for that count.
	var waits sync.WaitGroup
	defer func() {
		cancel()
		waits.Wait()
	}()
	fault := make(chan struct{})
	waits.Add(1)
	// inflight: joined
	go func() {
		defer waits.Done()
		if _, err := d.Log.Await(ctx, dlog.RecordQuery{Match: d.unexpected}); err == nil {
			close(fault)
		}
	}()

	// THE ACT AND EVERY SERVE RUN COUNTED, one serve at a time, so the select
	// below hears a fault while either still runs, and the step is idle only
	// once both are over.
	var serving bool
	var idle chan error
	acted, served := make(chan error, 1), make(chan error, 1)
	serve := func(owed serve) {
		// WHAT IS SERVED IS NEW WORK, so an idle wait begun before it says
		// nothing: only one begun after the serve may end the step.
		serving, idle = true, nil
		inflight.Go(func() {
			if err := owed.serve(); err != nil {
				served <- fmt.Errorf("serve %s: %w", owed.what, err)
				return
			}
			served <- nil
		})
	}
	inflight.Go(func() { acted <- act(ctx) })
	for {
		if !serving {
			if owed, ok := d.serves.take(false); ok {
				serve(owed)
			}
		}
		if acted == nil && !serving && idle == nil {
			idle = make(chan error, 1)
			waits.Add(1)
			// inflight: joined
			go func(idle chan<- error) {
				defer waits.Done()
				idle <- inflight.Default.AwaitIdleFor(ctx, d.workspaceIDs())
			}(idle)
		}
		select {
		case <-d.serves.arrived:
		case err := <-acted:
			if err != nil {
				return err
			}
			acted = nil
		case err := <-served:
			if err != nil {
				return err
			}
			serving = false
		case <-fault:
			return errUnexpected
		case err := <-idle:
			if err != nil {
				return d.neverEnded(err)
			}
			idle = nil
			owed, ok := d.serves.take(true)
			if !ok {
				return nil
			}
			serve(owed)
		case <-ctx.Done():
			return d.neverEnded(ctx.Err())
		}
	}
}

// errUnexpected ends a step at its first unexpected record, which step names.
var errUnexpected = errors.New("the step ended there")

// unexpectedRecord names the record R that failed a step, and what the step
// answered, THEN, when that was a failure too.
func unexpectedRecord(r dlog.Record, then error) error {
	err := fmt.Errorf("an unexpected %s record of %s: %q %v (a test that provokes it names its operation with ExpectWarnings first)", r.Level, r.Operation, r.Message, r.Context)
	if then == nil || errors.Is(then, errUnexpected) {
		return err
	}
	return fmt.Errorf("%w; then: %w", err, then)
}

// neverEnded says what a step that ran out its bound was still waiting for.
func (d *Driver) neverEnded(cause error) error {
	n, sites := inflight.Default.InFlightFor(d.workspaceIDs())
	return fmt.Errorf("the step never ended (%w): %d piece(s) of work in flight, begun at %s", cause, n, strings.Join(sites, ", "))
}

func (d *Driver) workspaceIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.workspaces))
	for ws := range d.workspaces {
		out = append(out, string(ws))
	}
	return out
}

// serves is what the shims owe the watchers: the opening frames of a watch
// that opened, the end of a turn that was killed. Whatever goroutine caused
// it only leaves it here, and the step serves them one at a time.
type serves struct {
	mu    sync.Mutex
	first []serve
	later []serve
	// arrived holds one token while something may be owed.
	arrived chan struct{}
}

type serve struct {
	what  string
	serve func() error
}

func newServes() *serves { return &serves{arrived: make(chan struct{}, 1)} }

// now owes RUN at once, while the step's other work goes on.
func (s *serves) now(what string, run func() error) { s.owe(&s.first, what, run) }

// after owes RUN once everything the step has caused so far is over.
func (s *serves) after(what string, run func() error) { s.owe(&s.later, what, run) }

func (s *serves) owe(queue *[]serve, what string, run func() error) {
	s.mu.Lock()
	*queue = append(*queue, serve{what: what, serve: run})
	s.mu.Unlock()
	select {
	case s.arrived <- struct{}{}:
	default:
	}
}

// take answers the oldest thing owed at once, or with IDLE, when nothing is,
// the oldest one owed after the rest.
func (s *serves) take(idle bool) (serve, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue := &s.first
	if len(s.first) == 0 && idle {
		queue = &s.later
	}
	if len(*queue) == 0 {
		return serve{}, false
	}
	next := (*queue)[0]
	*queue = (*queue)[1:]
	return next, true
}
