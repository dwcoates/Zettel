package merge

import (
	"context"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/mergestate"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"

	"zettel/daemon/internal/feedid"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// A BATCH HAS ONE BUBBLE (owner ruling, 2026-12-25): its mediator's. Every run of
// one of its merges draws its tabs there (tabHome), a repair's turn draws in its tab
// there (address), and each merge's own bubble names it as the feed it opens
// (frontend.v1.FeedMergeHead.shared_bubble), so all of them show the same thing. A
// merge's own bubble keeps its head, whose outcome is its own, and its queue tab.
//
// A TAB THERE IS KEYED BY THE MERGE WHOSE RUN DREW IT, so two merges' rebases are two
// tabs. Those of the steps each merge takes name it; the tests, the fixing and the
// deploy are the whole batch's and name none.
//
// WHERE A MERGE DRAWS IS READ OFF ITS QUEUE'S BATCHES (placeBubbles), at every
// drawing of the queue, before a run's first step in its batch, and as a restart
// takes the merge back.

const opBatchBubble = "daemon.merge.batch_bubble"

// movedBubbleSummary settles what still ran in a bubble its merge no longer draws in.
const movedBubbleSummary = "this merge went on in another bubble"

// batchBubble is the bubble a batch's merges draw in, as one of them draws in it.
type batchBubble struct {
	mediator *workspacev1.WorkspaceRef
	// name is the batch's, and member the drawing merge's.
	name, member string
	startedMS    int64
	// begun is whether any of the batch's merges was started on.
	begun bool
}

// batchLedger is the identity of MEDIATOR's batch's bubble. A mediator serves one
// batch, so its own id names it.
func batchLedger(mediator ids.WorkspaceID) ids.LeaseID { return "batch-" + ids.LeaseID(mediator) }

func (b *batchBubble) ws() ids.WorkspaceID { return ids.WorkspaceID(b.mediator.GetId()) }

func (b *batchBubble) ledger() ids.LeaseID { return batchLedger(b.ws()) }

// shared is what the head of a merge's own bubble names it by.
func (b *batchBubble) shared() *frontendv1.FeedMergeSharedBubble {
	return &frontendv1.FeedMergeSharedBubble{Workspace: b.mediator, Feed: headFeedID(b.ws(), b.ledger())}
}

// stage is the stage of every live head of the batch.
func (b *batchBubble) stage() headStage {
	if b.begun {
		return stageMerging
	}
	return stageWaiting
}

// key is KEY as the merge under LEASE draws it here.
func (b *batchBubble) key(lease ids.LeaseID, key tabKey) tabKey {
	key.sub = string(lease) + "/" + key.sub
	if key.parent != nil {
		parent := b.key(lease, *key.parent)
		key.parent = &parent
	}
	return key
}

// labelled is TAB as drawn here under KEY.
func (b *batchBubble) labelled(key tabKey, tab *frontendv1.FeedMergeTab) *frontendv1.FeedMergeTab {
	switch {
	case tab == nil:
		return nil
	case key.id != TabRebasing && key.id != TabConflicts && key.id != TabCommitting:
		return tab
	}
	out := proto.Clone(tab).(*frontendv1.FeedMergeTab)
	out.Label = textLabel(fmt.Sprintf("%s %s", tabWord(key.id), b.member), int(tab.GetLabel().GetRound()))
	return out
}

// placed is where WS's merge under LEASE draws TAB under KEY, and what it draws: as
// it stands in the merge's own bubble, which is where a nil B, or its queue tab, is.
func (b *batchBubble) placed(ws ids.WorkspaceID, lease ids.LeaseID, key tabKey, tab *frontendv1.FeedMergeTab) (ids.WorkspaceID, ids.LeaseID, tabKey, *frontendv1.FeedMergeTab) {
	if b == nil || key.id == TabQueue {
		return ws, lease, key, tab
	}
	return b.ws(), b.ledger(), b.key(lease, key), b.labelled(key, tab)
}

// tabHome addresses the row WS's merge under LEASE draws KEY as.
func (o *orchestrator) tabHome(ws ids.WorkspaceID, lease ids.LeaseID, key tabKey) feedid.Ref {
	ws, lease, key, _ = o.bubbleTabs.batchOf(lease).placed(ws, lease, key, nil)
	return tabRef(ws, lease, key)
}

// batchOf answers the batch bubble LEASE's merge draws in, nil for its own.
func (b *bubbles) batchOf(lease ids.LeaseID) *batchBubble {
	b.mu.Lock()
	defer b.mu.Unlock()
	if pb, ok := b.by[lease]; ok {
		return pb.batch
	}
	return nil
}

// drawIn has WS's merge under LEASE draw in BATCH from here on, nil for its own
// bubble. When that moves it, the tabs it drew where it was are answered with where
// that is, and forgotten; its queue tab, always its own, stays.
func (b *bubbles) drawIn(ws ids.WorkspaceID, lease ids.LeaseID, batch *batchBubble) (from *batchBubble, left []publishedTab) {
	b.mu.Lock()
	defer b.mu.Unlock()
	pb, ok := b.by[lease]
	if !ok {
		if batch == nil {
			return nil, nil
		}
		pb = b.bubbleLocked(ws, lease)
	}
	from = pb.batch
	pb.batch = batch
	if from == batch || from != nil && batch != nil && from.ws() == batch.ws() {
		return from, nil
	}
	var kept []string
	for _, id := range pb.order {
		if tab := pb.tabs[id]; tab.key.id != TabQueue {
			left = append(left, tab)
			delete(pb.tabs, id)
			continue
		}
		kept = append(kept, id)
	}
	pb.order = kept
	return from, left
}

// placeBubbles has every merge of ENTRIES, REPO's stored queue, draw where MODE says:
// in its batch's bubble, or in its own. It answers the bubble of each batch being
// worked on, by its mediator.
func (o *orchestrator) placeBubbles(ctx context.Context, repo mergestate.RepoKey, mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry) (map[ids.WorkspaceID]batchBubble, error) {
	standing := map[ids.WorkspaceID]batchBubble{}
	members := map[ids.WorkspaceID]*batchBubble{}
	place := func(batch mergestate.QueueBatch, landed bool) error {
		if batch.Mediator == "" {
			return nil
		}
		record, err := o.deps.DB.Workspace(ctx, batch.Mediator)
		if err != nil {
			return fmt.Errorf("merge: reading the mediator %s of a batch: %w", batch.Mediator, err)
		}
		bubble := batchBubble{
			mediator:  record.Ref(),
			name:      batch.Name,
			startedMS: batch.ChosenAt.UnixMilli(),
			begun:     landed || batchBegun(batch, entries),
		}
		if !landed {
			standing[record.ID] = bubble
		}
		for _, m := range batch.Members {
			drawn := bubble
			drawn.member = m.Name
			members[m.Workspace] = &drawn
		}
		return nil
	}
	for _, batch := range mode.Landed {
		if err := place(batch, true); err != nil {
			return nil, err
		}
	}
	for _, batch := range mode.Repairing {
		if err := place(batch, false); err != nil {
			return nil, err
		}
	}
	if mode.Batch != nil {
		if err := place(*mode.Batch, false); err != nil {
			return nil, err
		}
	}
	for _, entry := range entries {
		if lease, ok := o.leaseOf(entry.Workspace); ok {
			o.drawBubbleIn(ctx, repo, entry.Workspace, lease, members[entry.Workspace])
		}
	}
	return standing, nil
}

// batchBegun reports whether any merge of BATCH was started on, given the queue's
// stored ENTRIES.
func batchBegun(batch mergestate.QueueBatch, entries []mergestate.MergeQueueEntry) bool {
	return batch.Tested || batch.Repaired ||
		slices.ContainsFunc(batch.Members, func(m mergestate.BatchMember) bool { return m.MergeCommit != "" }) ||
		slices.ContainsFunc(entries, func(e mergestate.MergeQueueEntry) bool {
			return batch.Has(e.Workspace) && (e.State == mergestate.MergeAdmitted || e.State == mergestate.MergeRemediating)
		})
}

// drawBubbleIn has WS's merge under LEASE draw in BATCH from here on, nil for its own
// bubble, settling what still runs where it drew before.
//
// THE MOVE AND THE SETTLING ARE ONE STEP under the head book's lock, as a move of the
// bubble's hold is (moveHold), so no hold's redraw draws a tab it copied from the one
// bubble into the other. CTX's end is read under that lock and before the move, so a
// cut redraw writes no tab and the next one still finds the merge to move.
func (o *orchestrator) drawBubbleIn(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID, lease ids.LeaseID, batch *batchBubble) {
	// A MERGE THAT MOVED to another bubble stands in another record, which the
	// surfaces are told of once the heads are unlocked.
	moved := false
	defer func() {
		if moved {
			o.surface(ws)
		}
	}()
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	before := o.bubbleTabs.batchOf(lease)
	from, left := o.bubbleTabs.drawIn(ws, lease, batch)
	moved = (before == nil) != (batch == nil) || (before != nil && before.ws() != batch.ws())
	settled := 0
	for _, t := range left {
		tab := proto.Clone(t.tab).(*frontendv1.FeedMergeTab)
		if !settleRunningStates(tab.ProtoReflect(), o.nowMS(), movedBubbleSummary) {
			continue
		}
		settled++
		o.upsertTab(from, ws, lease, t.key, tab)
	}
	if len(left) > 0 {
		o.log(ctx, ws).Info(opBatchBubble, "the merge draws in another bubble from here on", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "repo": string(repo), "in_batch": batch != nil, "tabs_left": len(left), "tabs_settled": settled})
	}
}

