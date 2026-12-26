// Package workspacesteps says where the time of a workspace's CREATE and OPEN
// went, step by step, for the daemon's always-on metrics
// (runtimemetrics.WorkspaceStepName).
//
// THE STEPS ALWAYS ADD UP TO THE TOTAL. A Timer is in exactly one step at every
// instant from its Begin to its End, and moving to the next step ends the last
// one at that same instant, so no time can go uncounted. Time spent in no named
// step is the Other step, which every timing carries, so a gap is a figure to
// read rather than a difference to notice.
//
// It is a leaf of its own so the verbs that time themselves (workspace) and the
// surface that publishes the series (runtimemetrics) share one spelling.
package workspacesteps

import (
	"fmt"
	"slices"
	"time"
)

// Operation is what was timed, the series' `operation` label.
type Operation string

// The operations.
const (
	// Create is a workspace created: from its entry among the pending creates
	// until it is registered, its session up and its first prompt submitted.
	Create Operation = "create"
	// Open is a registered workspace opened. It starts no session.
	Open Operation = "open"
)

// Step is one step of an operation, the series' `step` label.
type Step string

// The steps.
const (
	// Waiting is the wait to begin: a create's for a daemon standing down to let
	// it run, an open's for another step on the same workspace's directory.
	Waiting Step = "waiting"
	// RequesterTurn is a create held until its requester's turn ends.
	RequesterTurn Step = "requester_turn"
	// Network is a create held until the network is back.
	Network Step = "network"
	// Checking is everything read and judged before something is made: the
	// request, the registry, the repository's config and its branches, and the
	// creation job's record.
	Checking Step = "checking"
	// Naming is a create's name chosen and claimed, the model's calls included.
	Naming Step = "naming"
	// Fetching is origin's primary branch fetched.
	Fetching Step = "fetching_origin"
	// Worktree is the worktree made, taken ready made, or restored.
	Worktree Step = "worktree"
	// Registration is a create's workspace registered and admitted, its origin
	// and its spawn facts recorded.
	Registration Step = "registration"
	// CreationScripts is the repository's creation scripts run, when it has any.
	CreationScripts Step = "creation_scripts"
	// Session is a create's session started: what is left of it once the work
	// its shim was spawned beside is done. A create that starts none has no such
	// step.
	Session Step = "session"
	// Prompt is a create's first prompt composed and submitted, when it has one.
	Prompt Step = "prompt"
	// Advancing is a merged workspace carried forward to its parent's tip.
	Advancing Step = "advancing"
	// Reopening is an open's session record reconciled and its finish cleared.
	Reopening Step = "reopening"
	// Staleness is an open's check of its shim's build.
	Staleness Step = "staleness"
	// Republish is the roster drawn with the workspace on it: a create draws it
	// before the session starts.
	Republish Step = "republish"
	// Undoing is a failed create's worktree, branch and records removed.
	Undoing Step = "undoing"
	// Other is the time in no other step. Every timing has it.
	Other Step = "other"
	// Total is the whole operation, the sum of its steps. It is never entered.
	Total Step = "total"
)

// steps is the closed set of steps each operation may enter.
var steps = map[Operation][]Step{
	Create: {Waiting, RequesterTurn, Network, Checking, Naming, Fetching, Worktree, Registration, CreationScripts, Session, Prompt, Republish, Undoing, Other},
	Open:   {Waiting, Checking, Worktree, Advancing, Reopening, Staleness, Republish, Other},
}

// Outcome is how the operation ended, the `outcome` label.
type Outcome string

// The outcomes.
const (
	OK Outcome = "ok"
	// Refused is a request the daemon answered with a refusal.
	Refused Outcome = "refused"
	Failed  Outcome = "failed"
	// AlreadyOpen is an open that found the workspace open, with its directory
	// there: it had nothing to bring back.
	AlreadyOpen Outcome = "already_open"
)

// NameSource is where a create's name came from, the `naming` label; empty for an
// open.
type NameSource string

// The name sources.
const (
	// NamedByModel is a name asked of the model.
	NamedByModel NameSource = "model"
	// NameGiven is a name that needed no model: the request's own, or one made
	// of the workspace's id.
	NameGiven NameSource = "given"
	// NameNone is a create that ended before it was settled where its name would
	// come from.
	NameNone NameSource = "none"
)

