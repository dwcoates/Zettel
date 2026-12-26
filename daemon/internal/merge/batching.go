package merge

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/mergestate"
)

// THE QUEUE'S BATCHING MODE (owner request, 2026-12-25). While it is on for a
// repository, its queue lands several merges at once: the merge queue lead
// chooses which come next and in what order, their full suite runs once, one
// fast-forward lands them, and they deploy once.
//
//   - A BATCH'S MERGES ARE ORDINARY MERGES (owner ruling, 2026-12-25), run one
//     after another by the ordinary admission (batchEntries) and the ordinary
//     method (process.go). Each is rebased onto the one before it and gets its own
//     merge commit, version and landing; the last one tests and lands them all
//     (batchplace.go).
//   - A FAILING SUITE OF SEVERAL MERGES GOES TO THE BATCH'S MEDIATOR, a workspace
//     made for the batch (batchmediator.go), and a batch of one's to the merge's own
//     workspace, as a conflict always does (fixer). A batch whose suite failed
//     steps aside while it is fixed, and the next one the lead chooses runs
//     meanwhile (stepAside); it goes back to the head, ahead of any new batch,
//     once it is fixed.
//   - THE DAEMON SCHEDULES NOTHING: every merge that lands waits for the lead to
//     choose it (batchround.go). By itself it only closes the merges the main
//     branch carries already, and fails the ones that cannot be merged at all
//     (mergestate.QueueBatching.Ending).
//   - ITS MERGES CONCLUDE AS IT LANDS (owner ruling, 2026-12-25), one after
//     another and whatever its deploy is at (concludesUnderHold).

const opBatching = "daemon.merge.batching"

// The refusals of the batch verbs.
const (
	// ArmNoMergeQueueLead refuses batching for a repository that has no merge
	// queue lead (UpdateMergeQueueError.no_merge_queue_lead).
	ArmNoMergeQueueLead = "no_merge_queue_lead"
)

// refuseBatch refuses the word of lead WS as WHY says.
func refuseBatch(ws ids.WorkspaceID, why BatchRefusal) error {
	reason := cmp.Or(why.Name, why.Closed, "the queue waits for no batch now: it was chosen already, or none is asked for")
	if w := why.Waiting; w != nil {
		reason = fmt.Sprintf("batch %s waits and has room for %d more: %s go into it, not into a new one", w.Batch, w.Room, strings.Join(w.Merges, ", "))
	}
	if len(why.TooMany) > 0 {
		reason = fmt.Sprintf("the queue has %d batches, the most it may: one of them lands or ends before another is made", len(why.TooMany))
	}
	if len(why.Merges) > 0 {
		said := make([]string, 0, len(why.Merges))
		for _, m := range why.Merges {
			line := m.Name + ": " + m.Why
			if len(m.Closest) > 0 {
				line += " (closest: " + strings.Join(m.Closest, ", ") + ")"
			}
			said = append(said, line)
		}
		reason = strings.Join(said, "; ")
	}
	r := refuse(ArmBatchRefused, ws, "%s", reason)
	r.Fields = map[string]any{BatchRefusalField: why}
	return r
}

// SetBatching implements Orchestrator.
//
// WHAT RUNS GOES ON EITHER WAY. Turning it on makes a batch of one of the merge at
// the head, and of each one fixing its tests out of line (standingAsBatches).
// Turning it off takes apart the batches that have not landed: their merges never
// left the line, so each lands on its own.
func (o *orchestrator) SetBatching(ctx context.Context, scope RepositoryScope, on bool) error {
	log := o.deps.Log.Global()
	repository, repo, err := o.scopedRepository(ctx, opBatching, "a merge queue's batching", scope)
	if err != nil {
		return err
	}
	fields := dlog.Context{"repo": string(repo), "repository": repository.Dir, "on": on}
	if on {
		_, ok, err := o.checkedQueueOf(ctx, repo)
		if err != nil {
			log.Error(opBatching, "could not read whether the repository has a merge queue lead to choose its batches", withField(fields, "error", err.Error()))
			return err
		}
		if !ok {
			log.Info(opBatching, "refused batching for a repository with no merge queue lead", fields)
			return refuse(ArmNoMergeQueueLead, "", "the repository %s has no merge queue lead to choose its batches: its lifecycle config sets no deploy_checks", repository.Dir)
		}
	}
	var standing mergestate.QueueBatching
	if on {
		if standing, err = o.standingAsBatches(ctx, repo); err != nil {
			log.Error(opBatching, "could not read what the queue runs, to keep it running once it batches", withField(fields, "error", err.Error()))
			return err
		}
	}
	if _, err := o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error {
		if m.Enabled == on {
			return nil
		}
		*m = mergestate.QueueBatching{Enabled: on, Batch: standing.Batch, Repairing: standing.Repairing, Landed: m.Landed, Bases: m.Bases, Rebased: m.Rebased, Mediators: m.Mediators, Making: m.Making}
		return nil
	}); err != nil {
		return err
	}
	log.Info(opBatching, "set whether the queue lands its merges in batches", fields)
	o.kick(repo)
	return nil
}

