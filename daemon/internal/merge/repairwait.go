package merge

import (
	"context"

	"zettel/daemon/internal/changesignal"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
)

// This file is A MERGE'S WAIT ON A REPAIR ANOTHER WORKSPACE MAKES.
//
// A MERGE OF A BATCH IS REPAIRED BY THE MERGE QUEUE LEAD, whose session leaves a
// daemon apart from the merge's own: a handover moves each workspace by itself,
// in no order a merge can count on, and a restart bounces one shim. The merge's
// own workspace leaving withdraws the wait (suspendFor). The LEAD's leaving
// ends nothing: its turn goes on in the shim that outlives the move. So the
// wait is made only while this daemon has the lead, and is made again each time
// the lead comes back (followFixer). Taken for a failure, the lead's leaving
// put the merge back in line with its repair still running (2026-12-25
// 20:28:33, feed-tests-to-units).

// moves is which workspaces' SESSIONS a suspension took from this daemon
// (suspendFor), how often each was taken, and the edge of every change of what
// this daemon may drive. It is apart from takenAway, which is about a workspace's
// merges and stands on when a take-back could not read them, though the session is
// back. The zero value is ready. Guarded by the orchestrator's mu.
type moves struct {
	taken   map[ids.WorkspaceID]int
	away    map[ids.WorkspaceID]bool
	changed changesignal.Signal
}

// take records that a suspension took WS. The caller holds o.mu.
func (m *moves) take(ws ids.WorkspaceID) {
	if m.taken == nil {
		m.taken, m.away = map[ids.WorkspaceID]int{}, map[ids.WorkspaceID]bool{}
	}
	m.taken[ws]++
	m.away[ws] = true
	m.changed.Notify()
}

// back records that WS's session is this daemon's again. The caller holds o.mu.
func (m *moves) back(ws ids.WorkspaceID) {
	delete(m.away, ws)
	m.changed.Notify()
}

// fixerHere answers whether this daemon drives FIXER's session now, how many
// suspensions have taken it, and the edge of the next change of either.
//
// THE EDGE AND THE MARKS ARE READ BEFORE WHO SERVES FIXER IS ASKED. An adoption
// makes the workspace this daemon's before it clears the mark and tells the edge
// (AdoptWorkspace), so one that came between the reads closes the edge answered.
func (o *orchestrator) fixerHere(fixer ids.WorkspaceID) (bool, int, <-chan struct{}) {
	o.mu.Lock()
	away, taken, changed := o.moves.away[fixer], o.moves.taken[fixer], o.moves.changed.Changed()
	o.mu.Unlock()
	return o.deps.Standing.ServesWorkspace(fixer) && !away, taken, changed
}

// servingChanged tells every wait on a repair that what this daemon serves changed.
func (o *orchestrator) servingChanged() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.moves.changed.Notify()
}

// followFixer answers how the turn FIXER repairs OF's merge in ended, WAIT being
// one wait on it; AGAIN tells WAIT that an earlier one of this call was made, so
// the turn may stand already. A merge repaired in its own workspace waits
// once. For any other fixer the wait is made while this daemon drives its
// session, and an error it ended with while the fixer was taken from here is
// the fixer's leaving, never the repair's: the wait is made again once it is back.
//
// NOTHING BOUNDS THE FIXER'S ABSENCE HERE: a handover's own bounds end it, and
// CTX, which the merge's own move and its end cancel, ends the wait.
func (o *orchestrator) followFixer(ctx context.Context, of, fixer ids.WorkspaceID, fields dlog.Context, wait func(again bool) (promptstate.TurnClose, error)) (promptstate.TurnClose, error) {
	if fixer == of {
		return wait(false)
	}
	fields = withField(fields, "fixer", string(fixer))
	log := o.log(ctx, of)
	for again := false; ; again = true {
		here, before, changed := o.fixerHere(fixer)
		for waited := false; !here; here, before, changed = o.fixerHere(fixer) {
			if !waited {
				waited = true
				log.Info(opRemediate, "the workspace repairing the merge is not driven by this daemon now; its turn is followed once it is", fields)
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return promptstate.CloseFailed, context.Cause(ctx)
			}
		}
		closed, err := wait(again)
		if err == nil || ctx.Err() != nil {
			return closed, err
		}
		if _, now, _ := o.fixerHere(fixer); now == before {
			return closed, err
		}
		log.Info(opRemediate, "the workspace repairing the merge moved under the wait on its turn; the turn goes on, and is followed again", withField(fields, "cause", err.Error()))
	}
}
