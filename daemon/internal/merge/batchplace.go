package merge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/semver"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
)

// A MERGE OF A BATCH IS AN ORDINARY MERGE (process.go) that differs in four
// things only, all of them here: it lands on the merge before it rather than on
// the target's tip (landsOn); only the last one tests, and moves the target, for
// all of them (bringIn, batchLanded); a test repair of several is the batch's mediator's, and a conflict its own workspace's (fixer);
// and the others, landed with it, only conclude (concludeLanded).

// BriefBatchRepair opens a repair's brief to the workspace that repairs the batch.
const BriefBatchRepair = "merge-batch-repair"

// errNotItsTurn ends a pass of a merge that is not the one its queue's batch runs
// next: something it was brought in on moved or left, its batch was taken apart,
// or no batch holds it. It waits in line again, and the round and the admission
// say what runs.
var errNotItsTurn = errors.New("merge: it is not this merge's turn in its queue's batch")

// placeInBatch reads where R stands in its queue's batch now, keeping it on R:
// nil for a merge no batch concerns, which lands on its target's tip. LANDED is
// R's merge as its batch landed it, nil for one that is not landed, and ENDING
// whether R may only conclude as already on the target.
func (r *run) placeInBatch(ctx context.Context) (landed *mergestate.BatchMember, ending bool, err error) {
	r.batch = nil
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return nil, false, fmt.Errorf("merge: reading the batch of %s: %w", r.repo, err)
	}
	if m, err := r.o.landedMember(ctx, r.repo, mode, r.ws); err != nil || m != nil {
		return m, false, err
	}
	if !mode.Enabled {
		if r.background {
			return nil, false, errNotItsTurn
		}
		return nil, false, nil
	}
	batch := mode.Batch
	if r.background {
		batch = mode.BatchOf(r.ws)
	}
	if !batch.Has(r.ws) {
		if slices.Contains(mode.Ending, r.ws) {
			return nil, true, nil
		}
		return nil, false, errNotItsTurn
	}
	entries, err := r.o.deps.DB.MergeQueue(ctx, r.repo)
	if err != nil {
		return nil, false, err
	}
	walk, found, err := r.o.walkOf(ctx, r.repo, *batch, entries)
	if err != nil {
		return nil, false, err
	}
	if !found || walk.next.Workspace != r.ws {
		return nil, false, errNotItsTurn
	}
	r.batch = &walk
	if _, err := r.o.placeBubbles(ctx, r.repo, mode, entries); err != nil {
		return nil, false, err
	}
	return nil, false, nil
}

// landedMember answers WS's merge as a batch of MODE landed it, nil when none did
// or its branch moved since, which makes it a merge with more to land.
func (o *orchestrator) landedMember(ctx context.Context, repo mergestate.RepoKey, mode mergestate.QueueBatching, ws ids.WorkspaceID) (*mergestate.BatchMember, error) {
	batch := mode.LandedBatchOf(ws)
	if batch == nil {
		return nil, nil
	}
	m := batch.Members[slices.IndexFunc(batch.Members, func(m mergestate.BatchMember) bool { return m.Workspace == ws })]
	head, err := o.deps.Git.ResolveRef(ctx, batchDir(repo, *batch), m.Branch)
	if err != nil {
		return nil, fmt.Errorf("merge: resolving %s, whose merge landed in a batch: %w", m.Branch, err)
	}
	if head != m.Head {
		return nil, nil
	}
	return &m, nil
}

// landsOn answers the commit R lands on as things stand now: the target's tip,
// or, in a batch, the merge before it.
func (r *run) landsOn(ctx context.Context) (string, error) {
	if _, _, err := r.placeInBatch(ctx); err != nil {
		return "", err
	}
	if r.batch != nil {
		return r.batch.onto, nil
	}
	return r.targetTip(ctx)
}

// onAnotherMerge reports whether R lands on another merge of its batch, which the
// target does not carry yet.
func (r *run) onAnotherMerge() bool { return r.batch != nil && r.batch.onto != r.batch.base }

// testedFrom is the commit R's gate tests from, given the TIP its branch stands
// on: the target's own tip in a batch, whose whole change the last merge tests.
func (r *run) testedFrom(tip string) string {
	if r.batch != nil {
		return r.batch.base
	}
	return tip
}

