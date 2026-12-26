package dlog

import (
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"zettel/logging/logsite"
)

// Holdback keeps every record written through it while a lock is held, until
// the lock is released. It is for a lock every workspace waits behind.
//
// A RECORD MAY COST A STATE DATABASE READ. A workspace's logger names its
// directory, not an open file, so the first record after the workspace's sinks
// were evicted opens them again: a stat, the id lookup and two file opens, or a
// wait for another caller's open of the same directory. Written under the lock,
// that record held up every workspace. Kept back, none can be.
//
// A kept record is written as the call that made it (Logger.logAt), stamped with
// the instant of that call: two holders' records may reach the log in either
// order, and their instants still say which came first. The holder's records are taken before
// it releases the lock (Take) and written by it after, in their order, before
// its release returns.
//
// IT CANNOT TELL WHO HOLDS THE LOCK, only that somebody does, so a record made
// off the lock while another goroutine holds it is kept too, and is written by
// whoever takes it, maybe after a later record of its maker's. A caller that
// holds no lock and needs its record written as it is made, since it panics next
// or a wedged lock must not swallow it, logs through Direct.
//
// It lives in this package because every Logger does (Logger.logAt).
type Holdback struct {
	// held reports whether the lock is held, by anyone.
	held func() bool
	// now stamps a record as it is kept.
	now func() time.Time

	mu   sync.Mutex
	kept Kept
	// some says kept is not empty. It is read without mu, so a release with
	// nothing to write costs one load.
	some atomic.Bool
}

// keptRecord is one record kept back and the logger it goes out on.
type keptRecord struct {
	at                                   time.Time
	l                                    Logger
	level, operation, template, function string
	ctx                                  Context
}

// NewHoldback answers a Holdback for the lock HELD reports on.
func NewHoldback(held func() bool) *Holdback { return &Holdback{held: held, now: time.Now} }

// Surfaces answers S with every logger it hands out kept back by h.
func (h *Holdback) Surfaces(s Surfaces) Surfaces { return heldBackSurfaces{Surfaces: s, back: h} }

// Pending reports whether a record waits to be written.
func (h *Holdback) Pending() bool { return h.some.Load() }

// Kept is the records taken from a Holdback, in the order they were made.
type Kept []keptRecord

// Write writes the records. The caller holds no lock they were kept back for.
func (k Kept) Write() {
	for _, rec := range k {
		rec.l.logAt(rec.at, rec.level, rec.operation, rec.template, rec.function, rec.ctx)
	}
}

// Take answers every record kept back, which the caller, who holds the lock and
// is about to release it, is to write once it has.
func (h *Holdback) Take() Kept {
	if !h.some.Load() {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.takeLocked()
}

// TakeLeft is Take for a caller that holds no lock: it answers the records left
// after a hold's were taken, and none while the lock is held.
//
// NO HOLDER'S RECORD IS TAKEN BY ANOTHER. A holder keeps its records with the
// lock held and takes them before it releases it, so what is kept while nobody
// holds it is no holder's.
//
// NO RECORD IS LEFT BEHIND. Each is kept before the lock is asked about. Found
// held, it is there for that holder's Take, or for the TakeLeft after its
// release.
func (h *Holdback) TakeLeft() Kept {
	if !h.some.Load() {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held() {
		return nil
	}
	return h.takeLocked()
}

// takeLocked empties h of its records and answers them. h.mu is held.
func (h *Holdback) takeLocked() Kept {
	kept := h.kept
	h.kept = nil
	h.some.Store(false)
	return kept
}

// Direct answers L, a logger straight from a Holdback's surfaces, with its records
// written as they are made, whoever holds the lock. The caller holds no such
// lock. Any other logger is answered as it is, one that wraps a kept-back logger
// (WithoutDebug, RepeatFilter) included.
func Direct(l Logger) Logger {
	if kept, ok := l.(heldBack); ok {
		return kept.base
	}
	return l
}

// keep keeps REC until the lock is released, and writes it at once when nobody
// holds it.
func (h *Holdback) keep(rec keptRecord) {
	h.mu.Lock()
	h.kept = append(h.kept, rec)
	h.some.Store(true)
	h.mu.Unlock()
	h.TakeLeft().Write()
}

// heldBackSurfaces is a Surfaces whose loggers are kept back.
type heldBackSurfaces struct {
	Surfaces
	back *Holdback
}

func (s heldBackSurfaces) Global() Logger { return heldBack{s.Surfaces.Global(), s.back} }

func (s heldBackSurfaces) Workspace(dir string) (Logger, error) {
	l, err := s.Surfaces.Workspace(dir)
	if err != nil {
		return nil, err
	}
	return heldBack{l, s.back}, nil
}

func (s heldBackSurfaces) WorkspaceOrCentral(dir string) Logger {
	return heldBack{s.Surfaces.WorkspaceOrCentral(dir), s.back}
}

// heldBack is a Logger whose records go through a Holdback.
type heldBack struct {
	base Logger
	back *Holdback
}

func (l heldBack) Debug(operation string, message template, ctx Context) {
	l.logAt(time.Time{}, LevelDebug, operation, string(message), logsite.Caller(), ctx)
}

func (l heldBack) Info(operation string, message template, ctx Context) {
	l.logAt(time.Time{}, LevelInfo, operation, string(message), logsite.Caller(), ctx)
}

func (l heldBack) Warn(operation string, message template, ctx Context) {
	l.logAt(time.Time{}, LevelWarn, operation, string(message), logsite.Caller(), ctx)
}

func (l heldBack) Error(operation string, message template, ctx Context) {
	l.logAt(time.Time{}, LevelError, operation, string(message), logsite.Caller(), ctx)
}

func (l heldBack) Log(level, operation string, message logsite.Message, ctx Context) {
	l.logAt(time.Time{}, level, operation, message.Template(), message.Forwarded(), ctx)
}

// logAt keeps the record back. Its context is copied, since the caller may go on
// to change its own; the values in it are not, so none may be changed later.
func (l heldBack) logAt(at time.Time, level, operation, template, function string, ctx Context) {
	if !Enabled(l.base, level) {
		return
	}
	if at.IsZero() {
		at = l.back.now()
	}
	l.back.keep(keptRecord{at: at, l: l.base, level: level, operation: operation, template: template, function: function, ctx: maps.Clone(ctx)})
}

func (l heldBack) With(ctx Context) Logger { return heldBack{l.base.With(ctx), l.back} }

func (l heldBack) Measuring(names ...string) Logger {
	return heldBack{l.base.Measuring(names...), l.back}
}

// Enabled implements levelReporter: every level is as l's base would answer.
func (l heldBack) Enabled(level string) bool { return Enabled(l.base, level) }
