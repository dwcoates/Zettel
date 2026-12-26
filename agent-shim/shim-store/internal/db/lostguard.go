package db

import (
	"context"
	"database/sql"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// lostguard.go — a LOST terminal never lands on a run whose ending is on
// record.
//
// LOST IS "WE STOPPED SEEING IT". It is the sidecar's statement about a run it
// was watching when the run's file went quiet or vanished, and it is never true
// of a run that already ended on evidence: the run's own terminator, the
// vendor's notification, a person's stop, or an earlier LOST. On 2026-09-30 a
// restarted sidecar re-tracked a finished run and its LOST terminal superseded
// the real one, rewriting `detached_work.ended_at_ms` to the LOST instant
// (docs/protobuf-design/run-settlements.md). The sidecar now asks
// GetRunSettlements before tracking, so a LOST reaching an ended row here is
// an invariant violation: the batch is refused whole, the record stands, and
// the server records the refusal at ERROR under SiteLostOverSettled.

// lostTerminalRun reports the run a FILE-PLANE entry concludes LOST, or false
// when the entry is not a LOST terminal. The two LOST terminals a producer
// mints are a shell run's interrupted-by-lost bash frame and a backgrounded
// subagent's failed-by-lost spawn activity, the activity id of which IS the
// run by the cross-plane minting rule.
func lostTerminalRun(r routed) (string, bool) {
	if r.plane != planeFile {
		return "", false
	}
	if r.kind == kindBash {
		if !bashIsLost(r.bashRow.GetFrame()) {
			return "", false
		}
		return r.bashRow.GetRun().GetValue(), true
	}
	activity := pageLineActivity(r.pageLine)
	if !activityIsLost(activity) {
		return "", false
	}
	return activity.GetActivityId().GetValue(), true
}

// bashIsLost reports whether a shell run's frame concludes it LOST.
func bashIsLost(bash *conversationv1.AgentBash) bool {
	return bash.GetSuccess().GetInterrupted().GetLost() != nil
}

// activityIsLost reports whether a spawn activity concludes its subagent LOST.
func activityIsLost(activity *conversationv1.AgentActivity) bool {
	return activity.GetSubagent().GetFailure().GetLost() != nil
}

// settlesLost reports whether an activity's settle concludes its run LOST, be the
// run a subagent or a shell.
func settlesLost(activity *conversationv1.AgentActivity) bool {
	return activityIsLost(activity) || bashIsLost(activity.GetBash())
}

// refuseLostOverSettled refuses a file-plane LOST terminal for a run whose
// detached_work row has already ended. One indexed lookup on
// detached_work(origin_unit); every other entry passes untouched.
func (d *DB) refuseLostOverSettled(ctx context.Context, tx *sql.Tx, r routed) error {
	run, lost := lostTerminalRun(r)
	if !lost || run == "" {
		return nil
	}
	var endedAtMs int64
	switch err := tx.QueryRowContext(ctx, lostOverSettledSQL, run).Scan(&endedAtMs); {
	case isNoRows(err):
		return nil
	case err != nil:
		return storagef(err, "reading whether run %q has already ended", run)
	}
	return invalidSitef(SiteLostOverSettled, entryField(r.index, ""),
		"entries[%d] concludes run %q LOST, but the record holds it as ended at %d; LOST is never true of a run whose ending is on record, so the recorded terminal stands (write_id=%q)",
		r.index, run, endedAtMs, r.writeID)
}

// lostOverEnding answers the frame that says how a subagent run ended, when R is a
// STREAM-PLANE entry that concludes the run LOST over the row holding that frame. It
// answers nil otherwise.
//
// A REVIVED SHIM READS THE LIVE WORK AND THEN CLOSES IT, and the shim it replaced can
// store the run's true ending in between. The late LOST is an ordinary race and not
// a producer's fault, so it is absorbed and its batch lands, where the file plane's
// is refused.
func lostOverEnding(r routed, prior *storedRow) (*conversationv1.AgentFrame, error) {
	if r.plane != planeStream || prior == nil || !activityIsLost(pageLineActivity(r.pageLine)) {
		return nil, nil
	}
	stored := &storev1.StoreEntry{}
	if err := proto.Unmarshal(prior.frame, stored); err != nil {
		return nil, storagef(err, "the stored frame of row %q cannot be decoded", r.upsertKey)
	}
	line := stored.GetAgentUpdate().GetServeableFrame()
	held := pageLineActivity(line)
	ended := held.GetSubagent().GetSuccess() != nil || held.GetSubagent().GetFailure() != nil
	if !ended || activityIsLost(held) {
		return nil, nil
	}
	return line.GetAgentItem().GetAgentFrame(), nil
}

// closeOnHeldEnding ends the live detached work of a run on ENDING, the frame its own
// row already holds.
//
// THE ROW MAY HAVE OPENED AFTER THE RUN ENDED. An announcement that lands behind the
// run's terminal opens it live, and the LOST absorbed here is what a revived shim
// writes to close it. Absorbed and nothing more, GetLiveWork would name the run to
// every shim after it.
func (d *DB) closeOnHeldEnding(ctx context.Context, tx *sql.Tx, ending *conversationv1.AgentFrame, now int64) error {
	run := ending.GetUpdate().GetActivity().GetActivityId().GetValue()
	blob, err := proto.Marshal(ending)
	if err != nil {
		return storagef(err, "re-serializing the ending the record holds of run %q", run)
	}
	return d.closeDetachedByOrigin(ctx, tx, run, blob, false, now)
}

// lostOverSettledSQL finds an ended row of the run. At package scope so the
// suite EXPLAINs the production text itself.
const lostOverSettledSQL = `SELECT ended_at_ms FROM detached_work
  WHERE origin_unit = ? AND ended_at_ms IS NOT NULL LIMIT 1`
