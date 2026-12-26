package cachelapse

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"zettel/daemon/internal/state"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// NO PARK CUTS A KEEP-ALIVE IN FLIGHT, WHOEVER ASKS FOR IT. The shim refuses a
// park, a bounce's stand-down and any other unforced one while a keep-alive it
// sent is unanswered (the shim's UnansweredKeepalives); this keeps the daemon
// from asking, and a keep-alive from going out to a shim being parked. Only the
// keeper's own stand-downs used to wait for the answer (answer.go); the drain
// takes parks other owners ask for too (a queued merge's, a fold's, the idle
// sweep's), and none of those knew of the keep-alive. 2026-12-24 03:33:46: a
// handover's successor sent a keep-alive, its merge recovery asked for the
// queued merge's park 1.1s later, the park cut the keep-alive, and the cache
// lapsed at its old anchor.
//
// THE TWO EXCLUDE EACH OTHER UNDER ONE LOCK (flights.mu). A keep-alive is
// claimed before the shim is asked for it, and refused while a park holds the
// workspace; a park holds the workspace before its directive, and is refused
// while a keep-alive is out. Whichever claims first, the other waits, so no
// timing lets a park reach a shim under a keep-alive. A refused park is asked
// again once the keep-alive settles, which AnswerBound bounds.

// flights is which workspaces' keep-alives are out, and which a park holds.
// It is read by the drain's goroutines, so it has a lock of its own; the rest
// of the Keeper's maps are Run's alone.
type flights struct {
	mu sync.Mutex
	// out is when each keep-alive in flight was sent.
	out map[ids.WorkspaceID]time.Time
	// parks counts the parks holding each workspace.
	parks map[ids.WorkspaceID]int
	// refused is each workspace a park was refused on since its keep-alive
	// went out: the park is asked again when the keep-alive settles.
	refused map[ids.WorkspaceID]bool
	// settled is when the last keep-alive this Keeper saw settle was sent, so
	// the row's own instant is not read as one still out.
	settled map[ids.WorkspaceID]time.Time
	// lapses is the latest projected lapse each shim stated, which says
	// whether a predecessor's keep-alive was answered.
	lapses map[ids.WorkspaceID]time.Time
}

func newFlights() *flights {
	return &flights{
		out:     map[ids.WorkspaceID]time.Time{},
		parks:   map[ids.WorkspaceID]int{},
		refused: map[ids.WorkspaceID]bool{},
		settled: map[ids.WorkspaceID]time.Time{},
		lapses:  map[ids.WorkspaceID]time.Time{},
	}
}

// begin claims WS for a keep-alive sent at SENT, answering false when a park
// holds it.
func (f *flights) begin(ws ids.WorkspaceID, sent time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.parks[ws] > 0 {
		return false
	}
	f.out[ws] = sent
	return true
}

// end settles WS's keep-alive, answering whether a park was refused under it.
func (f *flights) end(ws ids.WorkspaceID) (refused bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sent, out := f.out[ws]; out {
		f.settled[ws] = sent
	}
	refused = f.refused[ws]
	delete(f.out, ws)
	delete(f.refused, ws)
	return refused
}

// stated notes the projected lapse WS's shim stated.
func (f *flights) stated(ws ids.WorkspaceID, lapse *conversationv1.SessionCacheLapse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lapses[ws] = time.UnixMilli(lapse.GetLapsesAtMs())
}

// park claims WS for a park. INHERITED, when set, is a keep-alive another
// daemon sent that may still be out. A nil release is a refusal: SENT is when
// the keep-alive in flight was sent, and TOOKUP whether it is INHERITED, now
// counted as out.
func (f *flights) park(ws ids.WorkspaceID, inherited *time.Time, interval time.Duration) (release func(), sent time.Time, tookUp bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sent, out := f.out[ws]
	if !out && inherited != nil && inherited.After(f.settled[ws]) && f.lapses[ws].Before(inherited.Add(interval)) {
		sent, out, tookUp = *inherited, true, true
		f.out[ws] = sent
	}
	if out {
		f.refused[ws] = true
		return nil, sent, tookUp
	}
	f.parks[ws]++
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.parks[ws]--; f.parks[ws] == 0 {
			delete(f.parks, ws)
		}
	}, time.Time{}, false
}

