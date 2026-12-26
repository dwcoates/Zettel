package merge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"zettel/daemon/internal/standdown"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
)

// This file is the STEP ASIDE and the queue's REPAIRS OUT OF LINE (owner
// rulings, 2026-10-31, 2026-11-03, 2026-11-11 and 2026-12-25): a merge at the
// head of its queue whose WHOLE test suite finished with failures gives up the
// head at once and fixes them OUT OF LINE, so the next merge in line takes the
// head and runs while it does. At most ONE merge of a queue fixes tests out of
// line.
//
//   - THE TRIGGER is the end of the whole suite with a failure (the gate's
//     verdict, read once every unit ran, never its first failing unit). A
//     merge with nobody in line behind it has nobody to yield to, and repairs
//     in place, holding the head (stepsAside).
//   - A CONFLICT IS NO TRIGGER: only the head rebases, and it resolves its
//     conflicts holding the head. The conflict asides (mergestate.MergeAsideConflicts,
//     mergestate.MergeAsideWaitingConflicts) are those an earlier build recorded,
//     which are still repaired out of line and returned.
//   - THE SLOTS ARE THE STORE'S (mergestate.MergeSlot): the step aside's one write
//     (wsm.StepAsideMerge) takes the repair's slot when nobody holds it, or
//     a place awaiting it behind every merge that stepped aside for that
//     repair before, and answers which. A release -- a return to the line, a
//     drop -- grants the slot to the next merge awaiting it IN THE SAME
//     WRITE, and the grant is acted on here (armRepairs) by reading the
//     queue that write left: never a retry or a timer. The store refuses a
//     second holder outright (its one-holder index), and the arming refuses
//     one it would start, loudly (armRepairs).
//   - STEPPING ASIDE: the repairing brief and its turn are RECORDED, never
//     submitted by the run (handOff); the entry leaves the line BEFORE the
//     run leaves its chain (leaveLine), and the run is cut and taken back
//     (AdoptWorkspace) as a merge remediating once it let go, keeping its
//     lease and its progress record. The holder of a repair slot has its
//     brief delivered by the slot's wait (waitThenReturn, through
//     reattachTurn: a turn already delivered is followed, one never delivered
//     is submitted under its recorded id); a merge awaiting the slot has
//     nothing delivered until it is granted.
//   - RETURNING: once the repair ends, the merge goes back in line at the
//     FIRST WAITING PLACE -- ahead of every merge waiting, behind every merge
//     being worked on, which it never evicts (wsm.ReturnRemediatedMerge) --
//     as an ORDINARY WAITING MERGE that holds no lease on that place (owner
//     ruling, 2026-11-20): anything that passes a waiting merge passes it --
//     and its bubble's repairing tab is settled at once (drawBackInLine), so
//     no strip reads "fixing tests" or "resolving conflicts" for a merge
//     back in line. A merge that stepped aside from the head returns
//     waiting, gives up its merge lease and keeps its progress record; once
//     it heads the queue it is admitted under its ledger again and resumes
//     from that record (admitFront): it reads
//     the turn's end, rebases onto the target's tip and runs its whole suite
//     again, which is the one fixing attempt.
//   - A RESTART KEEPS ALL OF IT: the entry's state, aside and slot are
//     durable, and the boot's take-back of a remediating entry re-arms its
//     slot's wait when it holds the slot (recoverRemediating).

// AsideReason is why a merge stepped aside out of line: the step whose agent
// turn it repairs in.
type AsideReason int

const (
	// AsideForTests is a merge whose whole test suite finished with failures:
	// its fixing turn repairs them.
	AsideForTests AsideReason = iota + 1
	// AsideForConflicts is a merge whose rebase met conflicts: its session
	// resolves them.
	AsideForConflicts
)

// asideReasons is every AsideReason: the repairs a merge's own agent is
// given a turn for.
var asideReasons = []AsideReason{AsideForTests, AsideForConflicts}

// String names the reason in records.
func (why AsideReason) String() string {
	switch why {
	case AsideForTests:
		return "tests"
	case AsideForConflicts:
		return "conflicts"
	}
	panic(fmt.Sprintf("merge: AsideReason(%d) names no reason", int(why)))
}

// suspension is the suspension a merge stepping aside for WHY is cut with.
func (why AsideReason) suspension() suspension {
	switch why {
	case AsideForTests:
		return suspendAsideForTests
	case AsideForConflicts:
		return suspendAsideForConflicts
	}
	panic(fmt.Sprintf("merge: AsideReason(%d) names no reason", int(why)))
}

