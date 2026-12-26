package sweepguard

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/jsonrecord"
	"zettel/logging/clock"
)

// ErrHeldElsewhere is a sweep's answer while another PROCESS holds its kernel
// lock: this one swept nothing, and nothing is wrong.
var ErrHeldElsewhere = errors.New("another process is sweeping")

// RecheckEvery is the longest a schedule waits before it reads the time and
// the record again. A timer does not count the hours the machine sleeps, and
// says nothing of a clock that was set or of a sweep a person asked for, so
// one wait of a day would run late by every one of them.
const RecheckEvery = time.Hour

// Timetable is when one kind of sweep is due. IT SURVIVES THE PROCESS: the
// time the sweep last completed is kept in the file at RecordPath, and the
// next is due Every after it, whichever process is up then. A schedule counted
// from the process's start ran every daily sweep after every deploy, 6 to 10
// times a day (2026-12-23).
type Timetable struct {
	// Name names the sweep in records.
	Name string
	// Op is the operation the schedule's records carry.
	Op string
	// RecordPath is the file the last completion is kept in.
	RecordPath string
	Clock      clock.Clock
	// StartDelay is how long after a start the schedule first looks: no sweep
	// runs earlier, however long overdue.
	StartDelay time.Duration
	// Every is the time from one completion to the next sweep.
	Every time.Duration
	// Sooner, when set, is asked every CheckEvery while no sweep is due, and
	// reports whether one is needed at now all the same. A sweep whose need the
	// clock alone does not tell has one.
	Sooner     func(now time.Time) bool
	CheckEvery time.Duration
}

// Check refuses a timetable with a missing field, a negative start delay or a
// cadence that is not positive.
func (t Timetable) Check() error {
	switch {
	case t.Name == "" || t.Op == "" || t.RecordPath == "" || t.Clock == nil:
		return errors.New("sweepguard: a timetable needs a name, an operation, a record path and a clock")
	case (t.Sooner != nil) != (t.CheckEvery > 0) || t.CheckEvery < 0:
		return fmt.Errorf("sweepguard: %s's timetable needs both a reason to sweep sooner and a positive cadence to ask it at, or neither (asked every %v)", t.Name, t.CheckEvery)
	case t.StartDelay < 0 || t.Every <= 0:
		return fmt.Errorf("sweepguard: %s's timetable needs a cadence and no negative start delay (start delay %v, every %v)", t.Name, t.StartDelay, t.Every)
	}
	return nil
}

// completion is the kept record.
type completion struct {
	CompletedAt time.Time `json:"completed_at"`
}

func (t Timetable) file() jsonrecord.File[completion] {
	return jsonrecord.File[completion]{Path: t.RecordPath, What: "the last completion of " + t.Name}
}

// Completed keeps this instant as the sweep's last completion. The sweep calls
// it at its own end, still holding its Guard, so only a whole sweep counts: one
// cut off by a stop, one that failed and one that found another process
// sweeping leave the record as it was. A sweep a person asked for counts too,
// since it did the scheduled sweep's work.
//
// A record that cannot be written is recorded at ERROR. This process still
// waits the cadence (Run); the next one sweeps again.
func (t Timetable) Completed(log dlog.Logger) {
	at := t.wallInstant()
	if err := t.file().Save(completion{CompletedAt: at}); err != nil {
		log.Error(t.Op, "a sweep's completion could not be recorded; the next start runs it again", dlog.Context{
			"sweep": t.Name, "record": t.RecordPath, "cause": err.Error(),
		})
		return
	}
	log.Debug(t.Op, "a sweep's completion is recorded", dlog.Context{
		"sweep": t.Name, "completed_at": at.Format(time.RFC3339), "next_due": at.Add(t.Every).Format(time.RFC3339),
	})
}