// HoldForPark holds WS's keep-alives off while the drain parks it, answering
// the hold's release (drain.Deps.HoldKeepalives). A nil release is a
// keep-alive in flight, sent at SENT: the park is not taken, and is asked
// again once the keep-alive settles.
//
// A PREDECESSOR'S KEEP-ALIVE COUNTS. A workspace handed over with one out
// carries it on the row (workspacestate.Workspace.LastKeepaliveAt), and the shim restates
// its projected lapse to every new watch, so one sent within AnswerBound whose
// restated lapse has not moved is still in flight. The loop then awaits its
// answer as it awaits its own.
func (k *Keeper) HoldForPark(ctx context.Context, ws ids.WorkspaceID) (release func(), sent time.Time, err error) {
	inherited, err := k.rowKeepalive(ctx, ws)
	if err != nil {
		return nil, time.Time{}, err
	}
	release, sent, tookUp := k.flights.park(ws, inherited, k.deps.Interval)
	if tookUp {
		k.enqueue(edge{ws: ws, kind: edgeKeepaliveInherited, sent: sent, why: "another daemon's keep-alive is still in flight"})
	}
	return release, sent, nil
}

// rowKeepalive answers when the keep-alive on WS's row was sent, nil when it
// can no longer be in flight: none was sent, its bound has passed, or a turn
// has ended since.
func (k *Keeper) rowKeepalive(ctx context.Context, ws ids.WorkspaceID) (*time.Time, error) {
	record, err := k.deps.DB.Workspace(ctx, ws)
	if errors.Is(err, state.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cachelapse: read whether %q has a keep-alive in flight: %w", ws, err)
	}
	at := record.LastKeepaliveAt
	if at == nil || !k.deps.Clock.Now().Before(at.Add(AnswerBound)) {
		return nil, nil
	}
	if turn := record.LastTurnEndedAt; turn != nil && turn.After(*at) {
		return nil, nil
	}
	return at, nil
}

// inherit awaits the answer of a keep-alive another daemon sent WS at SENT.
// The session's stand-down is decided afresh once it settles.
func (k *Keeper) inherit(ws ids.WorkspaceID, sent time.Time) {
	if _, awaiting := k.answering[ws]; awaiting {
		return
	}
	k.answering[ws], k.answerBy[ws], k.answerKeepsUp[ws] = sent, sent.Add(AnswerBound), true
	k.deps.Log.Global().Info(opDrive, "a keep-alive another daemon sent is still in flight; its answer is awaited before the session is parked",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "sent": sent, "answer_by": k.answerBy[ws]})
}

// flightOver settles WS's keep-alive in flight, however it ended, and asks
// again for a park refused under it.
func (k *Keeper) flightOver(ws ids.WorkspaceID) {
	if k.flights.end(ws) {
		k.deps.RetryPark(ws)
	}
}

// ShimDeparted is WS's shim gone, by this daemon's order or its own death: a
// keep-alive in flight on it is never answered. It never blocks.
func (k *Keeper) ShimDeparted(ws ids.WorkspaceID) {
	k.enqueue(edge{ws: ws, kind: edgeShimDeparted, why: "its shim departed"})
}

// answerLost ends WS's wait on a keep-alive whose shim departed under it, at
// once rather than at AnswerBound. No stand-down follows: the session went
// with the shim. INFO: the departure is recorded where it happened.
func (k *Keeper) answerLost(ctx context.Context, ws ids.WorkspaceID) {
	sent, awaiting := k.answering[ws]
	if !awaiting {
		return
	}
	k.deps.Log.Global().Info(opDrive, "the shim departed under its keep-alive, which is never answered; the cache lapses at its old anchor",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "trigger": k.triggerOf(ws), "sent": sent})
	k.keepLiveFailed(ws, "beat_failed", beatFailed("the shim departed before the vendor answered the keep-alive"), false)
	k.answerKeepsUp[ws] = true
	k.settleAnswer(ctx, ws, sent, nil)
}