// aside is the reason as the store records it on the entry.
func (why AsideReason) aside() mergestate.MergeAside {
	switch why {
	case AsideForTests:
		return mergestate.MergeAsideTests
	case AsideForConflicts:
		return mergestate.MergeAsideConflicts
	}
	panic(fmt.Sprintf("merge: AsideReason(%d) names no reason", int(why)))
}

// origin is the origin of the repairing prompt the reason hands the session.
func (why AsideReason) origin() conversationv1.PromptOrigin {
	switch why {
	case AsideForTests:
		return fixOrigin
	case AsideForConflicts:
		return conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR
	}
	panic(fmt.Sprintf("merge: AsideReason(%d) names no reason", int(why)))
}

// step is the step whose record the repair waits at.
func (why AsideReason) step() string {
	switch why {
	case AsideForTests:
		return TabFixes
	case AsideForConflicts:
		return TabConflicts
	}
	panic(fmt.Sprintf("merge: AsideReason(%d) names no reason", int(why)))
}

// asideReasonFromStore answers the reason a remediating entry that stepped
// aside from the head records in the store, and an error for any other
// aside: a waiting merge's conflict has no record to resume from.
func asideReasonFromStore(aside mergestate.MergeAside) (AsideReason, error) {
	switch aside {
	case mergestate.MergeAsideTests:
		return AsideForTests, nil
	case mergestate.MergeAsideConflicts:
		return AsideForConflicts, nil
	}
	return 0, fmt.Errorf("merge: the aside %s is no step aside from the head", aside)
}

// asideReasonOf answers why the remediating merge DOC records stepped aside:
// the step whose turn its record waits on. A record at any other step is no
// merge remediating, and is answered as the defect it is.
func asideReasonOf(doc progressDoc) (AsideReason, error) {
	switch doc.Step {
	case TabFixes:
		return AsideForTests, nil
	case TabConflicts:
		return AsideForConflicts, nil
	}
	return 0, fmt.Errorf("merge: a remediating merge's record stands at the %q step, which waits on no repairing turn", doc.Step)
}

// errAsideForTests and errAsideForConflicts are the causes a merge that
// stepped aside is suspended with.
var (
	errAsideForTests     = errors.New("merge: the merge's tests failed; it stepped aside to fix them out of line")
	errAsideForConflicts = errors.New("merge: the merge's rebase conflicted; it stepped aside to resolve the conflicts out of line")
)

// The suspensions of a merge stepping aside, one per reason.
var (
	suspendAsideForTests = suspension{headExit: HeadExitNeededFixes, op: opRemediate, cause: errAsideForTests,
		moved:     logsite.Msg("the merge's tests failed; it stepped aside to fix them out of line, and the next merge takes its place"),
		by:        "its step aside to fix its failing tests",
		resumes:   "it returns to the line once its fixing turn ends, at the first waiting place, next after the merges being worked on",
		gateRerun: "it runs its whole suite again once it heads the queue again"}
	suspendAsideForConflicts = suspension{headExit: HeadExitNeededConflictResolution, op: opRemediate, cause: errAsideForConflicts,
		moved:     logsite.Msg("the merge's rebase conflicted; it stepped aside to resolve the conflicts out of line, and the next merge takes its place"),
		by:        "its step aside to resolve its rebase's conflicts",
		resumes:   "it returns to the line once its resolving turn ends, at the first waiting place, behind the merges being worked on and any merge back from fixing its tests that stands first in line then",
		gateRerun: "it rebases onto the target's tip and runs its whole suite once it heads the queue again"}
)

// opRemediate is the step aside's record operation.
const opRemediate = "daemon.merge.remediate"

// remediation is one merge remediating out of line in this daemon: its queue,
// its record (none for a waiting merge's conflict), and, once its slot's wait
// is armed, that wait's cancel. ARMED is set under o.mu by the one arming
// (armRepairs), so no slot's wait is ever armed twice.
type remediation struct {
	repo mergestate.RepoKey
	// doc is the record a merge that stepped aside from the head waits at;
	// waiting marks a waiting merge's conflict, which has none.
	doc     progressDoc
	waiting bool
	armed   bool
	cancel  context.CancelFunc
}