// standingAsBatches answers what REPO's queue works on as batches of one: the
// merge at its head, and the ones fixing their tests out of line. One no batch can
// hold goes back to its place in line at its next step.
func (o *orchestrator) standingAsBatches(ctx context.Context, repo mergestate.RepoKey) (mergestate.QueueBatching, error) {
	var out mergestate.QueueBatching
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		return out, err
	}
	for _, entry := range entries {
		fixing := entry.State == mergestate.MergeRemediating && entry.Aside == mergestate.MergeAsideTests
		if !fixing && (entry.State != mergestate.MergeAdmitted || out.Batch != nil) {
			continue
		}
		m, ending, err := o.batchable(ctx, mergestate.QueueBatching{}, entry)
		if err != nil {
			return out, err
		}
		if ending != "" {
			continue
		}
		batch := mergestate.QueueBatch{Members: []mergestate.BatchMember{m.member()}, Name: m.name, Why: "it was running when batching was turned on", ChosenAt: o.deps.Now(), Target: m.target}
		if fixing {
			out.Repairing = append(out.Repairing, batch)
		} else {
			out.Batch = &batch
		}
	}
	return out, nil
}

// updateBatching changes REPO's batching mode by CHANGE.
func (o *orchestrator) updateBatching(ctx context.Context, repo mergestate.RepoKey, change func(*mergestate.QueueBatching) error) (mergestate.QueueBatching, error) {
	mode, err := o.deps.DB.UpdateQueueBatching(ctx, repo, o.deps.Now(), change)
	if err != nil {
		return mergestate.QueueBatching{}, fmt.Errorf("merge: recording the batching mode of %s: %w", repo, err)
	}
	return mode, nil
}

// batchEntries answers the entries of ENTRIES, REPO's queue, that the admission may
// take while it batches as MODE says: the merges that only conclude, and then the
// one its batch runs next (batchWalk). The next batch is due when it answers none
// that can run.
func (o *orchestrator) batchEntries(ctx context.Context, repo mergestate.RepoKey, mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry, preparing bool) ([]mergestate.MergeQueueEntry, error) {
	var ends []mergestate.MergeQueueEntry
	for _, entry := range entries {
		landed, err := o.landedMember(ctx, repo, mode, entry.Workspace)
		if err != nil {
			return nil, err
		}
		if landed != nil || slices.Contains(mode.Ending, entry.Workspace) {
			ends = append(ends, entry)
		}
	}
	if _, found, _ := nextInLine(ends, o.awayOf); found || mode.Batch == nil {
		return ends, nil
	}
	// ITS MEDIATOR MAY BE HANDED ITS NEXT REPAIR, so none of the batch runs while
	// another daemon serves it; taking it on here offers the queue again
	// (adoptWorkspace).
	if ws := mode.Batch.Mediator; ws != "" {
		if at, gone := o.servedAway(ws); gone {
			o.deps.Log.Global().Info(opBatching, "the batch waits for its mediator, which this daemon does not serve", dlog.Context{
				"repo": string(repo), "mediator": string(ws), "daemon": at.daemon})
			return nil, nil
		}
	}
	walk, found, err := o.walkOf(ctx, repo, *mode.Batch, entries)
	if err != nil || !found {
		return nil, err
	}
	// ONLY ITS LANDING IS LEFT of a batch whose tests passed, and that waits for the
	// hold's end.
	if preparing && walk.ready && passedAt(mode.Batch, walk.next.Head) {
		return nil, nil
	}
	next := entries[slices.IndexFunc(entries, func(e mergestate.MergeQueueEntry) bool { return e.Workspace == walk.next.Workspace })]
	// THE MERGE IT LANDS AFTER IS IN THE BATCH BEFORE IT, which is what it waited
	// for.
	for _, m := range walk.members {
		if m.Workspace == next.Workspace {
			break
		}
		if m.Workspace == next.WaitsOn {
			next.WaitsOn = ""
		}
	}
	return []mergestate.MergeQueueEntry{next}, nil
}

