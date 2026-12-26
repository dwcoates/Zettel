package sidebar

import (
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/ladder"
)

// THE ROSTER READS OF A FOOTER ONLY WHAT IT DRAWS (footerDrawn), in one place
// (footerSource). A footer publishes far more than a row draws: a waiting
// merge's place, a step's progress, a turn's activity. Each publication told
// the roster to draw again, and one move of a merge queue moves every waiting
// merge's place, so on 2026-12-23 one queue change cost a whole render per
// merge waiting on it. So a workspace's reading is KEPT from the render that
// took it, and a publication whose reading equals the kept one moves nothing
// the roster draws and renders nothing (footerMoved).
//
// NO HAND-KEPT LIST SAYS WHICH FACTS COUNT. The roster holds no footer, only
// this reading of one (footerSource), so a row that draws a new fact cannot be
// written without adding it to footerDrawn, whose equality is Go's own.

// footerSource reads a workspace's footer, LOG taking what the projection
// records. It is a function and not the footer it reads, which nothing else in
// the roster can therefore reach.
type footerSource func(ws ids.WorkspaceID, log dlog.Logger) footerRead

// footerRead is one reading of a workspace's footer.
type footerRead struct {
	drawn footerDrawn
	// statusNames and beneathNames are what the records of the reading name
	// (Status's and SessionStatus's). They are never drawn, so a move of them
	// alone renders nothing.
	statusNames, beneathNames footerNames
}

// footerDrawn is everything the roster draws of a workspace's footer. It is
// comparable: two equal readings draw the same row.
type footerDrawn struct {
	// status is the status the row projects.
	status statusDrawn
	// beneath is the status the workspace's session stands on beneath its
	// merge, and hasBeneath whether a merge stands for one to be beneath.
	beneath    statusDrawn
	hasBeneath bool
	// mergeWaits reports a synchronous merge waiting in its queue's line
	// (mergeWaitsInLine).
	mergeWaits bool
	// mergeStarted is when the merge in flight started, and turnStarted when
	// the turn running did (runningTurnStart).
	mergeStarted, turnStarted instantMs
}

// statusDrawn is what the roster draws of one footer status.
type statusDrawn struct {
	// claim is the ladder claim the status makes, and claimed whether it makes
	// one: an unset status makes none.
	claim   ladder.Claim
	claimed bool
	// arm is the arm the row draws on every rung above idle (drawnArm), empty
	// on the idle rung, whose arm is the roster's own (idleArm).
	arm string
	// awaiting reports correspondence awaited from another workspace.
	awaiting bool
}

// footerNames is what a record names of one footer status.
type footerNames struct {
	// arm is the footer's own arm, and awaited the workspace whose
	// correspondence it awaits, empty for none.
	arm, awaited string
}

// instantMs is an instant in epoch ms that may not stand.
type instantMs struct {
	ms  int64
	set bool
}

// instantOf is AT as a comparable value.
func instantOf(at *int64) instantMs {
	if at == nil {
		return instantMs{}
	}
	return instantMs{ms: *at, set: true}
}

// pointer answers the instant as a wire field takes it, nil when none stands.
func (i instantMs) pointer() *int64 {
	if !i.set {
		return nil
	}
	ms := i.ms
	return &ms
}

// readerOf is the roster's one reading of FOOTER.
func readerOf(footer FooterStatus) footerSource {
	return func(ws ids.WorkspaceID, log dlog.Logger) footerRead {
		status, beneath := footer.Status(ws), footer.SessionStatus(ws)
		out := footerRead{
			drawn: footerDrawn{
				status:       statusDrawnOf(status, log),
				mergeWaits:   mergeWaitsInLine(status),
				mergeStarted: instantOf(footer.MergeStartedAt(ws)),
				turnStarted:  instantOf(runningTurnStart(footer.TurnClock(ws))),
			},
			statusNames: footerNamesOf(status),
		}
		if beneath != nil {
			out.drawn.beneath, out.drawn.hasBeneath = statusDrawnOf(beneath, log), true
			out.beneathNames = footerNamesOf(beneath)
		}
		return out
	}
}

// statusDrawnOf is what the roster draws of STATUS.
func statusDrawnOf(status *frontendv1.FooterStatus, log dlog.Logger) statusDrawn {
	out := statusDrawn{awaiting: status.GetBackground().GetAwaiting() != nil}
	out.claim, out.claimed = ladder.FooterClaim(status)
	if out.claimed && out.claim != ladder.Idle {
		out.arm = drawnArm(status, log)
	}
	return out
}