// handOff hands the repairing brief TEXT for WHY to R's session as TURN, and
// answers how that turn ended. RECORD writes the step's own facts into the
// record before anything is handed on, so a restart reattaches to TURN.
//
// A MERGE THAT STEPS ASIDE HANDS NOTHING ON (stepsAside): the brief is
// recorded with its turn, the merge steps aside for its repair slot
// (stepAside), and the slot's wait delivers the brief once the merge holds
// the slot. The run answers the step aside's cut, and is taken back as a
// merge remediating. A step aside that could not be made is recorded at
// ERROR, and the merge repairs where it stands.
//
// WHO REPAIRS IT is fixer's to say.
func (r *run) handOff(ctx context.Context, why AsideReason, turn ids.TurnID, text string, record func(*progressDoc)) (promptstate.TurnClose, error) {
	if r.o.stepsAside(ctx, r, why) {
		fixer, err := r.fixer(ctx, why)
		if err != nil {
			return promptstate.CloseFailed, err
		}
		brief, err := r.forBatch(ctx, fixer, text)
		if err != nil {
			return promptstate.CloseFailed, err
		}
		if err := r.checkpoint(ctx, why.step(), func(d *progressDoc) {
			record(d)
			d.Fixer, d.Brief = string(fixer), brief
		}); err != nil {
			return promptstate.CloseFailed, err
		}
		if stepped, cause := r.o.stepAside(ctx, r, why); stepped {
			return promptstate.CloseFailed, cause
		}
	}
	return r.handOffInPlace(ctx, why, turn, text, record)
}

// handOffInPlace is handOff for a merge that repairs where it stands: the
// record is written, and the brief submitted at once to the session that repairs it
// (fixer).
func (r *run) handOffInPlace(ctx context.Context, why AsideReason, turn ids.TurnID, text string, record func(*progressDoc)) (promptstate.TurnClose, error) {
	fixer, err := r.fixer(ctx, why)
	if err != nil {
		return promptstate.CloseFailed, err
	}
	if text, err = r.forBatch(ctx, fixer, text); err != nil {
		return promptstate.CloseFailed, err
	}
	if err := r.checkpoint(ctx, why.step(), func(d *progressDoc) {
		record(d)
		d.Fixer = string(fixer)
	}); err != nil {
		return promptstate.CloseFailed, err
	}
	fields := dlog.Context{"lease": string(r.lease.ID)}
	return r.o.followFixer(ctx, r.ws, fixer, fields, func(again bool) (promptstate.TurnClose, error) {
		if again {
			return r.o.reattachTurn(ctx, fixer, fields, turn, text, why.origin())
		}
		if err := r.o.ensureSession(ctx, fixer); err != nil {
			return promptstate.CloseFailed, fmt.Errorf("merge: starting a session for the %s repair: %w", why, err)
		}
		return r.o.submit(ctx, fixer, turn, text, why.origin())
	})
}

// stepsAside reports whether R steps aside for WHY: its tests failed, it heads
// its queue and another merge stands in line behind it. A read that fails is
// recorded at ERROR and answers false, so the merge repairs where it stands.
//
// A CONFLICT NEVER STEPS ASIDE (owner ruling, 2026-12-25): only one merge of
// a queue rebases at a time, and a conflict is a rebase standing, so the head
// keeps its place until its session resolved it.
//
// A MERGE OF A BATCH STEPS ASIDE FOR ANOTHER BATCH, never for its own: when a merge
// waits that its batch does not hold, or another batch is being fixed, which goes
// ahead of it.
func (o *orchestrator) stepsAside(ctx context.Context, r *run, why AsideReason) bool {
	if why == AsideForConflicts {
		return false
	}
	o.mu.Lock()
	head := o.running[r.repo] == r
	o.mu.Unlock()
	if !head {
		return false
	}
	entries, err := o.deps.DB.MergeQueue(ctx, r.repo)
	if err != nil {
		o.log(ctx, r.ws).Error(opRemediate, "could not read the queue to decide whether the merge steps aside; it repairs where it stands",
			dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo), "reason": why.String(), "error": err.Error()})
		return false
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		o.log(ctx, r.ws).Error(opRemediate, "could not read the queue's batch to decide whether the merge steps aside; it repairs where it stands",
			dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo), "reason": why.String(), "error": err.Error()})
		return false
	}
	if mode.Batch.Has(r.ws) {
		return len(mode.Repairing) > 0 || slices.ContainsFunc(admissible(inLine(entries)), func(entry mergestate.MergeQueueEntry) bool {
			return mode.BatchOf(entry.Workspace) == nil && mode.LandedBatchOf(entry.Workspace) == nil && !slices.Contains(mode.Ending, entry.Workspace)
		})
	}
	line := admissible(inLine(entries))
	at := slices.IndexFunc(line, func(entry mergestate.MergeQueueEntry) bool { return entry.Workspace == r.ws })
	for _, entry := range line[at+1:] {
		if entry.Workspace != r.ws {
			return true
		}
	}
	return false
}

