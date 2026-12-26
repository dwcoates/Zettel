package main

import (
	"context"
	"errors"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/latestwrite"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
)

// rosterWrites makes the roster's durable writes off the roster's callers.
//
// THE ROSTER NEVER WAITS ON THE STATE DATABASE. Its result and status change
// sinks run in its combined commit's report, which every roster caller waits
// for, and the state database has one connection for writes; told there, a write queued
// behind an adoption burst held a session watcher's view delivery past the
// lockwatch threshold (2026-11-15, latestwrite). Each sink therefore only
// submits its change to a latestwrite.Writer, which writes the latest one per
// workspace on its own goroutine, and the exit closes them after the watchers
// and before the state client, so no change is lost.
type rosterWrites struct {
	results       *latestwrite.Writer[ids.WorkspaceID, *promptstate.TurnResult]
	viewed        *latestwrite.Writer[ids.WorkspaceID, string]
	statusChanges *latestwrite.Writer[ids.WorkspaceID, time.Time]
	queueLabels   *latestwrite.Writer[ids.WorkspaceID, *workspacestate.QueueLabel]
	visibilities  *latestwrite.Writer[ids.WorkspaceID, visibilitystate.Visibility]
}

// newRosterWrites starts the writers behind the roster's five sinks: RESULTS,
// VIEWED, STATUS CHANGES, QUEUE LABELS and VISIBILITIES make the writes
// themselves (rosterResults, rosterViewed, rosterStatusChanges,
// rosterQueueLabels, rosterVisibilities) and record their own failures.
func newRosterWrites(
	results func(ids.WorkspaceID, *promptstate.TurnResult) error,
	viewed func(ids.WorkspaceID, string) error,
	statusChanges func(ids.WorkspaceID, time.Time) error,
	queueLabels func(ids.WorkspaceID, *workspacestate.QueueLabel) error,
	visibilities func(map[ids.WorkspaceID]visibilitystate.Visibility) map[ids.WorkspaceID]error,
) *rosterWrites {
	return &rosterWrites{
		// THE NEWER RESULT IS THE ONE THAT STANDS: a result submitted later
		// replaces one not yet written, as its write would have overwritten it.
		results: latestwrite.New(results,
			func(_, next *promptstate.TurnResult) *promptstate.TurnResult { return next }),
		// THE NEWER VIEWED FACT IS THE ONE THAT STANDS, as a result is: the
		// roster is its one author, and reports it in the order it changed.
		viewed: latestwrite.New(viewed,
			func(_, next string) string { return next }),
		// THE LATER INSTANT IS THE ONE THAT STANDS, as the write itself only
		// moves forward (wsm.SetStatusChangedAt).
		statusChanges: latestwrite.New(statusChanges,
			func(held, next time.Time) time.Time {
				if next.After(held) {
					return next
				}
				return held
			}),
		// THE NEWER LABEL IS THE ONE THAT STANDS, as a viewed fact is.
		queueLabels: latestwrite.New(queueLabels, func(_, next *workspacestate.QueueLabel) *workspacestate.QueueLabel { return next }),
		// THE NEWER VISIBILITY IS THE ONE THAT STANDS, as a result is. THEY ARE
		// WRITTEN TOGETHER: one page shown or one takeover changes many rows'.
		visibilities: latestwrite.NewTogether(visibilities, func(_, next visibilitystate.Visibility) visibilitystate.Visibility { return next }),
	}
}

// ResultSink is the roster's result sink: it submits the change and returns.
func (w *rosterWrites) ResultSink() sidebar.ResultSink { return w.results.Submit }

// ViewedSink is the roster's viewed sink: it submits the change and returns.
func (w *rosterWrites) ViewedSink() sidebar.ViewedSink { return w.viewed.Submit }

// StatusChangeSink is the roster's status change sink: it submits the change
// and returns.
func (w *rosterWrites) StatusChangeSink() sidebar.StatusChangeSink { return w.statusChanges.Submit }

// QueueLabelSink is the roster's queue label sink: it submits the change and
// returns.
func (w *rosterWrites) QueueLabelSink() sidebar.QueueLabelSink { return w.queueLabels.Submit }

// VisibilitySink is the roster's visibility sink: it submits the changes and
// returns.
func (w *rosterWrites) VisibilitySink() sidebar.VisibilitySink { return w.visibilities.SubmitAll }

// Flush returns once every change of WS submitted before it is written, or with
// why one could not be, so a daemon giving WS up leaves the row holding all it
// told of it.
func (w *rosterWrites) Flush(ctx context.Context, ws ids.WorkspaceID) error {
	return errors.Join(w.results.Flush(ctx, ws), w.viewed.Flush(ctx, ws), w.statusChanges.Flush(ctx, ws),
		w.queueLabels.Flush(ctx, ws), w.visibilities.Flush(ctx, ws))
}

// flushRoster is what the rollout waits on before it gives a workspace up: every
// change the roster holds of it reported (SETTLE), then WRITES' of it written. A
// change still in a render is held by no writer yet.
func flushRoster(settle func(), writes *rosterWrites) func(ctx context.Context, ws ids.WorkspaceID) error {
	return func(ctx context.Context, ws ids.WorkspaceID) error {
		settle()
		return writes.Flush(ctx, ws)
	}
}

// forgetting declares that a workspace changed hands (DECLARE: its facts are
// this daemon's, or no longer are), once the writes of it that had failed are
// dropped: made later, one would overwrite what another daemon wrote since. A
// row settled here hands over again what it decided.
//
// A STATUS CHANGE IS KEPT: its write only ever moves the instant forward, and no
// settling hands it over again. NOR DOES ONE HAND OVER A QUEUE LABEL, which is
// dropped all the same: a daemon that restores no label counts the row's timer
// from when it next gives one, and a stale one would count from the wrong merge
// step.
func (w *rosterWrites) forgetting(declare func(ws ids.WorkspaceID)) func(ws ids.WorkspaceID) {
	return func(ws ids.WorkspaceID) {
		w.results.Forget(ws)
		w.viewed.Forget(ws)
		w.queueLabels.Forget(ws)
		w.visibilities.Forget(ws)
		declare(ws)
	}
}

// Close writes every change still held and returns once every writer has.
func (w *rosterWrites) Close() {
	w.results.Close()
	w.viewed.Close()
	w.statusChanges.Close()
	w.queueLabels.Close()
	w.visibilities.Close()
}