// concludeOn concludes the merge when what it lands on, ONTO, carries its branch
// already, and answers false otherwise.
//
// ONLY THE TARGET'S CARRYING IT ENDS THE MERGE. One whose work another merge of
// the batch brings leaves the batch and waits in line: once the batch lands it
// concludes, and if the batch does not, it still has its work to land.
func (r *run) concludeOn(ctx context.Context, onto, targetBranch string) (outcome, bool, error) {
	if !r.onAnotherMerge() {
		return r.concludeIfLanded(ctx, onto, targetBranch)
	}
	if out, landed, err := r.concludeIfLanded(ctx, r.batch.base, targetBranch); err != nil || landed {
		return out, landed, err
	}
	carried, err := r.landedOn(ctx, onto, targetBranch)
	if err != nil || !carried {
		return outcome{}, false, err
	}
	return outcome{}, false, r.leaveEmptyHanded(ctx)
}

// leaveEmptyHanded takes R, whose work the merges before it in its batch bring
// already, out of the batch, answering the end of its pass.
func (r *run) leaveEmptyHanded(ctx context.Context) error {
	if _, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		leaveQueueBatch(m, r.ws)
		return nil
	}); err != nil {
		return err
	}
	r.o.log(ctx, r.ws).Info(opBatching, "the merges before this one in its batch bring its work already; it waits in line for the batch to land", dlog.Context{
		"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "branch": r.subject.branch, "onto": r.batch.onto})
	return errNotItsTurn
}

// leaveQueueBatch takes WS out of the batch of MODE that is not landed.
func leaveQueueBatch(mode *mergestate.QueueBatching, ws ids.WorkspaceID) {
	without := func(b mergestate.QueueBatch) mergestate.QueueBatch {
		b.Members = slices.DeleteFunc(slices.Clone(b.Members), func(m mergestate.BatchMember) bool { return m.Workspace == ws })
		return b
	}
	if mode.Batch.Has(ws) {
		left := without(*mode.Batch)
		if mode.Batch = &left; len(left.Members) == 0 {
			mode.Batch = nil
		}
	}
	for i, b := range mode.Repairing {
		mode.Repairing[i] = without(b)
	}
	mode.Repairing = slices.DeleteFunc(mode.Repairing, func(b mergestate.QueueBatch) bool { return len(b.Members) == 0 })
}

// notEnding is the end of a pass of R that was to conclude as already on its
// target, which does not carry it after all: it is a merge a batch may take.
func (r *run) notEnding(ctx context.Context) error {
	if _, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		m.Ending = slices.DeleteFunc(m.Ending, func(ws ids.WorkspaceID) bool { return ws == r.ws })
		return nil
	}); err != nil {
		return err
	}
	return errNotItsTurn
}

// takeBase sets what the branch's OWN commits stand on, for a branch a batch
// rebased onto another merge's commit: read from the record made before that
// rebase, since the merge it stood on may never have landed. A base TIP carries
// needs no remembering: what TIP lacks is then the branch's own.
func (r *run) takeBase(ctx context.Context, tip string) error {
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return fmt.Errorf("merge: reading what the commits of %s stand on: %w", r.subject.branch, err)
	}
	base, kept := mode.Bases[r.ws]
	if !kept {
		return nil
	}
	for _, commit := range []string{base.Next, base.Base} {
		if commit == "" {
			continue
		}
		under, err := r.git.IsAncestor(ctx, r.subject.dir, commit, r.subject.branch)
		if err != nil {
			return fmt.Errorf("merge: asking whether %s stands on %s: %w", r.subject.branch, short(commit), err)
		}
		if !under {
			continue
		}
		carried, err := r.git.IsAncestor(ctx, r.subject.dir, commit, tip)
		if err != nil {
			return fmt.Errorf("merge: asking whether %s carries %s: %w", short(tip), short(commit), err)
		}
		if carried {
			break
		}
		r.settledOn(commit)
		return nil
	}
	r.settledOn("")
	return nil
}