// stepAside takes R out of its place for WHY's repair, its brief recorded: the
// entry leaves the line for the repair's slot or a place awaiting it
// (wsm.StepAsideMerge), and the run is marked suspending and cut right here,
// on its own goroutine, so it can never go on past the step aside. It answers
// true and the cause the run unwinds with once it stepped aside; false when
// the store write failed (recorded at ERROR), and the merge repairs where it
// stands. The take-back waits for the run to let go, so it alone runs on its
// own goroutine (takeBackSteppedAside).
//
// A MERGE'S BATCH STEPS ASIDE WITH IT, written BEFORE its entry leaves the line:
// a batch without its last merge would land untested otherwise.
func (o *orchestrator) stepAside(ctx context.Context, r *run, why AsideReason) (bool, error) {
	settle := context.WithoutCancel(ctx)
	log := o.log(settle, r.ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "repo": string(r.repo), "reason": why.String()}
	var slot mergestate.MergeSlot
	// THE ENTRY LEAVES THE LINE BEFORE THE RUN LEAVES ITS CHAIN (leaveLine),
	// under the line lock: a decision that read the line with the merge still
	// in it never meets a chain the merge already left.
	err := o.leaveLine(r, func() error {
		// A RUN ITS COLD GATE CLAIMED DOES NOT STEP ASIDE (coldGateRaised,
		// under this same lock): it goes back in line at its own place, which
		// only an entry still admitted can.
		if r.abandonedFor().Requeues() {
			return errMergeStopping
		}
		if err := o.batchAside(settle, r.repo, r.ws); err != nil {
			return err
		}
		var err error
		if slot, err = o.deps.DB.StepAsideMerge(settle, r.repo, r.ws, why.aside()); err != nil {
			return errors.Join(err, o.batchBack(settle, r.repo, r.ws))
		}
		return nil
	})
	if errors.Is(err, errMergeStopping) {
		log.Info(opRemediate, "the merge does not step aside: its workspace parked at its cold gate or was disabled, which puts the merge back at its place in line", fields)
		return true, errMergeStopping
	}
	if err != nil {
		log.Error(opRemediate, "could not take the merge out of line to step aside; it repairs where it stands", withField(fields, "error", err.Error()))
		return false, nil
	}
	fields["slot"] = slot.String()
	o.mu.Lock()
	// A RUN ANOTHER END TOOK FIRST -- a dequeue's abandonment, or a pause, a
	// transfer or the daemon's exit suspending it -- is that end's: its entry
	// stands remediating, which that end's drop or take-back reads
	// (recoverRemediating).
	if r.suspending || r.abandonedBy != "" {
		o.mu.Unlock()
		log.Info(opRemediate, "the merge stepped aside as another end took its run; that end settles the merge remediating", fields)
		return true, errMergeStopping
	}
	aside := why.suspension()
	o.takenAway[r.ws] = aside
	r.suspendLocked(aside)
	o.mu.Unlock()
	fields["lease"] = string(r.lease.ID)
	if slot.Awaiting() {
		log.Info(opRemediate, "the merge stepped aside; another merge holds its repair slot, so it waits out of line for it, in order", fields)
	} else {
		log.Info(opRemediate, "the merge stepped aside and holds its repair slot; its brief is delivered now", fields)
	}
	o.cutSuspended(o.deps.Log.Global(), r, aside, fields)
	o.live.Add(1)
	inflight.Go(func() {
		defer o.live.Done()
		o.takeBackSteppedAside(r, aside, fields)
	})
	return true, aside.cause
}