// concludesUnderHold answers the merges of REPO's landed batches that conclude
// while the queue is held for its last deploy, front first: each only tells its
// landing and closes its workspace. None is answered while the queue is paused or
// a handover holds it, which stop everything, nor while another merge holds the
// head.
//
// ONLY A BRANCH THAT IS STILL WHAT LANDED: one with commits made since has more
// to land, and waits for the hold's end as any merge does (landedMember).
func (o *orchestrator) concludesUnderHold(ctx context.Context, repo mergestate.RepoKey) ([]mergestate.MergeQueueEntry, error) {
	stopped, err := o.held(ctx, repo, func(deployHold) bool { return false })
	if err != nil || stopped {
		return nil, err
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil || len(mode.Landed) == 0 {
		return nil, err
	}
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out []mergestate.MergeQueueEntry
	for _, entry := range entries {
		landed, err := o.landedMember(ctx, repo, mode, entry.Workspace)
		if err != nil {
			o.deps.Log.Global().Error(opBatching, "could not read the branch of a landed batch's merge; it concludes once its deploy lets the queue go", dlog.WithCause(
				dlog.Context{"repo": string(repo), dlog.KeyWorkspaceID: string(entry.Workspace)}, err))
			continue
		}
		if landed != nil {
			out = append(out, entry)
			continue
		}
		if mode.LandedBatchOf(entry.Workspace) != nil {
			o.deps.Log.Global().Info(opBatching, "a landed batch's merge has new commits on its branch; it waits for its deploy to let the queue go", dlog.Context{
				"repo": string(repo), dlog.KeyWorkspaceID: string(entry.Workspace)})
		}
		if entry.State == mergestate.MergeAdmitted {
			return nil, nil
		}
	}
	return out, nil
}

// resumeAmong answers the first merge of ENTRIES that was admitted and waits
// here to resume.
func (o *orchestrator) resumeAmong(entries []mergestate.MergeQueueEntry) (ids.WorkspaceID, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, entry := range entries {
		if _, waits := o.resumes[entry.Workspace]; waits && entry.State == mergestate.MergeAdmitted {
			return entry.Workspace, true
		}
	}
	return "", false
}

// passedAt reports whether BATCH's tests passed with its last merge's branch at HEAD.
func passedAt(batch *mergestate.QueueBatch, head string) bool {
	return batch != nil && batch.Passed != nil && batch.Passed.Head == head
}

// resumeShortOfLanding is resumeIn while a batch is only got ready (preparesBatch): a
// merge cut anywhere before its landing goes on, and one cut in it waits.
func (o *orchestrator) resumeShortOfLanding(ctx context.Context, repo mergestate.RepoKey) (ids.WorkspaceID, bool, error) {
	ws, resuming, err := o.resumeIn(ctx, repo)
	if err != nil || !resuming {
		return "", false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	switch o.resumes[ws].Step {
	case TabRebasing, TabConflicts, TabTests, TabFixes:
		return ws, true, nil
	}
	return "", false, nil
}

// batchNames are BATCH's members' names, in landing order.
func batchNames(batch mergestate.QueueBatch) []string {
	out := make([]string, 0, len(batch.Members))
	for _, m := range batch.Members {
		out = append(out, m.Name)
	}
	return out
}

// batchingStatusOf answers REPO's batching mode for its status.
func (o *orchestrator) batchingStatusOf(ctx context.Context, repo mergestate.RepoKey) (BatchingStatus, error) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil {
		return BatchingStatus{}, err
	}
	if !mode.Enabled {
		return BatchingStatus{}, nil
	}
	out := BatchingStatus{On: true}
	if mode.Request != nil {
		out.AskedAt, out.Unanswered = mode.Request.AskedAt, mode.Request.Unanswered
	}
	status := func(b mergestate.QueueBatch, stage BatchStage) BatchStatus {
		return BatchStatus{Merges: batchNames(b), Why: b.Why, Mediator: b.Name, Stage: stage, Landed: b.LandedHead}
	}
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		return BatchingStatus{}, err
	}
	view, err := o.batchViewOf(ctx, repo, entries)
	if err != nil {
		return BatchingStatus{}, err
	}
	switch {
	case mode.Batch != nil:
		at := status(*mode.Batch, BatchTesting)
		at.Stage, at.Resolving = view.stageOf(mode, *mode.Batch)
		at.Passed = at.Stage == BatchWaiting && mode.Batch.Passed != nil
		out.Batch = &at
	case len(mode.Landed) > 0 && mode.Request == nil:
		at := status(mode.Landed[len(mode.Landed)-1], BatchLanded)
		out.Batch = &at
	}
	for _, b := range mode.Repairing {
		stage, resolving := view.stageOf(mode, b)
		at := status(b, stage)
		at.Resolving = resolving
		out.Repairing = append(out.Repairing, at)
	}
	return out, nil
}

