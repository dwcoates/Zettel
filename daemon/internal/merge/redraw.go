package merge

import (
	"context"
	"fmt"
	"maps"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/state/mergestate"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

// This file is WHEN a repository's merge queue is redrawn, and what keeps a
// redraw from drawing over anything newer than what it read. What a redraw
// draws is republishQueue's.
//
// A REDRAW IS NOBODY'S STEP. It draws every merge in line, so on the path of
// the merge that asked for it, its cost grew with the line and its failure
// ended that merge. It runs on its own goroutine instead, one per repository
// at a time, and every request that arrives while one runs folds into ONE more
// run after it (coalescer), which reads the queue afresh. A caller that needs
// a drawing to have happened waits on the channel redrawQueue answers.
//
// A REDRAW DRAWS WHAT IT READ, so while it runs, a merge can move on: its run
// draws its own head, its facts change, it leaves the queue. Every row a
// redraw draws is therefore judged first (lineSight.judgeLocked), under the
// lock its other writers draw under, against what stood BEFORE the queue was
// read. A row somebody else moved since is not drawn, and the redraw runs once
// more; a merge that is leaving, or whose bubble ended, is never drawn again.

// opRedraw is the operation a queue's redraw records under.
const opRedraw = "daemon.merge.redraw"

// redrawQueue asks for REPO's queue to be redrawn, and answers a channel
// closed once a redraw that started after this call has ended, and with it
// every further one it asked for. A CLOSED CHANNEL THEREFORE SAYS THAT THE
// LINE IS DRAWN, OR THAT ITS REDRAW FAILED: the failure is its own record,
// never the caller's, because no merge may fail for a drawing, so a caller
// that waited goes on either way. A daemon that runs nothing in
// the background (a test's) redraws before it answers.
func (o *orchestrator) redrawQueue(ctx context.Context, repo mergestate.RepoKey) <-chan struct{} {
	if !o.async {
		for o.redraw(ctx, repo) {
		}
		return alreadyDone()
	}
	drawn, taken := o.redraws.request(repo, o.goCounted, func(ctx context.Context) bool { return o.redraw(ctx, repo) })
	if !taken {
		o.deps.Log.Global().Info(opRedraw, "the daemon is exiting; the merge queue is not redrawn, and the next daemon draws it", dlog.Context{"repo": string(repo)})
		return alreadyDone()
	}
	return drawn
}

// alreadyDone is a channel nothing has to be waited for on.
func alreadyDone() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

// goCounted runs WORK, which ends, on a goroutine of the orchestrator's own
// accounting (live), counted as work in flight.
func (o *orchestrator) goCounted(work func()) {
	o.live.Add(1)
	inflight.Go(func() {
		defer o.live.Done()
		work()
	})
}

// redrawn is what one redraw did: the rows it wrote, the rows it left because
// the record holds them exactly as they would be drawn, and whether a merge
// moved on under it, which another redraw draws.
type redrawn struct {
	drawn, skipped int
	stale          bool
}

// count adds one drawn row, WRITTEN or left as it stood.
func (d *redrawn) count(written bool) {
	if written {
		d.drawn++
	} else {
		d.skipped++
	}
}

// redraw redraws REPO's queue once and answers whether it must be redrawn
// again. It is the ONE record of a redraw that failed: at ERROR with its
// cause, or at INFO when its context ended under it (the daemon's exit). A
// failed redraw is not run again by itself; the next change of the queue
// draws it.
func (o *orchestrator) redraw(ctx context.Context, repo mergestate.RepoKey) bool {
	began := o.deps.Now()
	did, err := o.republishQueue(ctx, repo)
	if err != nil {
		recordFailed(o.deps.Log.Global(), opRedraw,
			logsite.Msg("could not redraw the merge queue; its bubbles stand as they were last drawn"),
			logsite.Msg("the merge queue's redraw was cut short, its context ending first; its bubbles stand as they were last drawn"),
			dlog.Context{"repo": string(repo), "drawn": did.drawn, "skipped": did.skipped}, err)
	}
	if ctx.Err() != nil {
		return false
	}
	o.deps.Meter.ObserveQueueRedraw(o.repositoryName(ctx, repo), o.deps.Now().Sub(began), did.drawn, did.skipped)
	return err == nil && did.stale
}

// stopRedraws stops the redraws for the daemon's exit: none is taken after it.
//
// IT CUTS THE REDRAWS RUNNING AND DROPS THOSE OWED. A redraw's length grows with
// its queue, so no bound of the exit's could wait one out (2026-12-25: a redraw
// of some ninety merges outlived the drain's two seconds), and nothing is lost:
// the next daemon draws the whole queue from the same store. A cut redraw is
// waited for within the drain's one bound (EXPIRED), because it reads the state
// client, unless the drain already gave up (GOESON is false), which was
// recorded; one that outlives the bound is recorded at ERROR.
func (o *orchestrator) stopRedraws(ctx context.Context, log dlog.Logger, op string, expired clock.Timer, bound time.Duration, goesOn bool) {
	running := o.redraws.refuse()
	if len(running) == 0 {
		return
	}
	o.redraws.cut()
	log.Debug(op, "the merge drain cut the redraws of the merge queues under way", dlog.Context{"queues": len(running), "waits": goesOn, "bound": bound.String()})
	for _, idle := range running {
		if !goesOn {
			break
		}
		goesOn = drainStep(ctx, log, op, expired.C, idle,
			logsite.Msg("the redraw of a merge queue outlived the drain's bound; the state client closes under it"),
			logsite.Msg("the drain was cancelled while a merge queue was being redrawn; the state client closes under it"),
			dlog.Context{"bound": bound.String()})
	}
	// A ROW BEING DRAWN IS FINISHED: every row a redraw draws, and every tab it
	// draws under a hold that moved (moveHold) or settles in the bubble a merge
	// leaves (drawBubbleIn), is drawn under this lock, which reads the cut
	// first, so once it is taken here no redraw writes another. The wait is for
	// one bubble's rows, whose write the state client's close would wait for too.
	o.heads.mu.Lock()
	o.heads.mu.Unlock() //nolint:staticcheck // taken only to wait the row out
}

// sighting is one merge's bubble as a redraw found it before it read the
// queue: its ledger, how often anybody but a redraw had drawn it, and the run
// working on it (nil for none).
type sighting struct {
	ledger ids.LeaseID
	moves  uint64
	run    *run
}

// lineSight is every bubble this daemon keys, by workspace.
type lineSight map[ids.WorkspaceID]sighting

// sightLine takes the sight a redraw judges its rows by, before the queue is
// read. What it finds kept of a bubble no merge is keyed by any more goes.
func (o *orchestrator) sightLine() lineSight {
	o.mu.Lock()
	defer o.mu.Unlock()
	keyed := make(map[ids.LeaseID]bool, len(o.ledgerOf))
	sight := make(lineSight, len(o.ledgerOf))
	for ws, ledger := range o.ledgerOf {
		keyed[ledger] = true
		sight[ws] = sighting{ledger: ledger, moves: o.drawMoves[ledger], run: o.runsByWorkspace[ws]}
	}
	maps.DeleteFunc(o.drawMoves, func(ledger ids.LeaseID, _ uint64) bool { return !keyed[ledger] })
	maps.DeleteFunc(o.leaving, func(ledger ids.LeaseID, _ bool) bool { return !keyed[ledger] })
	return sight
}

// noteMoveLocked says that WS's bubble or its facts were drawn by anybody but
// a redraw. A workspace with no bubble here is kept nothing of. The caller
// holds o.mu.
func (o *orchestrator) noteMoveLocked(ws ids.WorkspaceID) {
	if ledger, keyed := o.ledgerOf[ws]; keyed {
		o.drawMoves[ledger]++
	}
}

// rowVerdict is whether a redraw may still draw a merge from what it read.
type rowVerdict int

const (
	// rowStands: nobody drew the merge since the redraw took its sight.
	rowStands rowVerdict = iota + 1
	// rowMoved: somebody did, so another redraw draws it.
	rowMoved
	// rowGone: the merge left its queue, stands out of its line, or was handed
	// to another daemon; what brings it back asks for a redraw of its own.
	rowGone
)

// judgeLocked judges WS against SIGHT. The caller holds o.mu.
func (o *orchestrator) judgeLocked(sight lineSight, ws ids.WorkspaceID) rowVerdict {
	seen, wasKeyed := sight[ws]
	ledger, keyed := o.ledgerOf[ws]
	if !keyed && o.isTakenAwayLocked(ws) {
		return rowGone
	}
	if keyed != wasKeyed || ledger != seen.ledger {
		return rowMoved
	}
	if _, aside := o.remediating[ws]; aside || o.leaving[ledger] {
		return rowGone
	}
	if keyed && (o.drawMoves[ledger] != seen.moves || o.runsByWorkspace[ws] != seen.run) {
		return rowMoved
	}
	return rowStands
}

// drawInLine runs DRAW, a redraw's drawing of one row of WS's bubble, unless
// the merge moved on since SIGHT. The judgement and the drawing are one step
// under the head book's lock, which a run's head, the end of a bubble
// (endBubblesOffQueue), a leaving merge's last queue tab
// (settleLeavingQueueTab) and a handover's forgetting (forgetMoved) all take,
// so none of them falls between the two.
func (o *orchestrator) drawInLine(ctx context.Context, sight lineSight, ws ids.WorkspaceID, did *redrawn, draw func() (written bool)) {
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	o.mu.Lock()
	verdict := o.judgeLocked(sight, ws)
	o.mu.Unlock()
	if o.heads.resolved[sight[ws].ledger] {
		verdict = rowGone
	}
	switch verdict {
	case rowStands:
		did.count(draw())
	case rowMoved:
		did.stale = true
	case rowGone:
	default:
		panic(fmt.Sprintf("merge: row verdict %d is no verdict", int(verdict)))
	}
}

// standInLine publishes FACTS, WS's standing in REPO's line as a redraw read
// it, unless the merge moved on since SIGHT or stands exactly so already.
func (o *orchestrator) standInLine(sight lineSight, repo mergestate.RepoKey, ws ids.WorkspaceID, facts MergeFacts, did *redrawn) {
	verdict := rowStands
	o.install(repo, ws, func(standing MergeFacts, stands bool) (MergeFacts, bool) {
		verdict = o.judgeLocked(sight, ws)
		facts.Held = o.heldLocked(ws, facts)
		return facts, verdict == rowStands && !(stands && sameFacts(standing, facts))
	}, false)
	if verdict == rowMoved {
		did.stale = true
	}
}

// sameFacts reports whether A and B draw the same.
func sameFacts(a, b MergeFacts) bool {
	if !proto.Equal(a.Line, b.Line) || !a.LineAt.Equal(b.LineAt) || !a.QueuedAt.Equal(b.QueuedAt) {
		return false
	}
	a.Line, a.LineAt, a.QueuedAt = b.Line, b.LineAt, b.QueuedAt
	return a == b
}

// awaitDrawn waits for a redraw to end (redrawQueue), or for CTX.
func awaitDrawn(ctx context.Context, drawn <-chan struct{}) error {
	select {
	case <-drawn:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("merge: the wait for the merge queue to be drawn ended: %w", context.Cause(ctx))
	}
}