// takeBackSteppedAside waits for R, cut by its step aside ASIDE, to let go,
// and takes it back as a merge remediating (AdoptWorkspace,
// recoverRemediating). A take-back that fails is recorded at ERROR.
func (o *orchestrator) takeBackSteppedAside(r *run, aside suspension, fields dlog.Context) {
	if o.onStepAside != nil {
		o.onStepAside(r.ws)
	}
	ctx := context.Background()
	log := o.log(ctx, r.ws)
	if err := o.awaitLetGo(ctx, o.deps.Log.Global(), opRemediate, r, fields); err != nil {
		log.Error(opRemediate, "the merge that stepped aside did not let go", withField(fields, "error", err.Error()))
		var late *lateLetGoError
		if errors.As(err, &late) {
			o.takeBackOnceLetGo(late.run, aside)
		}
		return
	}
	took, err := o.takeBackOwn(ctx, r.ws, aside)
	if err != nil {
		log.Error(opRemediate, "could not take back the merge that stepped aside to remediate", withField(fields, "error", err.Error()))
		return
	}
	if !took {
		return
	}
	log.With(fields).Info(opRemediate, "took back the merge that stepped aside as remediating out of line; {resumes}", dlog.Context{"resumes": aside.resumes})
	o.kick(r.repo)
}

// registerRemediation records WS as remediating out of line in REPO, its
// slot's wait not yet armed (armRepairs arms it once the store says it holds
// the slot). A registration already standing is replaced, its wait withdrawn.
func (o *orchestrator) registerRemediation(ws ids.WorkspaceID, rem *remediation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.forgetRemediationLocked(ws)
	o.remediating[ws] = rem
}

// armRepairs acts on REPO's repair slots as the store last stamped them: each
// merge remediating here that holds a slot and has no wait armed has its
// slot's work started -- the wait that delivers its brief and returns it to
// the line (waitThenReturn), or, for a waiting merge's conflict, its
// resolving rebase (startResolving). It is called after every write that can
// grant a slot, so a release is acted on as it is made.
//
// A SECOND HOLDER OF AN EXCLUSIVE SLOT IS A DEFECT, never a second wait: the
// store refuses one (wsm's one-holder index), and an arming that finds a wait
// already armed for another merge of fixing tests records it at ERROR and
// fails hard. Every merge resolving conflicts is armed at once (owner ruling,
// 2026-11-14).
func (o *orchestrator) armRepairs(ctx context.Context, repo mergestate.RepoKey) {
	const op = opRemediate
	// THE DAEMON'S EXIT STARTS NO REPAIR: the boot's take-back arms the slot
	// again (recoverRemediating), and the store is not read once it closes.
	if !o.enterAdmission() {
		return
	}
	defer o.leaveAdmission()
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		o.deps.Log.Global().Error(op, "could not read the queue to act on its repair slots; a slot released now is acted on at the queue's next write",
			dlog.Context{"repo": string(repo), "error": err.Error()})
		return
	}
	type start struct {
		ws  ids.WorkspaceID
		rem *remediation
		ctx context.Context
	}
	var starts []start
	o.mu.Lock()
	for _, entry := range entries {
		if entry.Slot != mergestate.MergeSlotFixingTests && entry.Slot != mergestate.MergeSlotResolvingConflicts {
			continue
		}
		// A DISABLED WORKSPACE REPAIRS NOTHING: its merge stays out of line, and
		// the repair starts once it is enabled (workspaceEnabled).
		if entry.Disabled {
			continue
		}
		rem, ok := o.remediating[entry.Workspace]
		if !ok || rem.repo != repo || rem.armed {
			continue
		}
		for other, standing := range o.remediating {
			if !entry.Slot.Exclusive() {
				break
			}
			if other == entry.Workspace || standing.repo != repo || !standing.armed {
				continue
			}
			if slot, found := slotOf(entries, other); !found || slot == entry.Slot {
				o.mu.Unlock()
				o.deps.Log.Global().Error(op, "a repair slot would have a second merge at work: the merge still armed for it no longer holds it", dlog.Context{
					"repo": string(repo), "slot": entry.Slot.String(), "holder": string(entry.Workspace), "armed": string(other)})
				panic(fmt.Sprintf("merge: the %s slot of %s would hold %s while %s still works in it", entry.Slot, repo, entry.Workspace, other))
			}
		}
		rctx, cancel := context.WithCancel(context.Background())
		rem.armed, rem.cancel = true, cancel
		starts = append(starts, start{ws: entry.Workspace, rem: rem, ctx: rctx})
	}
	o.mu.Unlock()
	for _, st := range starts {
		o.deps.Log.Global().Info(op, "the merge holds its repair slot; its repair starts", dlog.Context{
			"repo": string(repo), dlog.KeyWorkspaceID: string(st.ws), "waiting_conflict": st.rem.waiting})
		if !o.async {
			continue
		}
		o.live.Add(1)
		st := st
		inflight.Standing(func() {
			defer o.live.Done()
			if st.rem.waiting {
				o.resolveWaiting(st.ctx, repo, st.ws)
				return
			}
			o.waitThenReturn(st.ctx, st.ws, repo, st.rem.doc)
		})
	}
}

