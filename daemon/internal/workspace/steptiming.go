package workspace

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/readyworktrees"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/workspacesteps"
)

// opSteps is the operation the step timing of a create and of an open is
// recorded under.
const opSteps = "daemon.workspace.steps"

// openTiming is one open's timing, and what the open tells it.
type openTiming struct {
	*workspacesteps.Timer
	// log is where the timing is recorded: the workspace's own log once the open
	// has read which workspace it is.
	log dlog.Logger
	// wasOpen is whether the open found the workspace neither finished nor
	// merged, with its directory there.
	wasOpen bool
}

// Open opens a registered workspace (open), timed step by step.
//
// It is recorded once it returns, never by a defer, so an open that panics
// records no outcome it did not have.
func (v *verbs) Open(ctx context.Context, ws ids.WorkspaceID, progress OpenProgress) error {
	timed := &openTiming{
		Timer: workspacesteps.Begin(workspacesteps.Open, v.now),
		log:   v.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}),
	}
	err := v.open(ctx, ws, progress, timed)
	outcome := stepsOutcome(err)
	if err == nil && timed.wasOpen {
		outcome = workspacesteps.AlreadyOpen
	}
	v.endSteps(timed.log, timed.Timer, outcome, err)
	return err
}

// endSteps ends STEPS, the timing of an operation that ended in ERR, with
// OUTCOME: it publishes the timing and writes it to LOG, one field per step.
//
// ONE HANDED OVER HAS NOT ENDED (HandedOver): it is the successor daemon's to
// carry out and to time, or its caller went away, so nothing is recorded.
func (v *verbs) endSteps(log dlog.Logger, steps *workspacesteps.Timer, outcome workspacesteps.Outcome, err error) {
	if HandedOver(err) {
		log.Debug(opSteps, "the operation was handed over or abandoned by its caller; its steps are not recorded", dlog.Context{"cause": err.Error()})
		return
	}
	timing := steps.End(outcome)
	v.deps.Steps.ObserveWorkspaceSteps(timing)
	took := make(map[string]int64, len(timing.Steps))
	for _, taken := range timing.Steps {
		took[string(taken.Step)] = taken.Took.Milliseconds()
	}
	log.Info(opSteps, "timed the {timed} step by step", dlog.Context{
		"timed": string(timing.Operation), "outcome": string(timing.Outcome), "naming": string(timing.Naming),
		"worktree": string(timing.Worktree), "held": string(timing.Hold),
		"total_ms": timing.Total.Milliseconds(), "steps_ms": took,
	})
}

// worktreeSource is the timing's word for a worktree that came by ORIGIN: taken
// for a ready one, and otherwise CHECKEDOUT, which says what the operation had
// git check a whole tree out for.
func worktreeSource(origin readyworktrees.Origin, checkedOut workspacesteps.WorktreeSource) workspacesteps.WorktreeSource {
	switch origin {
	case readyworktrees.Taken:
		return workspacesteps.WorktreeTaken
	case readyworktrees.Made:
		return checkedOut
	default:
		panic(fmt.Sprintf("workspace: a worktree came by %q, which is no origin", origin))
	}
}

// stepsOutcome is the timing's outcome of an operation that ended in ERR: a
// typed refusal, a family rule's included, is told apart from a failure.
func stepsOutcome(err error) workspacesteps.Outcome {
	if err == nil {
		return workspacesteps.OK
	}
	if _, refused := AsRefusal(err); refused {
		return workspacesteps.Refused
	}
	var parent *workspacestate.ParentNotOpenError
	if errors.As(err, &parent) {
		return workspacesteps.Refused
	}
	return workspacesteps.Failed
}