// placeBubbleOf reads where WS's merge, taken back by a restart, draws. A read that
// fails is an ERROR, and the queue's next drawing reads it again.
func (o *orchestrator) placeBubbleOf(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err == nil && (mode.BatchOf(ws) != nil || mode.LandedBatchOf(ws) != nil) {
		var entries []mergestate.MergeQueueEntry
		if entries, err = o.deps.DB.MergeQueue(ctx, repo); err == nil {
			_, err = o.placeBubbles(ctx, repo, mode, entries)
		}
	}
	if err != nil {
		o.log(ctx, ws).Error(opBatchBubble, "could not read which bubble a merge taken back draws in; the queue's next drawing reads it again",
			dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo)}, err))
	}
}

// drawBatchHeads draws the live head of each STANDING batch's bubble. ENTRIES is the
// queue's stored line, which says what the batch lands on. One whose mediator this
// daemon does not serve is left to the daemon that does. It is part of a redraw, which
// draws no row once CTX ended (stopRedraws), and DID counts what it drew.
func (o *orchestrator) drawBatchHeads(ctx context.Context, mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry, standing map[ids.WorkspaceID]batchBubble, paused bool, did *redrawn) {
	for ws, bubble := range standing {
		if _, elsewhere := o.servedAway(ws); elsewhere {
			continue
		}
		at := slices.IndexFunc(entries, func(e mergestate.MergeQueueEntry) bool {
			batch := mode.BatchOf(e.Workspace)
			return batch != nil && batch.Mediator == ws
		})
		if at < 0 {
			continue
		}
		line := o.bubbleLabel(ctx, o.deps.DB, entries[at])
		line.source = bubble.name
		live := liveHead{stage: bubble.stage()}
		head := headArgs{lease: bubble.ledger(), line: line, startedMS: bubble.startedMS, result: live.onPaused(paused)}
		o.heads.mu.Lock()
		if ctx.Err() == nil {
			did.count(o.drawHead(ws, head, headQueue, o.deps.DB))
		}
		o.heads.mu.Unlock()
	}
}

