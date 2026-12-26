package merge

import (
	"context"
	"fmt"
	"sync"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/daemon/internal/ids"
)

// THE BUBBLE RENDERS THE MERGE'S VIEW (owner ruling, 2026-11-16). Whether a
// tab runs is never its publisher's to say: every tab a step publishes goes
// through renderTab with the bubble's hold, and the one republish
// (republishBubbles, which publishRosterQueue runs after every ledger write
// and every change of the queue's hold) redraws each bubble the moment its
// hold moves. A merge's ledger holds at most one live round
// (wsm.RecordTabInterval), so a merge whose view holds a stage held
// (viewOf) is held whole: every tab of its bubble that would run is drawn on
// hold, its subtabs' included, and the bubble and the roster cannot disagree.

// bubbleHold is whether one bubble's merge is held, and since when (0 when
// its queue's hold holds it, which names no instant of its own).
type bubbleHold struct {
	held   bool
	heldMS int64
}

// holdOf is the hold of the merge under LEASE whose queue QUEUEHELD says
// holds its merges, with HELDROUNDS the store's held live rounds
// (wsm.HeldMergeRounds): the same rule viewOf draws a live stage by.
func holdOf(lease ids.LeaseID, queueHeld bool, heldRounds map[ids.LeaseID]int64) bubbleHold {
	if at, held := heldRounds[lease]; held {
		return bubbleHold{held: true, heldMS: at}
	}
	return bubbleHold{held: queueHeld}
}

// publishedBubble is one bubble's tabs as their steps last published them,
// and the hold they were last drawn under.
type publishedBubble struct {
	ws    ids.WorkspaceID
	hold  bubbleHold
	order []string
	tabs  map[string]publishedTab
	// batch is the batch's bubble its merge draws in, nil for its own
	// (batchbubble.go).
	batch *batchBubble
}

// bubbleLocked answers LEASE's bubble, drawn in WS, made when none is held. The
// caller holds mu.
func (b *bubbles) bubbleLocked(ws ids.WorkspaceID, lease ids.LeaseID) *publishedBubble {
	if b.by == nil {
		b.by = map[ids.LeaseID]*publishedBubble{}
	}
	pb, ok := b.by[lease]
	if !ok {
		pb = &publishedBubble{ws: ws, tabs: map[string]publishedTab{}}
		b.by[lease] = pb
	}
	return pb
}

// publishedTab is one tab row as its step published it.
type publishedTab struct {
	key tabKey
	tab *frontendv1.FeedMergeTab
	// version counts the tab's publications, so a drawing of it tells whether
	// a newer one stands.
	version uint64
}

// bubbles holds every bubble's published tabs, by ledger.
type bubbles struct {
	mu sync.Mutex
	by map[ids.LeaseID]*publishedBubble
}

// keep records TAB under KEY in LEASE's bubble, drawn in WS, and answers it as
// kept and the hold the bubble is drawn under.
func (b *bubbles) keep(ws ids.WorkspaceID, lease ids.LeaseID, key tabKey, tab *frontendv1.FeedMergeTab) (publishedTab, bubbleHold) {
	b.mu.Lock()
	defer b.mu.Unlock()
	pb := b.bubbleLocked(ws, lease)
	id := key.kept()
	before, seen := pb.tabs[id]
	if !seen {
		pb.order = append(pb.order, id)
	}
	kept := publishedTab{key: key, tab: tab, version: before.version + 1}
	pb.tabs[id] = kept
	return kept, pb.hold
}

// kept is the name a bubble keeps the tab under KEY by.
func (key tabKey) kept() string { return key.id + "/" + key.sub }

// standing answers the tab under KEY as LEASE's bubble last published it and
// the hold the bubble stands under, false when it published none.
func (b *bubbles) standing(lease ids.LeaseID, key tabKey) (publishedTab, bubbleHold, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	pb, ok := b.by[lease]
	if !ok {
		return publishedTab{}, bubbleHold{}, false
	}
	tab, ok := pb.tabs[key.kept()]
	return tab, pb.hold, ok
}

// moved sets the hold of LEASE's bubble, drawn in WS, to HOLD, and answers
// whether it moved and its tabs to redraw. A bubble that published nothing
// yet records its hold too, so the footer reads it (holdOfLease).
func (b *bubbles) moved(ws ids.WorkspaceID, lease ids.LeaseID, hold bubbleHold) (bool, []publishedTab) {
	b.mu.Lock()
	defer b.mu.Unlock()
	pb := b.bubbleLocked(ws, lease)
	if pb.hold == hold {
		return false, nil
	}
	pb.hold = hold
	out := make([]publishedTab, 0, len(pb.order))
	for _, id := range pb.order {
		out = append(out, pb.tabs[id])
	}
	return true, out
}

// holdOfLease answers the hold LEASE's bubble was last drawn under.
func (b *bubbles) holdOfLease(lease ids.LeaseID) bubbleHold {
	b.mu.Lock()
	defer b.mu.Unlock()
	if pb, ok := b.by[lease]; ok {
		return pb.hold
	}
	return bubbleHold{}
}

// forget drops LEASE's bubble: its merge ended, or moved to another daemon.
func (b *bubbles) forget(lease ids.LeaseID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.by, lease)
}

