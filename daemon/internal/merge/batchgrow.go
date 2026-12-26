package merge

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
)

// A WAITING BATCH GROWS BEFORE ANOTHER IS MADE (owner rulings, 2026-12-26): the
// merges waiting in line go into a batch that waits, and only with none to take them
// is a new one made. At most maxBatches stand, in whatever state.
//
// WHERE A BATCH STANDS HAS ONE DEFINITION, batchView.stageOf. The status, the sidebar
// and these rules all read it, so a batch drawn as waiting is one that may grow.

const (
	// maxBatches is how many batches stand at most, the one at the head and those
	// fixing their tests included.
	maxBatches = 3
	// maxBatchMerges is how many merges a batch holds at most.
	maxBatchMerges = 8
)

// batchHold is what keeps a queue's batches from going on.
type batchHold struct {
	// deploy is whether the last deploy holds the queue's landings, and stopped
	// whether nothing of any batch may run but a repair: the queue is paused, a
	// handover holds it, or a fix of its last deploy is under way.
	deploy, stopped bool
}

// batchHoldOf reads what holds REPO's batches.
func (o *orchestrator) batchHoldOf(ctx context.Context, repo mergestate.RepoKey) (batchHold, error) {
	paused, err := o.deps.DB.MergeQueuePaused(ctx, repo)
	if err != nil {
		return batchHold{}, err
	}
	hold, err := o.deployHoldOf(ctx, repo)
	if err != nil {
		return batchHold{}, err
	}
	return o.batchHoldUnder(paused, hold), nil
}

// batchHoldUnder answers what holds the batches of a queue that is PAUSED or not and
// whose last deploy holds it as HOLD says.
func (o *orchestrator) batchHoldUnder(paused bool, hold deployHold) batchHold {
	stopped := paused || !o.deps.Standing.ServesQueue()
	if !stopped && hold.holdsQueue() {
		stopped = !hold.letsPrepare(o.startedAt)
	}
	return batchHold{deploy: hold.holdsQueue(), stopped: stopped}
}

// batchView is a queue at one instant, as every rule about its batches judges it. It
// holds no batch itself, so a mode read later is judged by it too.
type batchView struct {
	hold    batchHold
	entries []mergestate.MergeQueueEntry
	// steps is the step of each merge that runs here, and resuming the merges that
	// wait here to resume from their record.
	steps    map[ids.WorkspaceID]mergefacts.MergeStep
	resuming map[ids.WorkspaceID]bool
}

// batchViewOf reads REPO's queue, whose stored entries are ENTRIES, as its batches are
// judged.
func (o *orchestrator) batchViewOf(ctx context.Context, repo mergestate.RepoKey, entries []mergestate.MergeQueueEntry) (batchView, error) {
	hold, err := o.batchHoldOf(ctx, repo)
	if err != nil {
		return batchView{}, err
	}
	return o.batchViewUnder(hold, entries), nil
}

// batchViewUnder answers the queue whose stored entries are ENTRIES and whose batches
// HOLD holds, as they are judged.
func (o *orchestrator) batchViewUnder(hold batchHold, entries []mergestate.MergeQueueEntry) batchView {
	out := batchView{hold: hold, entries: entries, steps: map[ids.WorkspaceID]mergefacts.MergeStep{}, resuming: map[ids.WorkspaceID]bool{}}
	for _, e := range entries {
		if r, running := o.runFor(e.Workspace); running {
			out.steps[e.Workspace] = r.currentStep()
		}
		out.resuming[e.Workspace] = o.pendingResume(e.Workspace)
	}
	return out
}

// stageOf answers where BATCH of MODE, not landed, stands, and the merge whose
// conflict is resolved.
//
// AT THE HEAD a batch waits only while the last deploy keeps it from beginning its
// tests or from landing, and otherwise it is under test. BEHIND THE HEAD it waits once
// its merges are rebased, or while nothing may rebase them.
func (v batchView) stageOf(mode mergestate.QueueBatching, batch mergestate.QueueBatch) (stage BatchStage, resolving string) {
	atHead := sameBatch(mode.Batch, &batch)
	inLine := batchBackInLine(batch, v.entries)
	if !atHead && !inLine {
		return BatchFixingTests, ""
	}
	running := false
	for _, m := range batch.Members {
		step, runs := v.steps[m.Workspace]
		running = running || runs
		switch step {
		case mergefacts.StepConflictResolution:
			return BatchResolvingConflicts, m.Name
		case mergefacts.StepFixing:
			return BatchFixingTests, ""
		}
	}
	switch {
	case atHead && inLine && !running && v.hold.deploy && (batch.Passed != nil || v.hold.stopped && !batch.Tested):
		return BatchWaiting, ""
	case atHead:
		return BatchTesting, ""
	case running, !v.hold.stopped && !v.rebased(batch):
		return BatchRebasing, ""
	}
	return BatchWaiting, ""
}