// keepBase records, before a rebase onto TIP moves the branch, what its own
// commits stand on before and after it (takeBase): for a merge of a batch, and for
// one whose branch a batch left standing on another merge. What the rebase replays
// and leaves out is recorded with it (mergestate.RebasePlan).
func (r *run) keepBase(ctx context.Context, p *replay) error {
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return fmt.Errorf("merge: reading what the commits of %s stand on: %w", r.subject.branch, err)
	}
	if _, kept := mode.Bases[r.ws]; !kept && mode.BatchOf(r.ws) == nil {
		return nil
	}
	_, err = r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		if m.Bases == nil {
			m.Bases = map[ids.WorkspaceID]mergestate.BatchBase{}
		}
		m.Bases[r.ws] = mergestate.BatchBase{Base: r.chainBase, Next: p.tip, LeftOut: m.Bases[r.ws].LeftOut, Plan: p.plan}
		return nil
	})
	return err
}

// bringIn makes the merge commit of R's branch, rebased onto TIP, and records it
// in the batch, whose last merge tests and lands it. AGAIN is a batch that moved
// under it, as commit's is.
func (r *run) bringIn(ctx context.Context, tip, targetBranch string) (outcome, bool, error) {
	head, err := r.git.ResolveRef(ctx, r.subject.dir, r.subject.branch)
	if err != nil {
		return outcome{}, false, fmt.Errorf("merge: resolving %s: %w", r.subject.branch, err)
	}
	if out, err := r.branchConfigUnreadable(ctx, head); err != nil || out != nil {
		if out != nil {
			return *out, false, nil
		}
		return outcome{}, false, err
	}
	now, err := r.landsOn(ctx)
	if err != nil {
		return outcome{}, false, err
	}
	if now != tip || r.batch == nil || r.batch.last {
		return outcome{}, true, nil
	}
	round := r.openTab(ctx, TabCommitting)
	message := mergeMessage(targetBranch, r.subject.branch)
	settle := r.drawCommitting(ctx, round, message)
	commit, failure, err := r.mergeOnto(ctx, tip, head, message)
	if err != nil {
		settle(failure)
		return outcome{}, false, err
	}
	refused, err := r.checkIdentities(ctx, tip, commit, targetBranch)
	if err != nil {
		settle("the identities of the commits to land could not be read")
		return outcome{}, false, err
	}
	if refused != "" {
		settle(refused)
		return failedIn(mergeapi.FailedOther, refused), false, nil
	}
	if err := stillWanted(ctx); err != nil {
		settle("the merge was abandoned before it was brought into its batch")
		return outcome{}, false, err
	}
	held := false
	if _, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		member := batchMemberOf(m, r.ws)
		if held = member != nil; held {
			member.Base, member.Head, member.MergeCommit = tip, head, commit
		}
		return nil
	}); err != nil {
		settle("the merge could not be recorded in its batch")
		return outcome{}, false, err
	}
	if !held {
		settle("its batch was taken apart")
		return outcome{}, false, errNotItsTurn
	}
	settle("")
	r.o.log(ctx, r.ws).Info(opBatching, "brought the merge into its batch; the batch's last merge tests and lands it", dlog.Context{
		"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "onto": tip, "head": head, "commit": commit})
	return outcome{abandoned: CauseInBatch}, false, nil
}

// testsGaveUp answers OUT, how the repair of R's tests failed. Several merges'
// tests that cannot be repaired are no fault of the last one's: the batch ends,
// every merge of it stays in line, and the lead is told why with its next request
// (mergestate.BatchEnded).
func (r *run) testsGaveUp(ctx context.Context, out outcome) (outcome, error) {
	if r.batch == nil || len(r.batch.members) < 2 {
		return out, nil
	}
	names := batchNames(mergestate.QueueBatch{Members: r.batch.members})
	if _, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		if m.Batch.Has(r.ws) {
			m.Batch = nil
			m.Ended = &mergestate.BatchEnded{Names: names, Why: out.failed, At: r.o.deps.Now()}
		}
		return nil
	}); err != nil {
		return outcome{}, err
	}
	r.o.log(ctx, r.ws).Warn(opBatching, "the batch could not be landed; its merges wait in line, and the merge queue lead chooses again", dlog.Context{
		"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "merges": len(names), "why": out.failed})
	return outcome{abandoned: CauseBatchEnded}, nil
}

// batchLanded records that the target carries COMMIT, the merge of R's branch at
// its HEAD and with it every merge of its batch, and gives each merge before it
// its own version, counted from BASE, and its own landing. It answers what those
// merges brought in. A second call, by a resume, changes nothing it finds done.
//
// THE LANDING HAS HAPPENED, so what fails here is recorded at ERROR and never
// fails the merge; the merges it left out find their branch on the target. The one
// error answered is the daemon's exit, before the landing is recorded.
func (r *run) batchLanded(ctx context.Context, commit, base string) ([]gitclient.Commit, error) {
	log := r.o.log(ctx, r.ws)
	fields := dlog.Context{"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "commit": commit}
	fault := func(err error) ([]gitclient.Commit, error) {
		if r.stopping(err) || r.cut(err) {
			log.Info(opBatching, "the daemon stops the merge before its batch's landing was recorded; it is recorded as the merge resumes", dlog.WithCause(fields, err))
			return nil, err
		}
		log.Error(opBatching, "a landed batch could not be recorded whole; the merges left out conclude as already on the target", dlog.WithCause(fields, err))
		return nil, nil
	}
	standing, err := r.o.deps.DB.QueueBatchingOf(context.WithoutCancel(ctx), r.repo)
	if err != nil {
		return fault(err)
	}
	if _, based := standing.Bases[r.ws]; !based && !standing.Batch.Has(r.ws) && standing.LandedBatchOf(r.ws) == nil {
		return nil, nil
	}
	entries, err := r.o.deps.DB.MergeQueue(ctx, r.repo)
	if err != nil {
		return fault(err)
	}
	// WHAT LANDED IS WHAT THE MERGE STANDS ON, read when it was committed: a merge
	// taken off its queue in the instant between is on the target all the same. A
	// resumed run has only the record.
	standsOn := func(b mergestate.QueueBatch) []mergestate.BatchMember {
		if r.batch != nil {
			return r.batch.members
		}
		return batchMembersIn(b, entries)
	}
	head, err := r.git.ResolveRef(ctx, r.subject.dir, r.subject.branch)
	if err != nil {
		return fault(err)
	}
	mode, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		if m.Batch.Has(r.ws) {
			landed := *m.Batch
			landed.Members = slices.Clone(standsOn(landed))
			last := &landed.Members[len(landed.Members)-1]
			last.Base, last.Head, last.MergeCommit = base, head, commit
			landed.LandedHead, landed.LandedAt = commit, r.o.deps.Now()
			m.Landed, m.Batch = append(m.Landed, landed), nil
			m.Ended = nil
			for _, member := range landed.Members {
				delete(m.Bases, member.Workspace)
			}
		}
		delete(m.Bases, r.ws)
		return nil
	})
	if err != nil {
		return fault(err)
	}
	batch := mode.LandedBatchOf(r.ws)
	if batch == nil || batch.LandedHead != commit {
		return nil, nil
	}
	fields["merges"] = len(batch.Members)
	log.Info(opBatching, "the batch landed", fields)
	var brought []gitclient.Commit
	for _, m := range batch.Members[:len(batch.Members)-1] {
		version, err := r.memberVersion(ctx, m, base)
		if err != nil {
			return nil, err
		}
		commits, err := r.git.LandedRange(ctx, r.subject.targetDir, m.MergeCommit)
		if err != nil {
			return fault(err)
		}
		brought = append(brought, commits...)
		if !r.target.toMain {
			continue
		}
		landing := mergestate.MergeLanding{
			Repo: r.repo, Head: m.MergeCommit, Path: mergestate.LandingThroughQueue, Branch: m.Branch,
			Workspace: m.Workspace, WorkspaceName: m.Name, LandedAt: batch.LandedAt, Duration: batch.LandedAt.Sub(m.EnqueuedAt)}
		if version != nil {
			landing.Version = version.tag
		}
		// recordLanding recorded a failed write; the landing stands.
		_ = r.o.recordLanding(ctx, landing)
	}
	return brought, nil
}

