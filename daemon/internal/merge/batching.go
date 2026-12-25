package merge

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/semver"
	"zettel/daemon/internal/wsm"
)

// THE QUEUE'S BATCHING MODE (owner request, 2026-12-25). While it is on for a
// repository, its queue lands several merges at once: the merge queue lead
// chooses the next batch and its order, and the daemon does the rest. The
// merges are brought together in the lead's worktree, their full suite runs
// once, they land as one landing, and they deploy once.
//
//   - WHAT FAILS GOES TO THE LEAD, never to a merge's own workspace: a conflict
//     between two merges, and a failing suite (batchrun.go).
//   - THE NEXT BATCH IS ASKED FOR whenever the head would be admitted: after a
//     deploy's approval, on a resume, and when the first merge joins an empty
//     line (batchround.go).
//   - A BATCH IS A FINISH OF THE LEAD'S (wsm.RemediationFinish): it is gated,
//     landed and deployed by the steps every direct finish of the lead takes
//     (remediationfinish.go), and holds the queue as one does. Which of the two a
//     finish is, the batch under way says (wsm.QueueBatch.UnderWay).
//   - ITS MERGES CONCLUDE AS IT LANDS (owner ruling, 2026-12-25), one after
//     another and whatever its deploy is at (concludesUnderHold), by the
//     ordinary path, each finding its branch on the main branch already
//     (run.alreadyOn), so everything a merge's end tells is told as ever.

const opBatching = "daemon.merge.batching"

// The refusals of the batch verbs.
const (
	// ArmNoMergeQueueLead refuses batching for a repository that has no merge
	// queue lead (UpdateMergeQueueError.no_merge_queue_lead).
	ArmNoMergeQueueLead = "no_merge_queue_lead"
	// ArmBatchRefused refuses the lead's word on a batch
	// (UpdateMergeQueueError.batch_refused); its why is in BatchRefusal.
	ArmBatchRefused = "batch_refused"
)

// BatchRefusal is why the lead's word on a batch was refused: exactly one of
// its members is set. It is carried in RefusalError.Fields under
// BatchRefusalField.
type BatchRefusal struct {
	NotAsked     bool
	NotRepairing bool
	Unfinished   string
	Merges       []RefusedBatchMerge
}

// BatchRefusalField names the refusal's place in RefusalError.Fields.
const BatchRefusalField = "batch"

// RefusedBatchMerge is one merge a choice got wrong.
type RefusedBatchMerge struct {
	Name, Why string
	// Closest are the names nearest to a name no merge has.
	Closest []string
}

// refuseBatch refuses the word of lead WS as WHY says.
func refuseBatch(ws ids.WorkspaceID, why BatchRefusal) error {
	reason := "no batch is with you for repair"
	switch {
	case why.NotAsked:
		reason = "the queue waits for no batch now: it was chosen already, the queue is held, or the time to answer passed"
	case why.Unfinished != "":
		reason = why.Unfinished
	case len(why.Merges) > 0:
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
// TURNING IT OFF TAKES A BATCH THAT HAS NOT LANDED APART: one with the lead for
// repair once the lead's turn is over, and one being tested at its run's next
// step. Its merges never left the line, so they land one at a time.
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
	mode, err := o.updateBatching(ctx, repo, func(m *wsm.QueueBatching) error {
		if m.Enabled == on {
			return nil
		}
		// THE MODE STARTS FRESH EITHER WAY, but for a batch in the lead's
		// worktree, which its run settles.
		fresh := wsm.QueueBatching{Enabled: on}
		if m.Batch.UnderWay() || m.Batch.Landed() {
			fresh.Batch = m.Batch
		}
		*m = fresh
		return nil
	})
	if err != nil {
		return err
	}
	log.Info(opBatching, "set whether the queue lands its merges in batches", withField(fields, "batch_under_way", mode.Batch.UnderWay()))
	if !on && mode.Batch.UnderWay() {
		o.checkAgain(context.WithoutCancel(ctx))
	}
	o.kick(repo)
	return nil
}

// updateBatching changes REPO's batching mode by CHANGE.
func (o *orchestrator) updateBatching(ctx context.Context, repo wsm.RepoKey, change func(*wsm.QueueBatching) error) (wsm.QueueBatching, error) {
	mode, err := o.deps.DB.UpdateQueueBatching(ctx, repo, o.deps.Now(), change)
	if err != nil {
		return wsm.QueueBatching{}, fmt.Errorf("merge: recording the batching mode of %s: %w", repo, err)
	}
	return mode, nil
}

// batchUnderWay answers the batch in the worktree of REPO's lead, nil when none
// is, and the mode it belongs to.
func (o *orchestrator) batchUnderWay(ctx context.Context, repo wsm.RepoKey) (*wsm.QueueBatch, wsm.QueueBatching, error) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil {
		return nil, mode, fmt.Errorf("merge: reading the batching mode of %s: %w", repo, err)
	}
	if !mode.Batch.UnderWay() {
		return nil, mode, nil
	}
	return mode.Batch, mode, nil
}