// rebased reports whether each merge of BATCH was brought onto the one before it, as
// its record says. The last one, back from the repair of its tests, is brought onto
// it at the head (batchahead.go).
func (v batchView) rebased(batch mergestate.QueueBatch) bool {
	members := batchMembersIn(batch, v.entries)
	onto := ""
	for i, m := range members {
		last := i == len(members)-1
		switch {
		case last && v.resuming[m.Workspace]:
			return true
		case m.Base == "" || i > 0 && m.Base != onto:
			return false
		case last:
			return m.Head != ""
		case m.MergeCommit == "":
			return false
		}
		onto = m.MergeCommit
	}
	return true
}

// standing are the batches of MODE that hold a merge on the queue, one whose tests are
// fixed out of line included, the head's first.
func (v batchView) standing(mode mergestate.QueueBatching) []mergestate.QueueBatch {
	var out []mergestate.QueueBatch
	for _, b := range unlandedBatches(mode) {
		if v.held(b) > 0 {
			out = append(out, b)
		}
	}
	return out
}

// unlandedBatches are the batches of MODE that have not landed, the head's first.
func unlandedBatches(mode mergestate.QueueBatching) []mergestate.QueueBatch {
	var out []mergestate.QueueBatch
	if mode.Batch != nil {
		out = append(out, *mode.Batch)
	}
	return append(out, mode.Repairing...)
}

// roomIn is how many more merges BATCH takes.
func (v batchView) roomIn(batch mergestate.QueueBatch) int {
	return max(0, maxBatchMerges-v.held(batch))
}

// held is how many of BATCH's merges are on the queue.
func (v batchView) held(batch mergestate.QueueBatch) int { return len(v.onQueue(batch).Members) }

// onQueue is BATCH with its merges on the queue alone: in line, or out of it for a
// repair.
func (v batchView) onQueue(batch mergestate.QueueBatch) mergestate.QueueBatch {
	batch.Members = slices.DeleteFunc(slices.Clone(batch.Members), func(m mergestate.BatchMember) bool {
		// A MERGE THAT LEFT THE QUEUE AND JOINED IT AGAIN is a new one to choose.
		return !slices.ContainsFunc(v.entries, func(e mergestate.MergeQueueEntry) bool {
			return e.Workspace == m.Workspace && e.EnqueuedAt.Equal(m.EnqueuedAt)
		})
	})
	return batch
}

// closed says why BATCH of MODE takes no more merges, empty when it does.
func (v batchView) closed(mode mergestate.QueueBatching, batch mergestate.QueueBatch) string {
	if batch.Target != "" {
		return "it does not land on the main branch, so it is a batch of its own"
	}
	const later = "; it takes more merges once it waits again"
	switch stage, resolving := v.stageOf(mode, batch); stage {
	case BatchFixingTests:
		return "its tests are being fixed" + later
	case BatchResolvingConflicts:
		return resolving + " resolves its conflicts" + later
	case BatchRebasing:
		return "its merges are being rebased" + later
	case BatchTesting:
		return "it is at the head of the queue, where its merges are rebased, tested and landed"
	}
	switch {
	case batch.Passed != nil:
		return "its tests passed, and it lands as it was tested"
	case v.roomIn(batch) == 0:
		return fmt.Sprintf("it holds %d merges, the most a batch takes", maxBatchMerges)
	}
	return ""
}

// closedToMerges says why the batch called NAME takes no more merges in MODE, empty
// when it does.
func (v batchView) closedToMerges(mode mergestate.QueueBatching, name string) string {
	batches := unlandedBatches(mode)
	if !mode.Enabled || len(batches) == 0 {
		return "the queue has no batch"
	}
	at := slices.IndexFunc(batches, func(b mergestate.QueueBatch) bool { return b.Name == name })
	if at < 0 {
		return "no batch of the queue has this name; its batches are " + strings.Join(calledBatches(batches), ", ")
	}
	return v.closed(mode, batches[at])
}

// calledBatches names each of BATCHES, one without a name said to be so.
func calledBatches(batches []mergestate.QueueBatch) []string {
	out := make([]string, 0, len(batches))
	for _, b := range batches {
		out = append(out, cmp.Or(b.Name, "one without a name"))
	}
	return out
}