// slotOf answers the slot WS's entry holds among ENTRIES.
func slotOf(entries []mergestate.MergeQueueEntry, ws ids.WorkspaceID) (mergestate.MergeSlot, bool) {
	for _, entry := range entries {
		if entry.Workspace == ws {
			return entry.Slot, true
		}
	}
	return mergestate.MergeSlotNone, false
}

// waitThenReturn delivers the brief DOC records to WS's session when it never
// reached it, follows its repairing turn to its end (reattachTurn), and
// returns the merge to REPO's line. A wait it cannot keep -- the turn cannot be
// read, delivered or followed -- is recorded at ERROR and the merge returns to
// the line at once, giving its slot to the next merge awaiting it: its run
// reads the turn's end, or delivers its brief again, when it heads the queue
// (resumeFix, resumeConflict).
func (o *orchestrator) waitThenReturn(ctx context.Context, ws ids.WorkspaceID, repo mergestate.RepoKey, doc progressDoc) {
	log := o.log(ctx, ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo), "turn": doc.Turn, "step": doc.Step}
	why, err := asideReasonOf(doc)
	if err != nil {
		log.Error(opRemediate, "a merge holding a repair slot has a record that waits on no repairing turn; it returns to the line", withField(fields, "error", err.Error()))
	} else {
		log.Info(opRemediate, "the merge remediates out of line; it returns to the line once its repairing turn ends", fields)
		fixer := doc.fixerFor(ws)
		fields["fixer"] = string(fixer)
		closed, err := o.followFixer(ctx, ws, fixer, fields, func(bool) (promptstate.TurnClose, error) {
			return o.reattachTurn(ctx, fixer, fields, ids.TurnID(doc.Turn), doc.Brief, why.origin())
		})
		switch {
		case standdown.CutShort(ctx, err):
			log.Info(opRemediate, "the wait on the repairing turn was withdrawn", fields)
			return
		case err != nil && o.mergeDisabled(ctx, fixer):
			log.Info(opRemediate, "the workspace was disabled under its repairing turn; the merge returns to the line, skipped until it is enabled", withField(fields, "cause", err.Error()))
		case err != nil:
			log.Error(opRemediate, "could not deliver or follow the repairing turn; the merge returns to the line and takes its turn up again when it heads the queue",
				withField(fields, "error", err.Error()))
		default:
			fields["close"] = closed.String()
			// WHO REPAIRS A BATCH keeps its own model throughout (handOff).
			if why == AsideForTests && fixer == ws {
				o.backToEnqueueModel(context.WithoutCancel(ctx), ws)
			}
		}
	}
	if err := o.returnRemediated(context.WithoutCancel(ctx), ws, repo); err != nil {
		log.Error(opRemediate, "could not return the remediated merge to the line; it stays out of line, holding its slot, until the next boot", withField(fields, "error", err.Error()))
	}
}