// rosterBatch is the batch of a merge in one as the sidebar draws it.
type rosterBatch struct {
	step     mergeapi.BatchStep
	mediator ids.WorkspaceID
}

// rosterBatches answers the batch of each merge in one of MODE as the sidebar draws it,
// each standing where VIEW says (batchView.stageOf). A LANDED BATCH'S MERGES ARE DRAWN
// IN LINE, under no mediator: they wait only to conclude.
func rosterBatches(mode mergestate.QueueBatching, view batchView) map[ids.WorkspaceID]rosterBatch {
	out := map[ids.WorkspaceID]rosterBatch{}
	for _, b := range mode.Landed {
		for _, m := range b.Members {
			out[m.Workspace] = rosterBatch{step: mergeapi.BatchLanded}
		}
	}
	for _, b := range mode.Repairing {
		stage, _ := view.stageOf(mode, b)
		for _, m := range b.Members {
			out[m.Workspace] = rosterBatch{step: stepBehind[stage], mediator: b.Mediator}
		}
	}
	if mode.Batch != nil {
		// AT WORK AT THE HEAD it is drawn at the step of the merge that runs.
		step := mergeapi.BatchRunning
		if stage, _ := view.stageOf(mode, *mode.Batch); stage == BatchWaiting {
			step = mergeapi.BatchWaiting
		}
		for _, m := range mode.Batch.Members {
			out[m.Workspace] = rosterBatch{step: step, mediator: mode.Batch.Mediator}
		}
	}
	return out
}

// stepBehind is how the sidebar draws a batch behind the head, by where it stands.
var stepBehind = map[BatchStage]mergeapi.BatchStep{
	BatchFixingTests:        mergeapi.BatchFixingTests,
	BatchRebasing:           mergeapi.BatchRebasing,
	BatchResolvingConflicts: mergeapi.BatchResolvingConflicts,
	BatchWaiting:            mergeapi.BatchWaiting,
}

// closestNames answers up to three of NAMES nearest to NAME, the nearest first,
// leaving out any that shares too little with it to be what was meant.
func closestNames(name string, names []string) []string {
	const most = 3
	type scored struct {
		name     string
		distance int
	}
	var near []scored
	for _, candidate := range names {
		d := editDistance(strings.ToLower(name), strings.ToLower(candidate))
		if strings.Contains(candidate, name) || d <= max(len(name), len(candidate))/2 {
			near = append(near, scored{candidate, d})
		}
	}
	sort.SliceStable(near, func(i, j int) bool { return near[i].distance < near[j].distance })
	var out []string
	for i := 0; i < len(near) && i < most; i++ {
		out = append(out, near[i].name)
	}
	return out
}

// editDistance is the Levenshtein distance between A and B, in bytes: names are
// lowercase words and dashes.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := diagonal
			if a[i-1] != b[j-1] {
				cost++
			}
			diagonal = row[j]
			row[j] = min(cost, row[j]+1, row[j-1]+1)
		}
	}
	return row[len(b)]
}