// landBatchHead ends the batch's bubble on RESULT, the landing of R's merge, when R
// is the last merge of its batch, whose landing is the batch's.
func (r *run) landBatchHead(ctx context.Context, result landedHead) {
	bubble := r.o.bubbleTabs.batchOf(r.lease.ID)
	if bubble == nil {
		return
	}
	mode, err := r.o.deps.DB.QueueBatchingOf(context.WithoutCancel(ctx), r.repo)
	if err != nil {
		r.o.log(ctx, r.ws).Error(opBatchBubble, "could not read whether the merge was its batch's last; the batch's bubble ends once its mediator closes",
			dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo)}, err))
		return
	}
	batch := mode.LandedBatchOf(r.ws)
	if batch == nil || batch.Members[len(batch.Members)-1].Workspace != r.ws {
		return
	}
	line := r.label()
	line.source = bubble.name
	r.o.publishHead(bubble.ws(), bubble.ledger(), line, bubble.startedMS, result, headRun)
}

// batchStands reports whether LEDGER, drawn in FEED, is the bubble of a batch whose
// mediator is not closed yet.
func (o *orchestrator) batchStands(ctx context.Context, ledger ids.LeaseID, feed ids.WorkspaceID) (bool, error) {
	if ledger != batchLedger(feed) {
		return false, nil
	}
	_, stands, err := o.mediates(ctx, feed)
	return stands, err
}
