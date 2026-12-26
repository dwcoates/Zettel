package sessionwatcher

import (
	"time"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// THE SHIM'S STATEMENT THAT WORK IS LIVE IN IT HOLDS THE WORKSPACE BUSY.
//
// The shim is the sole authority on its own liveness: its refusal of an
// unforced stand-down (shim.v1.KillSessionFailure.live) is atomic. This
// watcher's own reading is advice for when to ask, and once the shim has
// contradicted it, the reading is not asked again until the shim itself states
// a change: the named turn's end, a re-announcement or a session update that
// leaves the refusal's facts behind, or the watcher's close or departure.
// NEVER A TIMER: a statement that expired on its own would re-take the bounce
// over the very work the shim named.
//
// Regression, 2026-12-01 (cee-triage-skill): the shim refused a stand-down
// naming a turn this watcher had closed the day before. The watcher still read
// the workspace free, so every later edge (the cold park's lease change, the
// killed replacement's departure) took the bounce again at once: about 900
// shims were spawned and killed in ten minutes and the host's load reached 8.

// A REFUSAL IS AS OLD AS THE ASK IT ANSWERS. The relaunch hands it over only
// once its run has ended, which is after it asked the shim to let its session
// go as well (rollout carryWork, up to 25s), and the shim's streams go on
// moving this watcher meanwhile. So the watcher marks the ask
// (StandDownAsked), and what the shim stated after that mark is newer than the
// refusal: it is never judged against the refusal as a disagreement, and a
// refusal it leaves nothing of holds nothing.
//
// Regression, 2026-12-23 (webapp-suite): the shim refused naming no turn,
// adopted a turn 151ms later, and refused to let its session go after 10s. The
// refusal, judged then against the adopted turn, was recorded as the two
// disagreeing.

// standDownAsk is what this watcher held as an unforced stand-down was asked
// of its shim, and what the shim has stated since.
type standDownAsk struct {
	// turn is the turn in flight at the ask; nil when none was.
	turn *ids.TurnID
	// ended is every turn whose end the shim stated since the ask.
	ended map[ids.TurnID]struct{}
	// restated is whether the shim stated its live-work level or its vendor's
	// activity since the ask.
	restated bool
}

// StandDownAsked implements Watcher.
func (w *watcher) StandDownAsked() {
	w.mu.Lock()
	defer w.mu.Unlock()
	ask := &standDownAsk{ended: map[ids.TurnID]struct{}{}}
	if w.turn != nil {
		held := *w.turn
		ask.turn = &held
	}
	w.standDownAsk = ask
	w.log.Debug("daemon.sessionwatcher.stand_down_asked", "an unforced stand-down is being asked of the shim; what the shim states from here on is newer than its refusal", dlog.Context{
		"turn_in_flight": ids.Optional(w.turn),
	})
}

// outlivedLocked reports whether the shim has stated, since the ask STATED
// answers, that everything STATED named is over: the end of its turn, or, when
// it named none, an empty live-work level and an idle vendor. No later
// statement would clear such a refusal, because its clearing already came.
func (w *watcher) outlivedLocked(ask *standDownAsk, stated ShimLive) bool {
	if ask == nil {
		return false
	}
	if stated.Turn != nil {
		_, ended := ask.ended[*stated.Turn]
		return ended
	}
	return ask.restated && w.statedIdleLocked()
}

// statedIdleLocked reports whether the shim's session updates, as last stated,
// leave nothing of what a refusal naming no turn counts: no live-work level and
// an idle vendor.
func (w *watcher) statedIdleLocked() bool {
	return len(w.level) == 0 && !w.vendorBusy
}

// ShimLive is the shim's own statement of work live in it, as this watcher
// holds it.
type ShimLive struct {
	// Turn is the turn in flight the shim named; nil when it named none.
	Turn *ids.TurnID
	// LiveWork is how many detached items the shim named live.
	LiveWork int
	// VendorBusy is whether the shim stated its vendor busy. A statement from
	// a shim whose contract predates SESSION_CONTRACT_VENDOR_ACTIVITY_LEVEL
	// names no activity, and its vendor is read as idle.
	VendorBusy bool
	// KeepaliveAlone is whether the shim named an unanswered keep-alive as all
	// that is live in it: no turn, no detached work, nothing else of the
	// vendor's.
	KeepaliveAlone bool
	// At is when this watcher took the statement.
	At time.Time
	// Source names the statement: a stand-down refusal, or a re-announcement.
	Source string
}

// The sources a ShimLive is taken from.
const (
	shimLiveRefusal     = "stand_down_refused"
	shimLiveReannounced = "reannounced"
)

// shimLiveOf reads one SessionLive as the statement the watcher holds.
func shimLiveOf(turn *conversationv1.TurnId, liveWork int, activity *conversationv1.SessionVendorActivity, at time.Time, source string) ShimLive {
	stated := ShimLive{LiveWork: liveWork, At: at, Source: source}
	if value := turn.GetValue(); value != "" {
		named := ids.TurnID(value)
		stated.Turn = &named
	}
	stated.VendorBusy = activity != nil && vendorBusyOf(activity)
	stated.KeepaliveAlone = stated.Turn == nil && liveWork == 0 && keepaliveAloneOf(activity)
	return stated
}

// context is the statement's record fields.
func (s ShimLive) context() dlog.Context {
	return dlog.Context{
		"shim_turn_in_flight": ids.Optional(s.Turn), "shim_live_work": s.LiveWork,
		"shim_vendor_busy": s.VendorBusy, "shim_source": s.Source,
	}
}

// ShimLive implements Watcher.
func (w *watcher) ShimLive() (ShimLive, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.shimLive == nil {
		return ShimLive{}, false
	}
	stated := *w.shimLive
	if stated.Turn != nil {
		turn := *stated.Turn
		stated.Turn = &turn
	}
	return stated, true
}

// OnStandDownRefusedLive implements Watcher.
func (w *watcher) OnStandDownRefusedLive(live *conversationv1.SessionLive) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.departure != nil {
		w.log.Debug("daemon.sessionwatcher.shim_live", "a stand-down refusal reached a watcher that no longer watches its shim; it holds nothing", dlog.Context{
			"closed": w.closed, "departed": w.departure != nil,
		})
		return
	}
	stated := shimLiveOf(live.GetTurnInFlight(), len(live.GetLiveWork()), live.GetVendorActivity(), w.clock.Now(), shimLiveRefusal)
	ask := w.standDownAsk
	w.standDownAsk = nil
	if w.outlivedLocked(ask, stated) {
		w.log.Info("daemon.sessionwatcher.shim_live_outlived", "the work the shim refused a stand-down over ended before its refusal was handed over; the refusal holds nothing", dlog.Merge(stated.context(), dlog.Context{
			"turn_in_flight": ids.Optional(w.turn), "vendor_busy": w.vendorBusy,
		}))
		return
	}
	w.takeShimLiveLocked(stated, ask)
}

