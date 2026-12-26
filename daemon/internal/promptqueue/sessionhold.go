package promptqueue

import (
	"context"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/state/promptstate"
)

// NOTHING IS DELIVERED INTO A SESSION THAT DOES NOT SERVE IT, AND NOTHING THAT
// WAITS ON ONE IS LEFT UNHELD (2026-10-10).
//
// The incident (doom, 2026-10-10 21:36): a prompt held for a revival was
// released the moment the revival returned, and the revival had parked the
// session at its cold gate. The queue logged "the session is up and the vendor
// serves it", tried to deliver into a session with no watcher, and failed. The
// release had already un-stamped the hold, so the prompt stood with no hold and
// no verdict, and nothing ever re-drove it.
//
// So the session is asked, at every place the queue would hand it a prompt,
// whether it SERVES one (sessionWait):
//
//   - a STANDING COLD GATE serves nothing, and a prompt never answers the gate
//     (REALTEST-JUDGEMENT-CALLS.md "The cold gate's feedback", call 11; owner
//     ruling 2, 2026-09-13, re-affirmed 2026-10-10);
//   - a SESSION THAT IS NOT UP (no shim client, no started session, no
//     watcher) serves nothing either.
//
// Every entry that waits on either is held under the ONE hold,
// promptstate.HoldReconnect, and released by the ONE edge that is guaranteed to come:
// the session coming up (ReleaseReconnectHolds). Which of the two it waits on
// is not stored (gatefate.go).

// sessionWait reports whether the workspace's session does not serve a
// delivery now, whether a standing cold gate is why, and the reason in words
// for the record. What waits is held under promptstate.HoldReconnect either way.
func (q *queue) sessionWait(ws ids.WorkspaceID) (atGate bool, why string, waiting bool) {
	switch detail, gate := q.coldGate(ws); gate {
	case GateStanding:
		return true, "the session is parked at its cold gate: " + detail, true
	case GateAnswering:
		if !q.deps.SessionStarted(ws) {
			return false, "the cold gate's answer is bringing the session up", true
		}
	}
	if _, ok := q.deps.Client(ws); !ok {
		return false, "the workspace has no shim", true
	}
	if !q.deps.SessionStarted(ws) {
		return false, "the shim holds no started session", true
	}
	if _, ok := q.deps.Watcher(ws); !ok {
		return false, "the session has no watcher", true
	}
	return false, "", false
}

// noteSessionWait records that TURN's prompt was held at AT for a session that
// is not up, so the session coming up times the wait (promptstage.SessionWait).
//
// EVERY HOLD THAT ONLY THE SESSION KEEPS IS NOTED, on whichever way it was put
// there: a submission, a delivery the shim could not take, a queue whose
// session went down, a lease that ended over no session. A delivery that brings
// the session up itself is measured by itself (deliverHeld). NOT NOTED is a wait
// somebody else owes: the user's at a cold gate, the vendor's behind a block, a
// lease's while it stands, and that of a prompt behind another's delivery.
func (q *queue) noteSessionWait(ws ids.WorkspaceID, turn ids.TurnID, at time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.sessionWaitsLocked(ws)[turn] = at
}

// sessionWaitsLocked is WS's noted waits, made on first use. The caller holds
// q.mu.
func (q *queue) sessionWaitsLocked(ws ids.WorkspaceID) map[ids.TurnID]time.Time {
	state := q.stateLocked(ws)
	if state.sessionWaits == nil {
		state.sessionWaits = map[ids.TurnID]time.Time{}
	}
	return state.sessionWaits
}

// noteLeftForSession notes, from now, every prompt of STANDING a lease that
// ended left to its session, but for those already waiting for it.
func (q *queue) noteLeftForSession(ws ids.WorkspaceID, standing []promptstate.HeldPrompt) {
	now := q.deps.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	waits := q.sessionWaitsLocked(ws)
	for _, h := range standing {
		if _, noted := waits[h.Turn]; !noted && h.Tombstone == nil && h.Act == nil {
			waits[h.Turn] = now
		}
	}
}

// takeSessionWaits answers and clears every wait noted on WS. The session's
// edge settles them all at once, so a prompt dropped while it waited leaves
// nothing behind past the next one.
func (q *queue) takeSessionWaits(ws ids.WorkspaceID) map[ids.TurnID]time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	state := q.stateLocked(ws)
	waits := state.sessionWaits
	state.sessionWaits = nil
	return waits
}

// observeSessionWaits measures the wait of each RELEASED prompt WAITS holds. A
// released prompt it does not hold waited for something else as well (a cold
// gate, a vendor block, a daemon restart), so its wait is not a session's.
func (q *queue) observeSessionWaits(waits map[ids.TurnID]time.Time, released []promptstate.HeldPrompt) {
	for _, h := range released {
		if at, ok := waits[h.Turn]; ok {
			q.deps.Stages.ObservePromptStage(promptstage.SessionWait, q.deps.Now().Sub(at))
		}
	}
}