// memberVersion tags the merge commit of M, a landed merge of R's batch, with its
// own version, counted from BASE, or answers the tag it carries.
func (r *run) memberVersion(ctx context.Context, m mergestate.BatchMember, base string) (*landedVersion, error) {
	if m.Part == "" {
		return nil, nil
	}
	part, err := semver.ParsePart(m.Part)
	if err != nil {
		return nil, fmt.Errorf("merge: reading how %s moves the version: %w", m.Name, err)
	}
	return r.tagVersion(ctx, &mergestate.VersionIncrement{Part: part, ChangelogLine: m.ChangelogLine}, m.MergeCommit, base)
}

// concludedVersion is memberVersion for M as it concludes, which its batch's
// landing may have left untagged. The target's tip is then read, and the tag made,
// under the target's lock, so no other writer takes the number between the two. A
// merge that carries its tag writes nothing and waits for nobody.
func (r *run) concludedVersion(ctx context.Context, m mergestate.BatchMember, targetBranch string) (*landedVersion, error) {
	if m.Part == "" {
		return nil, nil
	}
	// A READ THAT FAILS TAKES THE LOCK, and tagVersion reads again and judges it.
	at, err := r.git.TagsAt(ctx, r.subject.targetDir, m.MergeCommit)
	if _, tagged := semver.Highest(at); err != nil || !tagged {
		letGo, err := r.holdLanded(ctx, targetBranch)
		if err != nil {
			return nil, err
		}
		defer letGo()
	}
	tip, err := r.targetTip(ctx)
	if err != nil {
		return nil, err
	}
	return r.memberVersion(ctx, m, tip)
}

