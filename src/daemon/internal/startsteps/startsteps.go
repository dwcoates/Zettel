// Package startsteps says where the time of one daemon START went, step by
// step, from the process's start until it serves. The start's one record
// ("daemon.cmd.start_steps") carries it, so a start that got slower is read off
// the log rather than reproduced.
//
// THE STEPS ALWAYS ADD UP TO THE TOTAL. A Recorder is in exactly one step at
// every instant, and entering another ends the last one at that same instant,
// so no time goes uncounted. Time in no named step is the Other step, and a step
// entered inside another is named under it (`opening_views.links`) and takes its
// time away from it, so a step's own figure is what none of the steps inside it
// accounts for.
//
// The start's steps run one after another, on one goroutine at a time; the
// Recorder is locked only so that the boot's watchdog, which gives a hung
// reconciliation up, cannot race the goroutine it left behind.
package startsteps

import (
	"context"
	"sync"
	"time"
)

// Other is the time in no named step.
const Other = "other"

// Step is what one step took.
type Step struct {
	// Took is the time spent in the step, less the steps entered inside it.
	Took time.Duration
	// Entered is how many times the step was entered.
	Entered int
}

// Recorder times one start. The nil Recorder times nothing: it is what a walk
// that runs outside a start holds (From).
type Recorder struct {
	now func() time.Time

	mu      sync.Mutex
	started time.Time
	// current is the step the start is in, since when.
	current string
	since   time.Time
	steps   map[string]Step
	// ended marks a Recorder whose figures were read: it takes no more.
	ended bool
}

// New begins timing a start that began at STARTED, reading the clock through
// NOW.
func New(started time.Time, now func() time.Time) *Recorder {
	return &Recorder{now: now, started: started, current: Other, since: started, steps: map[string]Step{}}
}

// Enter ends the step the start is in and begins NAME, named under that step
// when it is a named one. The returned leave ends NAME and goes back to the
// step it was entered from.
func (r *Recorder) Enter(name string) (leave func()) {
	if r == nil {
		return func() {}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	from := r.current
	if from != Other {
		name = from + "." + name
	}
	r.moveLocked(name)
	if !r.ended {
		step := r.steps[name]
		step.Entered++
		r.steps[name] = step
	}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.moveLocked(from)
	}
}

// moveLocked charges the time since the last move to the step it was spent in
// and moves the start into NEXT.
func (r *Recorder) moveLocked(next string) {
	if r.ended {
		return
	}
	at := r.now()
	step := r.steps[r.current]
	step.Took += at.Sub(r.since)
	r.steps[r.current] = step
	r.current, r.since = next, at
}

// End ends the timing and answers the whole of it and every step it was in. A
// step entered after End is not timed.
func (r *Recorder) End() (total time.Duration, steps map[string]Step) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moveLocked(r.current)
	r.ended = true
	return r.since.Sub(r.started), r.steps
}

// recorderKey carries a start's Recorder to the steps that run under it.
type recorderKey struct{}

// With carries R to the start's steps that CTX reaches.
func With(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// From answers the start's Recorder, nil outside a start.
func From(ctx context.Context) *Recorder {
	r, _ := ctx.Value(recorderKey{}).(*Recorder)
	return r
}