// returnRemediated puts the remediating merge WS back in REPO's line as an
// ordinary waiting merge at the first waiting place, next after the merges
// being worked on, holding no lease on that place (wsm.ReturnRemediatedMerge,
// owner ruling 2026-11-20), releasing its repair slot to the next merge
// awaiting it, whose repair starts at once (armRepairs). A merge that stepped
// aside from the head gives its merge lease up in the same write and keeps its
// progress record: it is admitted again under its ledger once it heads the
// queue, and resumes from the record there (admitFront). Its bubble is drawn
// back in line (drawBackInLine).
//
// THE RETURN IS ORDERED WITH EVERY TAKING-UP OF A MERGE (lineLock). Read
// between the pump's look at its front and that front's admission, the return
// stood ahead of a merge the pump was already starting as the head, and the
// chain then stood behind an entry it held no run for (2026-10-31).
//
// A MERGE BACK FROM RESOLVING ITS OWN REBASE'S CONFLICTS carries that rebase
// on its entry as its conflict turn recorded it (promptConflict), and the
// return leaves it standing, so whichever run takes it up next continues the
// rebase rather than aborting it as a cut run's leftover
// (settleStandingRebase).
func (o *orchestrator) returnRemediated(ctx context.Context, ws ids.WorkspaceID, repo mergestate.RepoKey) error {
	merged, err := o.returnedLease(ctx, repo, ws)
	if err != nil {
		return err
	}
	o.mu.Lock()
	rem := o.remediating[ws]
	o.mu.Unlock()
	var placed mergestate.MergeReturn
	if err := o.lineWrite(repo, func() error {
		var err error
		placed, err = o.deps.DB.ReturnRemediatedMerge(ctx, repo, ws, merged, o.workedOn(repo))
		return err
	}); err != nil {
		return err
	}
	if placed.Lease != "" {
		o.deps.Queue.OnLeaseChanged(ws)
	}
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo), "position": placed.Position, "behind": string(placed.Behind),
		"lease_released": string(placed.Lease)}
	o.log(ctx, ws).Info(opRemediate, "the merge's repair ended; it is back in line at the first waiting place, next after the merges being worked on, with no hold on that place, and its repair slot passes on", fields)
	if rem != nil && !rem.waiting {
		o.drawBackInLine(ctx, ws, repo, rem.doc)
	}
	// IT STANDS OUT OF LINE FOR A REDRAW until its bubble is back in line, and
	// counts as moved from there: a redraw that read the queue meanwhile knew
	// it as an ordinary waiting merge, whose queue tab it would draw live.
	o.mu.Lock()
	delete(o.remediating, ws)
	o.noteMoveLocked(ws)
	o.mu.Unlock()
	o.armRepairs(ctx, repo)
	o.redrawQueue(ctx, repo)
	o.kick(repo)
	return nil
}

// returnedLease is the merge lease WS's return to REPO's line gives up, as
// the repair its entry stepped aside for says. A merge that stepped aside
// from the head gives up the merge lease it holds; one that stepped aside
// from its waiting place for the resolving-conflicts slot holds none of its
// own, and gives up none even when its workspace is held by a merge lease
// meanwhile, because that lease is another run's (2026-11-25: a resolving
// slot holder whose workspace another run held returned with that run's
// lease, the store refused the write, and the merge stayed out of line
// holding its slot until the next boot). The store still judges the lease
// passed against the entry's aside, refusing a return the two disagree on.
func (o *orchestrator) returnedLease(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) (ids.LeaseID, error) {
	entry, err := o.entryOf(ctx, repo, ws)
	if err != nil {
		return "", fmt.Errorf("merge: read the entry of the remediated merge of %s: %w", ws, err)
	}
	if entry.Aside == mergestate.MergeAsideWaitingConflicts {
		return "", nil
	}
	lease, held, err := o.deps.DB.Lease(ctx, ws)
	if err != nil {
		return "", fmt.Errorf("merge: read the lease of the remediated merge of %s: %w", ws, err)
	}
	if held && lease.Holder == sessionstate.HolderMerge {
		return lease.ID, nil
	}
	return "", nil
}

// drawBackInLine settles the repairing tab of WS's bubble -- "fixing tests" or
// "resolving conflicts" -- now that its repair ended and the merge is back in
// line, and records the merge as back in line on its record (Brief cleared,
// BackInLine set), so a restart or a handover draws it waiting too
// (recoverResumable) and nothing draws the repair live again until the merge
// heads the queue and its run takes the repair's end up (2026-11-11: a merge
// back in line kept a live "fixing tests" tab ticking, because nothing but its
// absent run drew its bubble). A record that cannot be written is recorded at
// ERROR; the tab is settled either way.
func (o *orchestrator) drawBackInLine(ctx context.Context, ws ids.WorkspaceID, repo mergestate.RepoKey, doc progressDoc) {
	log := o.log(ctx, ws)
	o.mu.Lock()
	ledger, known := o.ledgerOf[ws]
	o.mu.Unlock()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "repo": string(repo), "step": doc.Step}
	why, err := asideReasonOf(doc)
	if err != nil || !known {
		if err == nil {
			err = errors.New("the merge has no bubble identity in this daemon")
		}
		log.Error(opRemediate, "could not draw the merge back in line: its record or its bubble cannot be read", withField(fields, "error", err.Error()))
		return
	}
	v := o.buildRun(context.Background(), func(error) {}, repo, ws, doc.QueuedMS)
	v.lease = sessionstate.Lease{ID: ledger, Workspace: ws}
	v.startedMS = doc.StartedMS
	v.restoreFrom(doc)
	now := o.nowMS()
	round := v.activeRound()
	switch why {
	case AsideForTests:
		v.fixing.Span.settle(now, "")
		v.publishTesting(false)
		v.publishFixingTests(false)
		v.publishFixing(v.testsRound(), round.settled(now, ""), doc.FixAttempt)
	case AsideForConflicts:
		if len(v.rebasing.Commits) > 0 {
			i := min(doc.Replayed, len(v.rebasing.Commits)-1)
			if c := v.rebasing.Commits[i].Conflict; c != nil {
				c.Span.settle(now, "")
			}
			v.conflicts.Span.settle(now, "")
			v.publishConflicts(false)
			v.publishResolution(i, false)
		}
	}
	fields["tab"], fields["round"] = round.kind, round.n
	if err := v.checkpoint(ctx, doc.Step, func(d *progressDoc) {
		d.BackInLine = true
		d.Facts.Step = string(mergefacts.StepEnqueued)
	}); err != nil {
		log.Error(opRemediate, "could not record the merge as back in line; a restart before it heads the queue draws its repair live again", withField(fields, "error", err.Error()))
	}
	o.mu.Lock()
	if standing, resuming := o.resumes[ws]; resuming {
		standing.BackInLine = true
		standing.Brief = ""
		standing.Facts.Step = string(mergefacts.StepEnqueued)
		standing.Fixing, standing.Conflicts, standing.Rebasing = v.fixing.clone(), v.conflicts.clone(), v.rebasing.clone()
		o.resumes[ws] = standing
	}
	o.mu.Unlock()
	log.Info(opRemediate, "the merge is back in line: its repairing tab is settled and its strip reads waiting until it heads the queue", fields)
}