// landedBatchOf answers the batch finish F landed, nil when F landed a fix of
// the lead's own.
func (o *orchestrator) landedBatchOf(ctx context.Context, f wsm.RemediationFinish) (*wsm.QueueBatch, error) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, f.Repo)
	if err != nil {
		return nil, fmt.Errorf("merge: reading the batch %s landed: %w", f.Workspace, err)
	}
	if !mode.Batch.Landed() || mode.Batch.LandedHead != f.LandedHead {
		return nil, nil
	}
	return mode.Batch, nil
}

// batchAdmissible answers the entries of ENTRIES the ordinary admission takes
// while MODE batches: the merges of a batch that landed, which only conclude and
// so go first, and then the ones that take the ordinary path.
func batchAdmissible(mode wsm.QueueBatching, entries []wsm.MergeQueueEntry) []wsm.MergeQueueEntry {
	out := make([]wsm.MergeQueueEntry, 0, len(entries))
	var direct []wsm.MergeQueueEntry
	for _, entry := range entries {
		switch {
		case mode.Batch.Landed() && mode.Batch.Has(entry.Workspace):
			out = append(out, entry)
		case slices.Contains(mode.Direct, entry.Workspace):
			direct = append(direct, entry)
		}
	}
	return append(out, direct...)
}

// concludesUnderHold answers the merges of REPO's landed batch that conclude
// while the queue is held for its last deploy, front first: each only finds its
// branch on the main branch and closes its workspace. None is answered while the
// queue is paused or a handover holds it, which stop everything, nor while
// another merge holds the head.
//
// ONLY A BRANCH THAT IS STILL WHAT LANDED: one with commits made since has more
// to land, and waits for the hold's end as any merge does.
func (o *orchestrator) concludesUnderHold(ctx context.Context, repo wsm.RepoKey) ([]wsm.MergeQueueEntry, error) {
	stopped, err := o.held(ctx, repo, func(deployHold) bool { return false })
	if err != nil || stopped {
		return nil, err
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil || !mode.Batch.Landed() {
		return nil, err
	}
	entries, err := o.deps.DB.MergeQueue(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out []wsm.MergeQueueEntry
	for _, entry := range entries {
		at := slices.IndexFunc(mode.Batch.Members, func(m wsm.BatchMember) bool { return m.Workspace == entry.Workspace })
		if at < 0 {
			if entry.State == wsm.MergeAdmitted {
				return nil, nil
			}
			continue
		}
		member := mode.Batch.Members[at]
		fields := dlog.Context{"repo": string(repo), dlog.KeyWorkspaceID: string(entry.Workspace), "branch": member.Branch, "landed": member.Head}
		head, err := o.deps.Git.ResolveRef(ctx, string(repo), member.Branch)
		if err != nil {
			o.deps.Log.Global().Error(opBatching, "could not read the branch of a landed batch's merge; it concludes once its deploy lets the queue go", dlog.WithCause(fields, err))
			continue
		}
		if head != member.Head {
			o.deps.Log.Global().Info(opBatching, "a landed batch's merge has new commits on its branch; it waits for its deploy to let the queue go", withField(fields, "head", head))
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// resumeAmong answers the first merge of ENTRIES that was admitted and waits
// here to resume.
func (o *orchestrator) resumeAmong(entries []wsm.MergeQueueEntry) (ids.WorkspaceID, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, entry := range entries {
		if _, waits := o.resumes[entry.Workspace]; waits && entry.State == wsm.MergeAdmitted {
			return entry.Workspace, true
		}
	}
	return "", false
}

// batchVersion is how the landing of BATCH moves the version: by the highest
// part of its members, with every member's line on the one changelog line. The
// part is "none" when no member moves it.
func batchVersion(batch wsm.QueueBatch) (part, line string) {
	part = "none"
	said := make([]string, 0, len(batch.Members))
	for _, m := range batch.Members {
		if m.Part == semver.Minor.String() || (m.Part != "" && part == "none") {
			part = m.Part
		}
		text := strings.TrimSpace(m.ChangelogLine)
		if text == "" {
			text = m.Name
		}
		said = append(said, strings.TrimRight(text, "."))
	}
	return part, strings.Join(said, "; ")
}

// batchNames are BATCH's members' names, in landing order.
func batchNames(batch wsm.QueueBatch) []string {
	out := make([]string, 0, len(batch.Members))
	for _, m := range batch.Members {
		out = append(out, m.Name)
	}
	return out
}

// BatchStage is where a batch stands, as the status and the sidebar say it.
type BatchStage int

const (
	// BatchTesting: its merges are brought together and tested, or land.
	BatchTesting BatchStage = iota + 1
	// BatchResolvingConflicts: the lead resolves a conflict between two merges.
	BatchResolvingConflicts
	// BatchFixingTests: the lead repairs anything else.
	BatchFixingTests
	// BatchLanded: it landed; its deploy is checked and its merges conclude.
	BatchLanded
)

// BatchingStatus is a queue's batching mode as its status answers it.
type BatchingStatus struct {
	On bool
	// AskedAt is when the lead was last asked for a batch it has not chosen,
	// zero when none is asked for.
	AskedAt time.Time
	// Batch is the batch at hand, nil for none.
	Batch *BatchStatus
}

// BatchStatus is one batch as the status answers it.
type BatchStatus struct {
	Merges []string
	Why    string
	Stage  BatchStage
	// Resolving names what the conflict came in with, at
	// BatchResolvingConflicts; Landed is the commit it landed as, at BatchLanded.
	Resolving, Landed string
}

// batchingStatusOf answers REPO's batching mode for its status.
func (o *orchestrator) batchingStatusOf(ctx context.Context, repo wsm.RepoKey) (BatchingStatus, error) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil {
		return BatchingStatus{}, err
	}
	if !mode.Enabled {
		return BatchingStatus{}, nil
	}
	out := BatchingStatus{On: true}
	if mode.Request != nil {
		out.AskedAt = mode.Request.AskedAt
	}
	if mode.Batch != nil {
		stage, err := o.batchStageOf(ctx, repo, *mode.Batch)
		if err != nil {
			return BatchingStatus{}, err
		}
		out.Batch = &BatchStatus{Merges: batchNames(*mode.Batch), Why: mode.Batch.Why, Stage: stage, Resolving: mode.Batch.Resolving, Landed: mode.Batch.LandedHead}
	}
	return out, nil
}

// batchStageOf answers where BATCH of REPO stands: its finish says whether it is
// with the lead for repair.
func (o *orchestrator) batchStageOf(ctx context.Context, repo wsm.RepoKey, batch wsm.QueueBatch) (BatchStage, error) {
	if batch.Landed() {
		return BatchLanded, nil
	}
	if !batch.Started {
		return BatchTesting, nil
	}
	fixing, err := o.queueFinishAt(ctx, repo, wsm.RemediationFixing)
	switch {
	case err != nil:
		return 0, err
	case fixing == nil:
		return BatchTesting, nil
	case batch.Resolving != "":
		return BatchResolvingConflicts, nil
	}
	return BatchFixingTests, nil
}

// rosterBatchStep is BATCH of REPO's step as the sidebar draws its merges.
func (o *orchestrator) rosterBatchStep(ctx context.Context, repo wsm.RepoKey, batch wsm.QueueBatch) (sidebar.BatchStep, error) {
	stage, err := o.batchStageOf(ctx, repo, batch)
	if err != nil {
		return sidebar.BatchNone, err
	}
	switch stage {
	case BatchTesting:
		return sidebar.BatchTesting, nil
	case BatchResolvingConflicts:
		return sidebar.BatchResolvingConflicts, nil
	case BatchFixingTests:
		return sidebar.BatchFixingTests, nil
	case BatchLanded:
		return sidebar.BatchLanded, nil
	}
	panic(fmt.Sprintf("merge: the batch of %s stands at no stage (%d)", repo, int(stage)))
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