// footerNamesOf is what a record names of STATUS.
func footerNamesOf(status *frontendv1.FooterStatus) footerNames {
	return footerNames{arm: footerArmName(status), awaited: status.GetBackground().GetAwaiting().GetAwaitedName()}
}

// keepFooter answers WS's footer reading for this render, read again when the
// workspace's inputs moved since K kept one (KEY, kept.go). Caller holds mu.
func (r *resolver) keepFooter(ws ids.WorkspaceID, k *kept, key keptKey, log dlog.Logger) footerRead {
	if !k.footerKept || k.footerKey != key {
		k.footer, k.footerKey, k.footerKept = r.footer(ws, log), key, true
	}
	return k.footer
}

// footerMoved reports whether WS's footer moved anything the roster draws
// since the render that last read it. A fact told before any registry is
// recorded as one taken early, as every other fact is, so it counts as moved;
// a workspace the registry does not carry has no row for its footer to move.
// Caller holds mu.
func (r *resolver) footerMoved(ws ids.WorkspaceID) bool {
	if !r.state.regSeen {
		return true
	}
	if _, registered := r.state.record(ws); !registered {
		return false
	}
	k := r.state.keptOf(ws)
	return !k.footerKept || r.footer(ws, dlog.Nowhere()).drawn != k.footer.drawn
}

// footersMoved touches every registered workspace whose footer moved anything
// the roster draws (footerMoved), and answers whether any did: a daemon-scoped
// fault stands on every workspace at once. Caller holds mu.
func (r *resolver) footersMoved() bool {
	moved := false
	for _, rec := range r.state.reg.Workspaces {
		if r.footerMoved(rec.ID) {
			r.state.touch(rec.ID)
			moved = true
		}
	}
	return moved
}

// A FACT THAT MOVES NOTHING DRAWN RENDERS NOTHING, SAVE WHEN THE CLOCK OWES A
// RENDER. Some of what a roster draws moves with no fact: a merge leaves the
// last 24 hours, midnight ends "today", a backlogged workspace's cache lapses,
// a shim's hold runs out. No timer publishes those moves; the next fact did,
// whatever it said. So each render notes the earliest instant such a move
// falls due (noteDue), and a fact told from then on renders though it moves
// nothing itself (clockOwes). An interaction that rendered nothing falls due at
// once when something counts from its instant (countsFromInteraction).

// countsFromInteraction reports whether anything but WS's own row counts from
// the instant the user last interacted with it: a thread's recency, stated by
// every render, or a workspace's shim hold and its page's rank for the recent
// floor. The selection holds the shim and the page of the workspace it is on
// whatever that instant is, so a reader's scroll there moves neither. Caller
// holds mu.
func (r *resolver) countsFromInteraction(ws ids.WorkspaceID) bool {
	if r.state.selected == nil || *r.state.selected != ws {
		return true
	}
	rec, registered := r.state.record(ws)
	return registered && rec.IsThread()
}

// noteDue notes that what the last roster drew moves at AT with no fact.
// Caller holds mu.
func (r *resolver) noteDue(at time.Time) {
	if r.state.dueAt.IsZero() || at.Before(r.state.dueAt) {
		r.state.dueAt = at
	}
}

// clockOwes answers a fact that moved nothing the roster draws: whether it
// renders all the same, since something the last render drew has moved with the
// clock. One that does not is noted for the pages a rule holds with no
// deadline of its own (noteHeldStill), which it finds still held; and one told
// while the lid is closed and quiet leaves the roster stale, so the lid's
// opening publishes what the clock moved meanwhile. Caller holds mu.
func (r *resolver) clockOwes() bool {
	now := r.clock.Now()
	if !r.state.dueAt.IsZero() && !now.Before(r.state.dueAt) {
		return true
	}
	r.state.heldThrough = now
	if r.quiet.Quiet() {
		r.quietStale = true
	}
	return false
}

// owesRowOf answers a fact about WS that moved nothing the roster draws:
// whether it renders all the same, for the clock (clockOwes) or for an
// interaction with WS whose moved instant its row does not state yet
// (restamped), which a fact about WS itself states. Caller holds mu.
func (r *resolver) owesRowOf(ws ids.WorkspaceID) bool {
	_, restamped := r.state.restamped[ws]
	return restamped || r.clockOwes()
}