// concludeLanded is the landing of R's merge M, which landed with its batch: its
// own merge commit and version. The batch's last merge ran the deploy.
func (r *run) concludeLanded(ctx context.Context, m mergestate.BatchMember, targetBranch string) (outcome, error) {
	version, err := r.concludedVersion(ctx, m, targetBranch)
	if err != nil {
		return outcome{}, err
	}
	commits, err := r.git.LandedRange(ctx, r.subject.targetDir, m.MergeCommit)
	if err != nil {
		return outcome{}, fmt.Errorf("merge: reading what %s brought in with its batch: %w", short(m.MergeCommit), err)
	}
	r.o.log(ctx, r.ws).Info(opBatching, "the merge landed with its batch; it concludes", dlog.Context{
		"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "commit": m.MergeCommit, "commits": len(commits)})
	return outcome{landed: m.MergeCommit, target: targetBranch, commits: commits, version: version, inBatch: true}, nil
}

// fixer answers the workspace whose session repairs R's merge for WHY: its own for
// a conflict, for a merge in no batch and for a batch of one, and for the failing tests
// of a batch of several its mediator, or the merge queue lead when it has none.
//
// A CONFLICT IS ITS OWN WORKSPACE'S IN A BATCH TOO (owner ruling, 2026-12-25): that
// workspace knows best what its change means to do. Its batch is rebased one merge
// at a time, so no two of them resolve at once.
func (r *run) fixer(ctx context.Context, why AsideReason) (ids.WorkspaceID, error) {
	if why == AsideForConflicts {
		return r.ws, nil
	}
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return "", err
	}
	batch := mode.BatchOf(r.ws)
	if batch == nil {
		return r.ws, nil
	}
	if batch.Mediator != "" {
		return r.o.mediatorOf(ctx, *batch, dlog.Context{"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws)})
	}
	entries, err := r.o.deps.DB.MergeQueue(ctx, r.repo)
	if err != nil {
		return "", err
	}
	// ONE OUT OF LINE FOR THIS VERY REPAIR COUNTS, so each attempt goes to one workspace.
	if (batchView{entries: entries}).held(*batch) < 2 {
		return r.ws, nil
	}
	q, checked, err := r.o.checkedQueueOf(ctx, r.repo)
	if err != nil {
		return "", err
	}
	if !checked {
		return "", fmt.Errorf("merge: %s has no merge queue lead to repair its batch", r.repo)
	}
	lead, err := r.o.leadOf(ctx, deployRole, q, dlog.Context{"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws)})
	return lead.ws, err
}

// repairsBatch reports whether WS repairs a batch's merge rather than a merge or a
// finish of its own: a batch's mediator, or a merge queue lead with no finish.
func (o *orchestrator) repairsBatch(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	_, leads, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil {
		return false, err
	}
	if !leads {
		_, mediates, err := o.mediates(ctx, ws)
		return mediates, err
	}
	finish, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	return finish == nil, err
}

// batchAside moves the batch WS's merge is of out of the head of REPO's queue, for
// its tests to be fixed. A merge of no batch moves none.
func (o *orchestrator) batchAside(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) error {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil || !mode.Batch.Has(ws) {
		return err
	}
	_, err = o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error {
		if !m.Batch.Has(ws) {
			return nil
		}
		m.Batch.Repaired = true
		m.Repairing, m.Batch = append(m.Repairing, *m.Batch), nil
		return nil
	})
	return err
}

// takesOver answers the place in MODE's Repairing of the fixed batch that takes the
// head from the one there, given the queue's stored ENTRIES, or -1 for none. It is
// asked only while the batch at the head has not begun its tests.
//
// A REPAIRED BATCH NEVER GIVES WAY, so two of them never trade the head, and neither
// does one whose tests passed: only its landing is left.
func takesOver(mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry) int {
	if mode.Batch == nil || mode.Batch.Repaired || mode.Batch.Passed != nil {
		return -1
	}
	return slices.IndexFunc(mode.Repairing, func(b mergestate.QueueBatch) bool {
		return b.Repaired && len(batchMembersIn(b, entries)) > 0 && batchBackInLine(b, entries)
	})
}

// giveHeadToFixed puts the fixed batch of REPO that takes the head (takesOver)
// there, and answers the mode as it then stands. The batch it takes the head from
// waits among Repairing and goes next, what was resolved in its branches kept.
//
// IT IS CALLED WHERE NO MERGE OF THE QUEUE RUNS (admitFront), so it cuts nothing.
func (o *orchestrator) giveHeadToFixed(ctx context.Context, repo mergestate.RepoKey, mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry) (mergestate.QueueBatching, error) {
	if takesOver(mode, entries) < 0 {
		return mode, nil
	}
	var gaveWay []string
	mode, err := o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error {
		at := takesOver(*m, entries)
		if at < 0 {
			return nil
		}
		fixed := m.Repairing[at]
		gaveWay = batchNames(*m.Batch)
		m.Repairing = append([]mergestate.QueueBatch{*m.Batch}, slices.Delete(m.Repairing, at, at+1)...)
		takeHead(m, fixed)
		return nil
	})
	if err != nil || gaveWay == nil {
		return mode, err
	}
	o.deps.Log.Global().Info(opBatching, "a batch whose tests were fixed takes the head from one that had not begun its tests, which goes next", dlog.Context{
		"repo": string(repo), "merges": strings.Join(batchNames(*mode.Batch), ","), "gave_way": strings.Join(gaveWay, ",")})
	return mode, nil
}

// giveWayBeforeTests ends the pass of R, the last merge of its batch and about to
// begin its tests, when a fixed batch takes the head (giveHeadToFixed), or when
// merges were added behind it (AddToBatch): its rebase stands, and its batch comes
// back to it. Otherwise the batch's tests begin, which closes it to more merges.
func (r *run) giveWayBeforeTests(ctx context.Context) error {
	if r.batch == nil {
		return nil
	}
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return fmt.Errorf("merge: reading the batches of %s before the tests: %w", r.repo, err)
	}
	entries, err := r.o.deps.DB.MergeQueue(ctx, r.repo)
	if err != nil {
		return err
	}
	if takesOver(mode, entries) < 0 {
		return r.closeBatch(ctx, entries)
	}
	r.o.log(ctx, r.ws).Info(opBatching, "a batch whose tests were fixed waits for the head; this one gives way before its tests begin", dlog.Context{
		"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws)})
	return errNotItsTurn
}

// untilTestable ends the pass of R, the last merge of its batch and rebased onto TIP,
// while its batch waits behind the head, or while its queue is held for more than the
// check of its last deploy (preparesBatch): the batch is ready, and its tests begin
// once neither is so. What R stands on is recorded, so it is not begun again before
// then (batchWalk.ready).
func (r *run) untilTestable(ctx context.Context, tip string) error {
	if r.batch == nil {
		return nil
	}
	if !r.background {
		hold, err := r.o.batchHoldOf(ctx, r.repo)
		if err != nil {
			return fmt.Errorf("merge: reading whether the tests of %s's batch may begin: %w", r.repo, err)
		}
		if !hold.stopped {
			return nil
		}
	}
	head, err := r.git.ResolveRef(ctx, r.subject.dir, r.subject.branch)
	if err != nil {
		return fmt.Errorf("merge: resolving %s: %w", r.subject.branch, err)
	}
	if err := r.standsReady(ctx, tip, head, nil); err != nil {
		return err
	}
	r.o.log(ctx, r.ws).Info(opBatching, "the batch is rebased and ready; its tests wait for its turn at the head", dlog.Context{
		"behind_the_head": r.background,
		"repo":            string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "onto": tip, "head": head, "merges": len(r.batch.members)})
	return errNotItsTurn
}

// standsReady records that R, the last merge of its batch, stands at HEAD on TIP with
// its batch's tests PASSED, nil for not yet.
func (r *run) standsReady(ctx context.Context, tip, head string, passed *mergestate.BatchPass) error {
	_, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		member := batchMemberOf(m, r.ws)
		if member == nil {
			return errNotItsTurn
		}
		member.Base, member.Head, member.MergeCommit = tip, head, ""
		m.BatchOf(r.ws).Passed = passed
		return nil
	})
	return err
}

// takePass has R take the pass its batch's tests ended with under a deploy's check
// (untilLandable), so a branch that is still what passed is not tested again
// (reuseTested).
func (r *run) takePass(ctx context.Context) error {
	if r.batch == nil || r.tested != nil {
		return nil
	}
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return fmt.Errorf("merge: reading whether the tests of %s's batch passed already: %w", r.repo, err)
	}
	if mode.Batch.Has(r.ws) && mode.Batch.Passed != nil {
		pass := *mode.Batch.Passed
		r.tested = &testedDoc{Base: pass.Base, Head: pass.Head, Tree: pass.Tree, Own: true}
	}
	return nil
}

// untilLandable ends the pass of R, the last merge of its batch, whose tests passed at
// HEAD on TIP, while its queue is held: NOTHING LANDS UNTIL THE LAST DEPLOY IS
// APPROVED. The pass is recorded, and the batch lands on it once the hold ends.
func (r *run) untilLandable(ctx context.Context, tip, head string) error {
	if r.batch == nil {
		return nil
	}
	held, err := r.o.queueHeld(ctx, r.repo)
	if err != nil {
		return fmt.Errorf("merge: reading whether %s's batch may land: %w", r.repo, err)
	}
	if !held {
		return nil
	}
	tree, err := r.git.TreeOf(ctx, r.subject.dir, head)
	if err != nil {
		return fmt.Errorf("merge: reading the tree of %s, which passed its tests: %w", short(head), err)
	}
	if err := r.standsReady(ctx, tip, head, &mergestate.BatchPass{Base: r.testedFrom(tip), Head: head, Tree: tree}); err != nil {
		return err
	}
	r.o.log(ctx, r.ws).Info(opBatching, "the batch's tests passed; it lands once the queue's hold ends", dlog.Context{
		"repo": string(r.repo), dlog.KeyWorkspaceID: string(r.ws), "onto": tip, "head": head, "merges": len(r.batch.members)})
	return errNotItsTurn
}

// closeBatch records that the tests of R's batch begin, given the queue's stored
// ENTRIES. A merge added behind R until now ends R's pass instead: R is no longer
// the last merge, the one that tests.
func (r *run) closeBatch(ctx context.Context, entries []mergestate.MergeQueueEntry) error {
	_, err := r.o.updateBatching(ctx, r.repo, func(m *mergestate.QueueBatching) error {
		if !m.Batch.Has(r.ws) {
			return errNotItsTurn
		}
		if members := batchMembersIn(*m.Batch, entries); members[len(members)-1].Workspace != r.ws {
			return errNotItsTurn
		}
		m.Batch.Tested, m.Batch.Passed = true, nil
		return nil
	})
	return err
}

// batchBack undoes batchAside for WS's merge, which stays at the head.
func (o *orchestrator) batchBack(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) error {
	_, err := o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error {
		at := slices.IndexFunc(m.Repairing, func(b mergestate.QueueBatch) bool { return b.Has(ws) })
		if at < 0 || m.Batch != nil {
			return nil
		}
		batch := m.Repairing[at]
		m.Repairing, m.Batch = slices.Delete(m.Repairing, at, at+1), &batch
		return nil
	})
	return err
}