// batchOffer is what the lead can do with the merges waiting in line.
type batchOffer struct {
	// line is the whole line, and offered the merges of it that have a place now.
	line, offered waitingLine
	// joins are the waiting batches that can take some of them.
	joins []batchJoin
	// apart is the line of a new batch: what no waiting batch can take.
	apart waitingLine
	// standing are the batches that stand, and another whether one more may.
	standing []mergestate.QueueBatch
	another  bool
	// rebasing are the joinPlaces of the batches behind the head that are being
	// rebased, which take merges once they wait again.
	rebasing []string
	// open are the places of the offered merges the lead has not answered about, by
	// merge.
	open map[ids.WorkspaceID][]string
}

// batchJoin is a waiting batch of the merges it holds on the queue, how many more it
// takes, and the line it takes them from.
type batchJoin struct {
	batch mergestate.QueueBatch
	room  int
	line  waitingLine
}

// offerOf answers where the merges of LINE can go in MODE.
//
// A MERGE NO WAITING BATCH CAN TAKE may get a new one: one that lands elsewhere, or
// after a merge the batch does not hold. All the others wait for a batch they can
// join, and never make another.
func (v batchView) offerOf(mode mergestate.QueueBatching, line waitingLine) batchOffer {
	out := batchOffer{line: line, standing: v.standing(mode)}
	out.another = len(out.standing) < maxBatches
	joinable := map[ids.WorkspaceID]bool{}
	for _, b := range out.standing {
		if stage, _ := v.stageOf(mode, b); !sameBatch(mode.Batch, &b) && (stage == BatchRebasing || stage == BatchResolvingConflicts) {
			out.rebasing = append(out.rebasing, joinPlace+placeOf(b))
		}
		if b.Name == "" || v.closed(mode, b) != "" {
			continue
		}
		if own := line.batchedInto(&b); len(own.merges) > 0 {
			out.joins = append(out.joins, batchJoin{batch: v.onQueue(b), room: v.roomIn(b), line: own})
			for _, m := range own.merges {
				joinable[m.entry.Workspace] = true
			}
		}
	}
	rest := line
	rest.merges = slices.DeleteFunc(slices.Clone(line.merges), func(m waitingMerge) bool { return joinable[m.entry.Workspace] })
	out.apart = rest.batchedInto(nil)
	out.offered = line
	out.offered.merges, out.offered.passed = nil, slices.Clone(out.apart.passed)
	fresh := map[ids.WorkspaceID]bool{}
	for _, m := range out.apart.merges {
		if fresh[m.entry.Workspace] = out.another; !out.another {
			out.offered.passed = append(out.offered.passed, fmt.Sprintf("%s (waits for one of the %d batches to land or end)", m.name, len(out.standing)))
		}
	}
	for _, m := range line.merges {
		if joinable[m.entry.Workspace] || fresh[m.entry.Workspace] {
			out.offered.merges = append(out.offered.merges, m)
		}
	}
	out.open = out.unanswered(mode)
	return out
}

// The places a waiting merge can be offered, as mergestate.BatchRequest.Offered names
// them: a waiting batch, or a new one beside those that stand. A batch is named there
// by when it was chosen, since its name changes as it gets its mediator.
const (
	joinPlace  = "join "
	freshPlace = "new beside "
)

// placeOf names BATCH in a place.
func placeOf(batch mergestate.QueueBatch) string {
	return batch.ChosenAt.UTC().Format(time.RFC3339Nano)
}

// places are the places of each merge of F that has one.
func (f batchOffer) places() map[ids.WorkspaceID][]string {
	out := map[ids.WorkspaceID][]string{}
	for _, j := range f.joins {
		for _, m := range j.line.merges {
			out[m.entry.Workspace] = append(out[m.entry.Workspace], joinPlace+placeOf(j.batch))
		}
	}
	if f.another {
		// A NEW BATCH IS ANOTHER QUESTION once other batches stand: one more was
		// made, or one landed or ended.
		beside := make([]string, 0, len(f.standing))
		for _, b := range f.standing {
			beside = append(beside, placeOf(b))
		}
		slices.Sort(beside)
		for _, m := range f.apart.merges {
			out[m.entry.Workspace] = append(out[m.entry.Workspace], freshPlace+strings.Join(beside, ", "))
		}
	}
	return out
}

// unanswered are the places of F the lead has not answered about in MODE. With no batch
// at the head that is every place, whatever was answered, so the queue never sits idle.
//
// A MERGE LEFT OUT OF A BATCH IS NOT OFFERED A NEW ONE WHILE THAT BATCH IS REBASED: it
// waits again in a moment, and no new batch is made beside it then.
func (f batchOffer) unanswered(mode mergestate.QueueBatching) map[ids.WorkspaceID][]string {
	out := f.places()
	if mode.Batch == nil {
		return out
	}
	for ws, places := range out {
		left := mode.LeftOut[ws]
		held := slices.ContainsFunc(f.rebasing, func(p string) bool { return slices.Contains(left, p) })
		places = slices.DeleteFunc(places, func(p string) bool {
			return slices.Contains(left, p) || held && strings.HasPrefix(p, freshPlace)
		})
		if out[ws] = places; len(places) == 0 {
			delete(out, ws)
		}
	}
	return out
}