// takeShimLiveLocked holds the watcher to one statement of the shim's
// liveness: freeness reads it until the shim states a change. The freeness
// judgement runs at once, so the statement's clearing is the busy-to-free
// edge that re-takes what waited on it. ASK is the stand-down ask a refusal
// answers, nil for a re-announcement.
func (w *watcher) takeShimLiveLocked(stated ShimLive, ask *standDownAsk) {
	w.shimLive = &stated
	fields := dlog.Merge(stated.context(), dlog.Context{
		"turn_in_flight": ids.Optional(w.turn), "live_work": len(w.liveWorkLocked().Names()), "vendor_busy": w.vendorBusy,
	})
	if stated.Source == shimLiveReannounced {
		w.log.Info("daemon.sessionwatcher.shim_live", "the shim's re-announcement names a turn in flight this daemon does not hold; its statement holds the workspace busy until the shim itself states otherwise", fields)
	} else {
		w.log.Info("daemon.sessionwatcher.shim_live", "the shim refused a stand-down as live; its statement holds the workspace busy until the shim itself states otherwise", fields)
	}
	w.disagreementLocked(stated, ask)
	w.signalFreenessLocked()
}

// disagreementLocked records, at ERROR and ONCE PER TURN, a statement whose
// turn in flight is not the one this watcher holds: the shim names a turn the
// watcher does not hold, or none while the watcher holds one. The shim's
// statement holds either way; the record is where the two ledgers' split
// shows.
//
// A TURN THAT STOOD UP SINCE THE ASK SPLITS NOTHING: a refusal naming no turn
// was made before it, so the watcher is only ahead of the refusal.
func (w *watcher) disagreementLocked(stated ShimLive, ask *standDownAsk) {
	shim, own := ids.Optional(stated.Turn), ids.Optional(w.turn)
	if shim == own {
		return
	}
	if shim == "" && ask != nil && own != ids.Optional(ask.turn) {
		w.log.Debug("daemon.sessionwatcher.shim_live_overtaken", "a turn stood up after the stand-down was asked, so the shim's refusal naming none is older than it", dlog.Merge(stated.context(), dlog.Context{
			"turn_in_flight": own, "turn_at_ask": ids.Optional(ask.turn),
		}))
		return
	}
	named := shim
	if named == "" {
		named = own
	}
	if _, recorded := w.disagreedTurns[ids.TurnID(named)]; recorded {
		return
	}
	w.disagreedTurns[ids.TurnID(named)] = struct{}{}
	w.log.Error("daemon.sessionwatcher.shim_live_disagreement", "the shim and this daemon disagree about the turn in flight; the shim's statement holds", dlog.Merge(stated.context(), dlog.Context{
		"invariant_violation": "shim_and_daemon_disagree_on_turn_in_flight",
		"shim_turn_in_flight": shim, "turn_in_flight": own,
	}))
}