// mergeRepairedBy answers the merge whose repair is the turn WS runs now, one of
// ORIGINS: WS's own, or, for a workspace that repairs a batch, the merge of it that
// it was handed. It answers false when WS runs no such turn, and how many it has open.
func (o *orchestrator) mergeRepairedBy(ctx context.Context, ws ids.WorkspaceID, origins []string) (ids.WorkspaceID, bool, int, error) {
	open, err := o.deps.DB.OpenTurns(ctx, ws)
	if err != nil {
		return "", false, 0, err
	}
	turns := map[string]bool{}
	for _, t := range open {
		if slices.Contains(origins, t.Origin) {
			turns[string(t.ID)] = true
		}
	}
	if len(turns) == 0 {
		return "", false, len(open), nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for of, r := range o.runsByWorkspace {
		r.mu.Lock()
		mine := r.prog.Fixer == string(ws) && turns[r.prog.Turn]
		r.mu.Unlock()
		if mine {
			return of, true, len(open), nil
		}
	}
	for of, rem := range o.remediating {
		if rem.doc.Fixer == string(ws) && turns[rem.doc.Turn] {
			return of, true, len(open), nil
		}
	}
	// ITS OWN MERGE, or a repair recorded by a build that kept no fixer.
	return ws, true, len(open), nil
}

// forBatch is a repair's brief TEXT as FIXER is given it when it repairs R's batch:
// whose merge it is, and what it may do about the batch.
func (r *run) forBatch(ctx context.Context, fixer ids.WorkspaceID, text string) (string, error) {
	if fixer == r.ws {
		return text, nil
	}
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return "", err
	}
	batch := mode.BatchOf(r.ws)
	if batch == nil {
		return text, nil
	}
	name, err := r.o.workspaceName(ctx, opBatching, r.ws)
	if err != nil {
		return "", err
	}
	return r.o.deps.Briefs(BriefBatchRepair, map[string]string{
		"merge": name, "worktree_dir": r.subject.dir, "merges": strings.Join(batchNames(*batch), ", "), "repair": text})
}

