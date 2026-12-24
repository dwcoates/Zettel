package classifier

import (
	"sync"
	"time"

	"zettel/daemon/internal/clock"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
)

// opReady files the records of the classifier process kept ready.
const opReady = "daemon.classifier.ready"

// readyIdleBound is how long a ready process waits after the composer's last
// edit before it is stopped.
//
// MEASURED on the user's own typing (2026-12-23): the composer edit reports
// and the prompts sent behind a running turn in the daemon's logs. 98.4% of
// 103,145 edits came within 10s of the one before, and with this bound 31 of
// the 33 prompts that were typed would have found a process started at least
// 2s before they were sent, which is what one takes to start. A bound of 20,
// 30, 60 or 90s finds the same 31, 120s and 300s one more, and each holds
// about 110MB for that long after the person walked away.
const readyIdleBound = 10 * time.Second

// standby keeps at most ONE classifier process started ahead of its question,
// so a prompt typed while a turn runs is judged without waiting for a process
// to start. One for the whole daemon is one per account root: every
// classification bills the environment's own.
//
// THE PROCESS HOLDS NOTHING OF ANY PROMPT until it is asked, so whichever
// workspace's prompt comes first takes it, whoever's typing started it. It
// answers one question and exits (headless.Prepared), and the next edit starts
// another.
//
// It is stopped when nobody has typed for readyIdleBound, when the turn it
// was started behind closes, and at close.
type standby struct {
	prepare func() (headless.Prepared, error)
	log     dlog.Logger
	clock   clock.Scheduler

	mu sync.Mutex
	// held is the process waiting now, nil when none is.
	held *waiting
	// failed is the turn whose process could not be kept: it gets no other, so
	// a CLI that cannot run fails once a turn rather than once an edit.
	failed ids.TurnID
	closed bool
}

// waiting is one process waiting for its question.
type waiting struct {
	process headless.Prepared
	// ws and turn are the workspace last typed in and its running turn.
	ws   ids.WorkspaceID
	turn ids.TurnID
	// edited is when that was.
	edited time.Time
	idle   clock.Timer
}

// start makes a process ready behind ws's running turn, or keeps the one that
// waits ready longer. It waits for nothing.
func (s *standby) start(ws ids.WorkspaceID, turn ids.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.failed == turn {
		return
	}
	if s.held != nil {
		s.held.ws, s.held.turn, s.held.edited = ws, turn, s.clock.Now()
		return
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn": string(turn)}
	process, err := s.prepare()
	if err != nil {
		s.failed = turn
		fields["cause"] = err.Error()
		if headless.CauseOf(err) == headless.CauseGuardRefused {
			s.log.Debug(opReady, "vendor calls are forbidden here, so no classifier process is kept ready", fields)
			return
		}
		s.log.Error(opReady, "could not start a classifier process ahead of the next prompt; that prompt starts its own", fields)
		return
	}
	w := &waiting{process: process, ws: ws, turn: turn, edited: s.clock.Now()}
	w.idle = s.clock.AfterFunc(readyIdleBound, func() { s.idled(w) })
	s.held = w
	inflight.Standing(func() {
		<-process.Ended()
		s.ended(w)
	})
	s.log.Info(opReady, "started a classifier process ahead of the next prompt", fields)
}

// take hands over the process that waits, nil when none does. The caller asks
// it.
func (s *standby) take() headless.Prepared {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		return nil
	}
	return s.release().process
}

// release empties the slot. The caller holds the lock and has seen it full.
func (s *standby) release() *waiting {
	w := s.held
	s.held = nil
	w.idle.Stop()
	return w
}

// stop ends the process that waits, unasked, for reason. The caller holds the
// lock and has seen the slot full.
func (s *standby) stop(reason string) {
	w := s.release()
	w.process.Discard()
	s.log.Info(opReady, "stopped the classifier process no prompt asked", dlog.Context{
		dlog.KeyWorkspaceID: string(w.ws), "turn": string(w.turn), "reason": reason,
	})
}

// idled stops w once nobody has typed for readyIdleBound, and waits out the
// rest of the bound when somebody has.
func (s *standby) idled(w *waiting) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != w {
		return
	}
	if left := readyIdleBound - s.clock.Now().Sub(w.edited); left > 0 {
		w.idle = s.clock.AfterFunc(left, func() { s.idled(w) })
		return
	}
	s.stop("nobody typed for " + readyIdleBound.String())
}

// ended drops w once its process has exited. One that exited while it waited
// did so by itself, which the headless client has recorded.
func (s *standby) ended(w *waiting) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != w {
		return
	}
	s.failed = s.release().turn
}

// turnClosed stops the process started behind turn, which nothing sent from
// now on is judged against.
func (s *standby) turnClosed(turn ids.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != nil && s.held.turn == turn {
		s.stop("the running turn closed")
	}
}

// close stops the process that waits and starts no other.
func (s *standby) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.held != nil {
		s.stop("the daemon is exiting")
	}
}