// renderTab draws TAB under HOLD: a tab of a held bubble whose state would
// run (live, or waiting on the user) is drawn on hold, keeping when its work
// began; any other is drawn as published.
func renderTab(tab *frontendv1.FeedMergeTab, hold bubbleHold) *frontendv1.FeedMergeTab {
	if !hold.held {
		return tab
	}
	out := proto.Clone(tab).(*frontendv1.FeedMergeTab)
	kinds := out.ProtoReflect().Descriptor().Oneofs().ByName("kind")
	kindField := out.ProtoReflect().WhichOneof(kinds)
	if kindField == nil {
		panic("merge: a merge tab names no kind")
	}
	inner := out.ProtoReflect().Mutable(kindField).Message()
	states := inner.Descriptor().Oneofs().ByName("state")
	if states == nil {
		panic(fmt.Sprintf("merge: the %s tab has no state", kindField.Name()))
	}
	stateField := inner.WhichOneof(states)
	if stateField == nil || (stateField.Name() != "live" && stateField.Name() != "waiting_on_user") {
		return out
	}
	started := inner.Get(stateField).Message().Get(stateField.Message().Fields().ByName("started_at_ms")).Int()
	onHold := states.Fields().ByName("on_hold")
	if onHold == nil {
		panic(fmt.Sprintf("merge: the %s tab cannot be drawn on hold", kindField.Name()))
	}
	held := &frontendv1.FeedMergeTabHeld{StartedAtMs: started, HeldSinceMs: hold.heldMS}
	inner.Set(onHold, protoreflect.ValueOfMessage(held.ProtoReflect()))
	return out
}

// shortOfLanding reports whether STEP gets a merge ready to land.
func shortOfLanding(step mergefacts.MergeStep) bool {
	switch step {
	case mergefacts.StepRebasing, mergefacts.StepConflictResolution, mergefacts.StepTesting, mergefacts.StepFixing:
		return true
	}
	return false
}

// heldByQueue reports whether the hold of ENTRY's queue (QUEUEHELD) holds
// ENTRY's merge. A queue's hold stops a merge's own steps but never a turn:
// a merge out of line runs its repair turn whatever its queue does, and a
// pause leaves the turn of the step a merge stands on running until it ends
// (zettel.v1.UpdateMergeQueuePause.hard). A merge whose workspace runs a
// turn is therefore not held by its queue; only its own suspension holds it.
// It is the one answer the roster's stages and the bubble both draw by.
func (o *orchestrator) heldByQueue(queueHeld bool, entry mergestate.MergeQueueEntry) bool {
	if !queueHeld || entry.State == mergestate.MergeRemediating {
		return false
	}
	// A REBASE AND ITS TESTS RUN UNDER A DEPLOY'S HOLD, as the next batch is got ready
	// (preparesBatch); what else holds a queue leaves no run standing at one.
	if r, running := o.runFor(entry.Workspace); running && shortOfLanding(r.currentStep()) {
		return false
	}
	_, turning := o.deps.TurnInFlight(entry.Workspace)
	return !turning
}

// republishBubbles redraws the bubble of every merge in ENTRIES, REPO's
// queue, whose hold moved: QUEUEHELD is the queue's hold, and the store's
// held rounds each merge's own. publishRosterQueue runs it after every ledger
// write and every change of the queue's hold, so it is the ONE republish of
// the bubbles' hold.
//
// A BUBBLE'S HOLD MOVES AND ITS TABS ARE DRAWN IN ONE STEP under the head
// book's lock (moveHold), which the head that ends a bubble, and a handover's
// forgetting of one (forgetMoved), take too: a tab copied out before the end
// and drawn after it would stand live in an ended bubble for good. CTX's end
// is read under that lock and before the hold moves, so a cut redraw writes no
// further tab and the next one still finds the hold to draw.
func (o *orchestrator) republishBubbles(ctx context.Context, entries []mergestate.MergeQueueEntry, queueHeld bool, heldRounds map[ids.LeaseID]int64) {
	for _, entry := range entries {
		lease, ok := o.leaseOf(entry.Workspace)
		if !ok {
			continue
		}
		hold := holdOf(lease, o.heldByQueue(queueHeld, entry), heldRounds)
		if !o.moveHold(ctx, entry.Workspace, lease, hold) {
			continue
		}
		o.redrawHeldFacts(entry.Repo, entry.Workspace, lease)
	}
}

// redrawHeldFacts draws the footer's step of WS's merge from the hold its
// bubble, LEASE's, now stands under: its facts are installed again as they
// stand (install). The merge itself did not move, so a redraw under way still
// draws it. A MERGE NO LONGER KEYED BY LEASE ended or was handed to another
// daemon since, and its facts are left alone.
func (o *orchestrator) redrawHeldFacts(repo mergestate.RepoKey, ws ids.WorkspaceID, lease ids.LeaseID) {
	o.install(repo, ws, func(standing MergeFacts, stands bool) (MergeFacts, bool) {
		ledger, keyed := o.ledgerOf[ws]
		return standing, keyed && ledger == lease && stands && (standing.State == StateMerging || standing.State == StateQueued)
	}, false)
}

// moveHold draws the bubble of LEASE, in WS, under HOLD, and answers whether
// its hold moved: false too once CTX or the bubble itself ended.
func (o *orchestrator) moveHold(ctx context.Context, ws ids.WorkspaceID, lease ids.LeaseID, hold bubbleHold) bool {
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	if ctx.Err() != nil || o.heads.resolved[lease] {
		return false
	}
	changed, tabs := o.bubbleTabs.moved(ws, lease, hold)
	for _, t := range tabs {
		o.drawTab(ws, lease, t, hold, drawnAs(t, hold))
	}
	return changed
}

// forgetBubble drops the tabs kept of LEASE's bubble, which ended.
func (o *orchestrator) forgetBubble(lease ids.LeaseID) {
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	o.bubbleTabs.forget(lease)
}