// reattachRepair is reattachTurn for the repairing turn RES records, for WHY, in
// the session it was handed to.
func (r *run) reattachRepair(ctx context.Context, res *progressDoc, text string, why AsideReason) (promptstate.TurnClose, error) {
	fixer := res.fixerFor(r.ws)
	text, err := r.forBatch(ctx, fixer, text)
	if err != nil {
		return promptstate.CloseFailed, err
	}
	fields := dlog.Context{"lease": string(r.lease.ID)}
	return r.o.followFixer(ctx, r.ws, fixer, fields, func(bool) (promptstate.TurnClose, error) {
		return r.o.reattachTurn(ctx, fixer, fields, ids.TurnID(res.Turn), text, why.origin())
	})
}

// fixerFor is the workspace the record's repairing turn runs in, for WS's merge.
func (d *progressDoc) fixerFor(ws ids.WorkspaceID) ids.WorkspaceID {
	return cmp.Or(ids.WorkspaceID(d.Fixer), ws)
}

// landedWithBatch reports whether R's merge landed with its batch and only
// concludes.
func (r *run) landedWithBatch(ctx context.Context) (bool, error) {
	mode, err := r.o.deps.DB.QueueBatchingOf(ctx, r.repo)
	if err != nil {
		return false, fmt.Errorf("merge: reading whether %s landed in a batch: %w", r.ws, err)
	}
	member, err := r.o.landedMember(ctx, r.repo, mode, r.ws)
	return member != nil, err
}

// putBackForBatch ends R's run with its merge back at its place in line, for
// CAUSE, unless a suspension or another abandonment took the run first.
func (r *run) putBackForBatch(ctx context.Context, cause AbandonCause) {
	settle := context.WithoutCancel(ctx)
	r.o.mu.Lock()
	if !r.suspending && gives(r.abandonedBy, cause) {
		r.abandonedBy = cause
	}
	suspended, standing := r.suspending, r.abandonedBy
	r.o.mu.Unlock()
	if suspended {
		r.suspend(settle, nil)
		return
	}
	r.abandonTerminal(settle, standing)
}