// WorktreeSource is how the operation came by its worktree, the `worktree`
// label. It is said once the worktree is there, never when it is asked for.
type WorktreeSource string

// The worktree sources.
const (
	// WorktreeNone is an operation that came by none: an open that found it
	// there, or an operation that ended before it had one.
	WorktreeNone WorktreeSource = "none"
	// WorktreeMade is a worktree cut by the operation itself.
	WorktreeMade WorktreeSource = "made"
	// WorktreeTaken is a worktree made ready beforehand and taken.
	WorktreeTaken WorktreeSource = "taken"
	// WorktreeRestored is an open's missing directory brought back.
	WorktreeRestored WorktreeSource = "restored"
)

// Hold is what a create was held for before it could run, the `held` label.
type Hold string

// The holds.
const (
	NotHeld          Hold = "none"
	HeldForNetwork   Hold = "network"
	HeldForRequester Hold = "requester_turn"
)

// Taken is one step and how long it took in all, however often it ran.
type Taken struct {
	Step Step
	Took time.Duration
}

// Timing is one finished operation: its labels, its steps in the order each was
// first entered, and their sum.
type Timing struct {
	Operation Operation
	Outcome   Outcome
	Naming    NameSource
	Worktree  WorktreeSource
	Hold      Hold
	Steps     []Taken
	Total     time.Duration
}

// Recorder records finished timings. runtimemetrics.Surface is the production
// one; its off surface records nothing.
type Recorder interface {
	ObserveWorkspaceSteps(Timing)
}

// Timer times one operation. It belongs to one goroutine at a time.
type Timer struct {
	timing Timing
	now    func() time.Time
	step   Step
	since  time.Time
	ended  bool
}

// Begin starts timing OPERATION now, in the Other step, reading the clock
// through NOW.
func Begin(operation Operation, now func() time.Time) *Timer {
	if _, known := steps[operation]; !known {
		panic(fmt.Sprintf("workspacesteps: %q is no operation", operation))
	}
	t := &Timer{now: now, step: Other, since: now(),
		timing: Timing{Operation: operation, Worktree: WorktreeNone, Hold: NotHeld, Steps: []Taken{{Step: Other}}}}
	if operation == Create {
		t.timing.Naming = NameNone
	}
	return t
}

// Enter ends the step the operation is in and begins STEP, both now. A step
// entered again adds to the time it already took.
func (t *Timer) Enter(step Step) {
	if !slices.Contains(steps[t.timing.Operation], step) {
		panic(fmt.Sprintf("workspacesteps: %s has no step %q", t.timing.Operation, step))
	}
	t.closeStep()
	t.step = step
	if t.index(step) < 0 {
		t.timing.Steps = append(t.timing.Steps, Taken{Step: step})
	}
}

// NamedFrom says where the create's name comes from; the last word stands.
func (t *Timer) NamedFrom(source NameSource) { t.timing.Naming = source }

// Worktree says how the operation came by its worktree; the last word stands.
func (t *Timer) Worktree(source WorktreeSource) { t.timing.Worktree = source }

// HeldFor says the create is held; the last hold names it. A held create starts
// over with nothing made, so it has no worktree again.
func (t *Timer) HeldFor(hold Hold) {
	t.timing.Hold = hold
	t.timing.Worktree = WorktreeNone
}

// End ends the operation now, with OUTCOME, and answers its timing.
func (t *Timer) End(outcome Outcome) Timing {
	t.closeStep()
	t.ended = true
	t.timing.Outcome = outcome
	for _, taken := range t.timing.Steps {
		t.timing.Total += taken.Took
	}
	return t.timing
}

// closeStep adds the time since the step was entered to it.
func (t *Timer) closeStep() {
	if t.ended {
		panic(fmt.Sprintf("workspacesteps: the %s was already ended", t.timing.Operation))
	}
	at := t.now()
	took := at.Sub(t.since)
	// A NEGATIVE DURATION IS A DEFECT IN THE CALLER: the clock is one process's
	// monotonic clock.
	if took < 0 {
		panic(fmt.Sprintf("workspacesteps: %s step %s took %v, which is not a duration", t.timing.Operation, t.step, took))
	}
	t.timing.Steps[t.index(t.step)].Took += took
	t.since = at
}

// index is STEP's place among the timing's steps, -1 when never entered.
func (t *Timer) index(step Step) int {
	return slices.IndexFunc(t.timing.Steps, func(taken Taken) bool { return taken.Step == step })
}