// holdForSession stamps KIND on every standing entry that waits on the session:
// the free entries (no hold) and those already held for the session under the
// other kind. An entry a shim call claims, and one held by another condition (a
// drain, a build refresh, a merge), is left as it stands. A prompt moved while
// the session is down rather than parked at its cold gate (ATGATE) is timed to
// the session's coming up. It reports how many entries moved, and republishes
// the tray when any did. The caller holds the delivery lock.
func (q *queue) holdForSession(ctx context.Context, ws ids.WorkspaceID, kind promptstate.HoldKind, atGate bool, op string, log dlog.Logger) int {
	standing, err := q.deps.DB.HeldPrompts(ctx, ws)
	if err != nil {
		log.Error(op, "could not read the holds that wait on the session", dlog.Context{"cause": err.Error()})
		return 0
	}
	moved := 0
	for _, h := range standing {
		if h.Tombstone != nil || q.claimedByCall(ws, h.Turn) {
			continue
		}
		if h.Hold != nil && (*h.Hold == kind || !waitsOnSession(*h.Hold)) {
			continue
		}
		if err := q.deps.DB.UpdateHeldPromptHold(ctx, h.Turn, &kind, ""); err != nil {
			log.Error(op, "could not hold a prompt for the session", dlog.Context{
				"turn": string(h.Turn), "hold": kind.String(), "cause": err.Error(),
			})
			continue
		}
		if !atGate && h.Act == nil {
			q.noteSessionWait(ws, h.Turn, q.deps.Now())
		}
		moved++
	}
	if moved > 0 {
		// A tray that could not be republished is recorded at ERROR by
		// pushTray; the holds themselves are durable either way.
		_ = q.pushTray(ctx, ws, log)
	}
	return moved
}

// reholdForSession puts ONE entry a delivery could not hand to the session back
// on the hold that names why, so the session coming up delivers it rather than
// leaving it standing with no hold for nothing to re-drive. The caller holds the
// delivery lock.
func (q *queue) reholdForSession(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, kind promptstate.HoldKind, log dlog.Logger) error {
	if err := q.deps.DB.UpdateHeldPromptHold(ctx, turn, &kind, ""); err != nil {
		log.Error(opDeliver, "could not put an undelivered prompt back on the hold that waits for the session", dlog.Context{
			"turn": string(turn), "hold": kind.String(), "cause": err.Error(),
		})
		return fmt.Errorf("hold %q on %q for the session: %w", turn, ws, err)
	}
	return q.pushTray(ctx, ws, log)
}

// factsPending reports whether the workspace's session watcher has not yet
// taken up the session facts, and when so arranges for AGAIN to run under the
// delivery lock once they are in.
//
// UNTIL THE FACTS ARE IN, "NO TURN RUNS" CANNOT BE READ. An adopted shim's turn
// is unknown to the watcher until the shim re-announces its session, so
// TurnInFlight answers nil for a turn that is running. A boot's session-up
// release read that nil as idle and delivered a restored deferred prompt into
// the adopted shim's running turn (a daemon restart under load, 2026-10-10). So
// nothing is delivered
// on that nil: the step is taken again from the facts-in edge.
func (q *queue) factsPending(ws ids.WorkspaceID, what string, log dlog.Logger, again func(context.Context, *delivery, dlog.Logger)) bool {
	watcher, ok := q.deps.Watcher(ws)
	if !ok || watcher.SessionFactsIn() {
		return false
	}
	q.mu.Lock()
	if q.exiting {
		q.mu.Unlock()
		log.Debug(opSubmit, "the daemon is exiting; a step waiting on the session's facts is not taken", dlog.Context{"step": what})
		return true
	}
	q.releasing.Add(1)
	q.mu.Unlock()
	log.Info(opSubmit, "the session's facts are not in, so whether a turn runs is unknown; the step waits for them", dlog.Context{"step": what})
	inflight.Standing(func() {
		defer q.releasing.Done()
		if err := watcher.AwaitSessionFacts(q.life); err != nil {
			log.Info(opSubmit, "the session's facts never came in; the step is left to the session's next edge", dlog.Context{
				"step": what, "cause": err.Error(),
			})
			return
		}
		d := q.lockDelivery(ws)
		defer d.unlock()
		log.Debug(opSubmit, "the session's facts are in; the step waiting on them is taken", dlog.Context{"step": what})
		again(context.Background(), d, log)
	})
	return true
}

// stranded reports whether a standing entry is a prompt nothing holds and
// nothing has judged, on the ordinary delivery: the shape an older build left
// behind when a delivery failed after its hold was lifted (doom, 2026-10-10).
func stranded(h promptstate.HeldPrompt) bool {
	return h.Tombstone == nil && h.Hold == nil && h.Classification == nil &&
		h.Delivery == promptstate.DeliveryOrdinary && h.Act == nil
}
