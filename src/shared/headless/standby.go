package headless

import (
	"fmt"
	"maps"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/logging/clock"
)

// Standby keeps at most ONE process started ahead of its question (Prepared),
// for a question the person is probably about to ask: most of a short answer's
// wait is the process starting.
//
// THE PROCESS HOLDS NOTHING OF ANY QUESTION until it is asked. OWNER is what
// it was started for, which says whose end stops it and which owner gets no
// second one.
//
// It is stopped when its owner has said nothing for Idle, when its owner
// drops it, when an owner billing another account root needs the slot, and at
// Close. One is about 110MB, so none is ever kept for a question nobody is
// about to ask.
type Standby[Owner comparable] struct {
	cfg StandbyConfig

	mu sync.Mutex
	// held is the process waiting now, nil when none is.
	held *standing[Owner]
	// failed is the owner whose process could not be kept, nil until one
	// could not: it gets no other, so a CLI that cannot run fails once an
	// owner rather than once a Start.
	failed *Owner
	closed bool
}

// StandbyConfig is what one Standby is for.
type StandbyConfig struct {
	// Op is the operation its records carry.
	Op string
	// Prepare starts one process billing configDir (Preparer.Prepare).
	Prepare func(configDir string) (Prepared, error)
	// Idle is how long a process waits after its owner's last Start.
	Idle time.Duration
	// IdleReason words the stop at Idle, for the record.
	IdleReason string
	Clock      clock.Scheduler
	Log        dlog.Logger
}

// standing is one process waiting for its question.
type standing[Owner comparable] struct {
	process   Prepared
	owner     Owner
	configDir string
	// fields are the owner's, for the records.
	fields dlog.Context
	// started is the owner's last Start.
	started time.Time
	idle    clock.Callback
}

// NewStandby builds an empty slot. A config that leaves anything out is a
// caller's bug.
func NewStandby[Owner comparable](cfg StandbyConfig) *Standby[Owner] {
	if cfg.Op == "" || cfg.Prepare == nil || cfg.Idle <= 0 || cfg.IdleReason == "" || cfg.Clock == nil || cfg.Log == nil {
		panic(fmt.Sprintf("headless: a standby needs every field of its config, and has %+v", cfg))
	}
	return &Standby[Owner]{cfg: cfg}
}

// Start makes a process billing configDir ready for owner, or hands owner the
// one that waits and keeps it longer. It waits for nothing. fields are the
// owner's, for the records.
func (s *Standby[Owner]) Start(owner Owner, configDir string, fields dlog.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || (s.failed != nil && *s.failed == owner) {
		return
	}
	if s.held != nil {
		if s.held.configDir == configDir {
			s.held.owner, s.held.fields, s.held.started = owner, fields, s.cfg.Clock.Now()
			return
		}
		s.stop("a question billed to another account is expected")
	}
	process, err := s.cfg.Prepare(configDir)
	if err != nil {
		s.failed = &owner
		why := with(fields, "cause", err.Error())
		if CauseOf(err) == CauseGuardRefused {
			s.cfg.Log.Debug(s.cfg.Op, "vendor calls are forbidden here, so no process is kept ready", why)
			return
		}
		s.cfg.Log.Error(s.cfg.Op, "could not start a vendor process ahead of its question; the question starts its own", why)
		return
	}
	w := &standing[Owner]{process: process, owner: owner, configDir: configDir, fields: fields, started: s.cfg.Clock.Now()}
	w.idle = s.cfg.Clock.AfterFunc(s.cfg.Idle, func() { s.idled(w) })
	s.held = w
	inflight.Standing(func() {
		<-process.Ended()
		s.ended(w)
	})
	s.cfg.Log.Info(s.cfg.Op, "started a vendor process ahead of its question", fields)
}

// Take hands over the process that waits, whoever it was started for, nil when
// none does. The caller asks it.
func (s *Standby[Owner]) Take() Prepared {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		return nil
	}
	return s.release().process
}

// TakeFor hands over the process that waits for owner and bills configDir, nil
// when none does: a question is never billed to an account it was not asked
// under.
func (s *Standby[Owner]) TakeFor(owner Owner, configDir string) Prepared {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil || s.held.owner != owner || s.held.configDir != configDir {
		return nil
	}
	return s.release().process
}

// Drop stops the process that waits for owner, whose question will not come,
// for reason. Another owner's is left.
func (s *Standby[Owner]) Drop(owner Owner, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != nil && s.held.owner == owner {
		s.stop(reason)
	}
}

// Close stops the process that waits, and starts no other.
func (s *Standby[Owner]) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.held != nil {
		s.stop("the daemon is exiting")
	}
}

// release empties the slot. The caller holds the lock and has seen it full.
func (s *Standby[Owner]) release() *standing[Owner] {
	w := s.held
	s.held = nil
	w.idle.Stop()
	return w
}

// stop ends the process that waits, unasked, for reason. The caller holds the
// lock and has seen the slot full.
func (s *Standby[Owner]) stop(reason string) {
	w := s.release()
	w.process.Discard()
	s.cfg.Log.Info(s.cfg.Op, "stopped the vendor process no question reached", with(w.fields, "reason", reason))
}

// idled stops w once its owner has said nothing for Idle, and waits out the
// rest of it when the owner has.
func (s *Standby[Owner]) idled(w *standing[Owner]) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != w {
		return
	}
	if left := s.cfg.Idle - s.cfg.Clock.Now().Sub(w.started); left > 0 {
		w.idle = s.cfg.Clock.AfterFunc(left, func() { s.idled(w) })
		return
	}
	s.stop(s.cfg.IdleReason)
}

// ended drops w once its process has exited. One that exited while it waited
// did so by itself, which the client has recorded.
func (s *Standby[Owner]) ended(w *standing[Owner]) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != w {
		return
	}
	owner := s.release().owner
	s.failed = &owner
}

// with is fields and one more, leaving the owner's own as they were.
func with(fields dlog.Context, key, value string) dlog.Context {
	out := maps.Clone(fields)
	if out == nil {
		out = dlog.Context{}
	}
	out[key] = value
	return out
}