// mayOffer reports whether a round of MODE's queue may find something to ask the lead,
// without reading any branch: a merge in no batch has a place it was not left out of.
func (v batchView) mayOffer(mode mergestate.QueueBatching) bool {
	if mode.Batch == nil || mode.Request != nil {
		return len(v.entries) > 0
	}
	line := waitingLine{}
	for _, e := range inLine(v.entries) {
		if e.State == mergestate.MergeQueued && !e.Skipped() && !e.AheadFailed() && mode.BatchOf(e.Workspace) == nil && !slices.Contains(mode.Ending, e.Workspace) {
			line.merges = append(line.merges, waitingMerge{entry: e})
		}
	}
	return len(v.offerOf(mode, line).open) > 0
}

// answered records in MODE that the lead put TAKEN in the place KIND (joinPlace or
// freshPlace): the merges it was asked about and left out of such a place are not asked
// about it again, and the request is answered once nothing of it is left.
func answered(mode *mergestate.QueueBatching, taken []waitingMerge, kind string) {
	if mode.Request == nil {
		return
	}
	mode.Ended = nil
	left := map[ids.WorkspaceID][]string{}
	for ws, places := range mode.Request.Offered {
		if slices.ContainsFunc(taken, func(m waitingMerge) bool { return m.entry.Workspace == ws }) {
			continue
		}
		for _, p := range places {
			if !strings.HasPrefix(p, kind) {
				left[ws] = append(left[ws], p)
				continue
			}
			leaveOutOf(mode, ws, p)
		}
	}
	if mode.Request.Offered = left; len(left) == 0 {
		mode.Request = nil
	}
}

// leaveOutOf records in MODE that the lead left WS's merge out of PLACE.
func leaveOutOf(mode *mergestate.QueueBatching, ws ids.WorkspaceID, place string) {
	if mode.LeftOut == nil {
		mode.LeftOut = map[ids.WorkspaceID][]string{}
	}
	if !slices.Contains(mode.LeftOut[ws], place) {
		mode.LeftOut[ws] = append(mode.LeftOut[ws], place)
	}
}

// passOver counts in MODE the merge at the front of LINE that TAKEN leaves out.
func passOver(mode *mergestate.QueueBatching, line waitingLine, taken []waitingMerge) {
	first, found := line.firstAlone()
	if !found || slices.ContainsFunc(taken, func(m waitingMerge) bool { return m.entry.Workspace == first.entry.Workspace }) {
		return
	}
	if mode.PassedOver == nil {
		mode.PassedOver = map[ids.WorkspaceID]int{}
	}
	mode.PassedOver[first.entry.Workspace]++
}

// refusesNew says why no new batch is made of the merges called NAMES, nil when one may
// be: a waiting batch can take some of them, or the most batches stand.
func (f batchOffer) refusesNew(names []string) *BatchRefusal {
	for _, j := range f.joins {
		var takes []string
		for _, m := range j.line.merges {
			if slices.Contains(names, m.name) {
				takes = append(takes, m.name)
			}
		}
		if len(takes) > 0 {
			return &BatchRefusal{Waiting: &WaitingBatch{Batch: j.batch.Name, Merges: takes, Room: j.room}}
		}
	}
	if !f.another {
		return &BatchRefusal{TooMany: calledBatches(f.standing)}
	}
	return nil
}

// said is where the merges of F can go, a line for each place, as the records say it.
func (f batchOffer) said() []string {
	var out []string
	for _, j := range f.joins {
		out = append(out, fmt.Sprintf("batch %s (%s) waits, with room for %d more: %s", j.batch.Name, strings.Join(batchNames(j.batch), ", "), j.room, strings.Join(j.line.names(), ", ")))
	}
	if f.another && len(f.apart.merges) > 0 {
		out = append(out, "a new batch: "+strings.Join(f.apart.names(), ", "))
	}
	return out
}

// takeHead puts BATCH at the head of MODE. A batch whose tests were fixed is one whose
// tests have not begun: what they are run on next is not what they failed on.
func takeHead(mode *mergestate.QueueBatching, batch mergestate.QueueBatch) {
	batch.Tested = false
	mode.Batch = &batch
}

// sameOffer reports whether A and B offer the same merges the same places.
func sameOffer(a, b map[ids.WorkspaceID][]string) bool {
	return maps.EqualFunc(a, b, func(x, y []string) bool { return slices.Equal(x, y) })
}