// Run calls sweep whenever it is due, or Sooner says one is needed, until ctx ends, and answers ctx.Err().
// Sweeps run one after the other on the caller's goroutine. What a sweep
// answers never ends the schedule: its failures are its own to record, one that
// failed is tried again a cadence later (or by the next start, since it
// recorded no completion), and one refused because another was running
// (ErrRunning, ErrHeldElsewhere) is judged again by the record that other
// sweep leaves.
func (t Timetable) Run(ctx context.Context, log dlog.Logger, sweep func(context.Context) error) error {
	// attempted is when this process last ran the sweep itself, zero before.
	var attempted time.Time
	var announced time.Time
	record := keptRecord{t: t, log: log}
	wait := t.StartDelay
	for {
		if err := clock.Await(ctx, t.Clock, wait); err != nil {
			return err
		}
		now := t.wallInstant()
		last := latest(now, record.last(now), attempted)
		if due := last.Add(t.Every); !last.IsZero() && due.After(now) && (t.Sooner == nil || !t.Sooner(now)) {
			if !due.Equal(announced) {
				announced = due
				log.Info(t.Op, "a sweep is not due yet", dlog.Context{
					"sweep": t.Name, "last": last.Format(time.RFC3339), "next_due": due.Format(time.RFC3339),
				})
			}
			wait = min(due.Sub(now), t.look())
			continue
		}
		err := sweep(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrRunning) || errors.Is(err, ErrHeldElsewhere) {
			log.Debug(t.Op, "a scheduled sweep found one already running", dlog.Context{"sweep": t.Name, "cause": err.Error()})
		} else {
			attempted = t.wallInstant()
		}
		wait = min(t.Every, t.look())
	}
}

// look is the longest wait before the schedule judges again.
func (t Timetable) look() time.Duration {
	if t.Sooner != nil {
		return min(t.CheckEvery, RecheckEvery)
	}
	return RecheckEvery
}

// wallInstant is the wall clock's instant without its monotonic reading, which stands
// still while the machine sleeps.
func (t Timetable) wallInstant() time.Time { return t.Clock.Now().Round(0) }

// keptRecord reads the kept completion for one schedule, which reads it again
// every hour: what is wrong with it is recorded once, not at every look.
type keptRecord struct {
	t   Timetable
	log dlog.Logger
	// unread is the cause last recorded of a record that cannot be read, and
	// ahead the last completion recorded as lying in the future.
	unread string
	ahead  time.Time
}

// last is the kept completion, zero when there is none to go by: no record yet
// (the sweep's first run), or one that cannot be read or names no time, which is an ERROR
// and which the next sweep to complete replaces. Without one, the schedule goes by
// the sweeps of its own process.
func (k *keptRecord) last(now time.Time) time.Time {
	kept, found, err := k.t.file().Load()
	if err == nil && found && kept.CompletedAt.IsZero() {
		err = fmt.Errorf("the record %s names no time", k.t.RecordPath)
	}
	if err != nil {
		if cause := err.Error(); cause != k.unread {
			k.unread = cause
			k.log.Error(k.t.Op, "a sweep's last completion could not be read; its schedule goes by this process's own sweeps", dlog.Context{
				"sweep": k.t.Name, "record": k.t.RecordPath, "cause": cause,
			})
		}
		return time.Time{}
	}
	k.unread = ""
	if found && kept.CompletedAt.After(now) && !kept.CompletedAt.Equal(k.ahead) {
		k.ahead = kept.CompletedAt
		k.log.Info(k.t.Op, "a sweep's last completion lies in the future, so the clock was set back; its schedule goes by this process's own sweeps", dlog.Context{
			"sweep": k.t.Name, "completed_at": kept.CompletedAt.Format(time.RFC3339), "now": now.Format(time.RFC3339),
		})
	}
	return kept.CompletedAt
}

// latest is the newest of instants that is not after now, zero when there is
// none. AN INSTANT IN THE FUTURE SAYS NOTHING: the clock was set back since,
// and waiting for it could hold a sweep off for as long as the clock was wrong.
func latest(now time.Time, instants ...time.Time) time.Time {
	var newest time.Time
	for _, at := range instants {
		if !at.After(now) && at.After(newest) {
			newest = at
		}
	}
	return newest
}