// clearShimLiveLocked drops the shim's statement because the shim stated a
// change, and re-judges freeness. WHY names the change. It reports whether a
// statement stood.
func (w *watcher) clearShimLiveLocked(why string) bool {
	if w.shimLive == nil {
		return false
	}
	cleared := *w.shimLive
	w.shimLive = nil
	w.log.Info("daemon.sessionwatcher.shim_live_cleared", "the shim stated a change to the work it refused a stand-down over; its statement no longer holds the workspace busy", dlog.Merge(cleared.context(), dlog.Context{
		"why": why,
	}))
	w.signalFreenessLocked()
	return true
}

// shimTurnEndedLocked clears a statement naming TURN, which just ended, and
// marks the end for a refusal still to be handed over.
func (w *watcher) shimTurnEndedLocked(turn ids.TurnID) {
	if w.standDownAsk != nil {
		w.standDownAsk.ended[turn] = struct{}{}
	}
	if w.shimLive == nil || w.shimLive.Turn == nil || *w.shimLive.Turn != turn {
		return
	}
	w.clearShimLiveLocked("named_turn_ended")
}

// shimStatedIdleLocked clears a statement that named no turn once the shim's
// own session updates state what its refusal counted all gone: no live-work
// level and an idle vendor (the shim's stand-down blockers less the turn).
// SOURCE names the update. The update is marked for a refusal still to be
// handed over.
func (w *watcher) shimStatedIdleLocked(source string) {
	if w.standDownAsk != nil {
		w.standDownAsk.restated = true
	}
	if w.shimLive == nil || w.shimLive.Turn != nil || !w.statedIdleLocked() {
		return
	}
	w.clearShimLiveLocked(source)
}

// reannouncedShimLiveLocked holds the shim's statement to its re-announced
// facts, the shim's newest whole statement of what runs in it:
//
//   - a turn in flight the watcher does not hold is the same disagreement as
//     a refusal naming it, taken the same way;
//   - the turn the statement already names keeps it;
//   - facts that leave the session free (no turn, no live work, an idle
//     vendor) clear it;
//   - any other facts replace it.
//
// A statement standing after it keeps the caller's freeness judgement from
// raising an edge on the watcher's own reading.
func (w *watcher) reannouncedShimLiveLocked(started *conversationv1.SessionStarted) {
	stated := shimLiveOf(started.GetTurnInFlight(), len(started.GetLiveWork()), started.GetVendorActivity(), w.clock.Now(), shimLiveReannounced)
	held := stated.Turn != nil && w.turn != nil && *w.turn == *stated.Turn
	switch {
	case stated.Turn != nil && !held:
		if w.shimLive != nil && w.shimLive.Turn != nil && *w.shimLive.Turn == *stated.Turn {
			return
		}
		w.takeShimLiveLocked(stated, nil)
	case w.shimLive == nil:
	case stated.Turn != nil && w.shimLive.Turn != nil && *w.shimLive.Turn == *stated.Turn:
	case stated.Turn == nil && stated.LiveWork == 0 && !stated.VendorBusy:
		w.clearShimLiveLocked("reannounced_free")
	default:
		w.shimLive = &stated
		w.log.Info("daemon.sessionwatcher.shim_live_restated", "the shim's re-announcement restates the work live in it; its statement replaces the one held", stated.context())
	}
}