// lineLock answers REPO's line lock (orchestrator.lines).
func (o *orchestrator) lineLock(repo mergestate.RepoKey) *sync.Mutex {
	return o.lines.For(repo)
}

// lineWrite makes WRITE, a store write that moves an entry of REPO's line
// ahead of, behind or out of the chain's members, under the line lock: a
// decision that read the line (admitFront, extendOnce) never meets a line
// that moved under it.
func (o *orchestrator) lineWrite(repo mergestate.RepoKey, write func() error) error {
	line := o.lineLock(repo)
	if o.onLineWait != nil {
		o.onLineWait(repo)
	}
	line.Lock()
	defer line.Unlock()
	return write()
}

// leaveLine takes R's entry out of its line through WRITE (a removal, a step
// aside), under the line lock and with R marked as having left it first
// (run.leftLine), so every read of the line agrees with the chain: one before
// the write meets R in its chain, unmarked, and one after it meets R marked
// or already gone. Every run leaves its line this way BEFORE it leaves its
// chain (releaseSlot). A write that fails leaves the entry standing, and the
// mark is taken back.
func (o *orchestrator) leaveLine(r *run, write func() error) error {
	return o.lineWrite(r.repo, func() error {
		o.mu.Lock()
		r.leftLine = true
		o.mu.Unlock()
		err := write()
		if err != nil {
			o.mu.Lock()
			r.leftLine = false
			o.mu.Unlock()
		}
		return err
	})
}

// workedOn answers the merges of REPO this orchestrator has taken up: its
// running head and every member of its chain.
func (o *orchestrator) workedOn(repo mergestate.RepoKey) []ids.WorkspaceID {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []ids.WorkspaceID
	if head := o.running[repo]; head != nil {
		out = append(out, head.ws)
	}
	for _, member := range o.chains[repo] {
		if !slices.Contains(out, member.ws) {
			out = append(out, member.ws)
		}
	}
	return out
}

// isRemediating reports whether WS's merge remediates out of line. The caller
// holds o.mu.
func (o *orchestrator) isRemediatingLocked(ws ids.WorkspaceID) bool {
	_, ok := o.remediating[ws]
	return ok
}

// forgetRemediation withdraws WS's wait on its repairing turn, when one stands.
// A registration not yet armed (armRepairs) has no wait to withdraw: armed is
// set with cancel, and only an armed one is cancelled (2026-11-13: forgetting
// an unarmed registration called its nil cancel and crashed both daemons of a
// handover). The caller holds o.mu.
func (o *orchestrator) forgetRemediationLocked(ws ids.WorkspaceID) {
	if standing, ok := o.remediating[ws]; ok {
		if standing.armed {
			standing.cancel()
		}
		delete(o.remediating, ws)
	}
}

// fixOrigin is the origin of a fixing attempt's prompt.
const fixOrigin = conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR
