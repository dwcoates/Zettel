package merge

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// THE BATCH IN THE LEAD'S WORKTREE (batching.go), carried by the lead's finish
// (remediationfinish.go), whose steps come here for what a batch does
// differently:
//
//   - ITS GATE BRINGS THE MERGES TOGETHER FIRST (assembleBatch), again at every
//     round: a merge that left the line, or whose branch was rewritten, has the
//     batch brought together anew without what it held.
//   - A FAILURE GOES TO THE LEAD with what to do (sendBatchBack), who answers
//     with `zettel merge-queue batch -repaired` or takes a merge out with
//     `batch -drop MERGE`. The queue waits for it.
//   - A BATCH NOBODY REPAIRS IS TAKEN APART (dissolveBatch), never put before the
//     user: its merges land one at a time, and a batch of one is taken off the
//     queue, from which it can be requeued.
//   - ITS LANDING RUNS ONLY WHAT WAS GATED: a queue paused, a batch changed or a
//     main branch moved since the gate goes back to the gate.

// The briefs that hand the lead a batch to repair.
const (
	// BriefBatchConflict: a merge conflicted, and stands in the worktree.
	BriefBatchConflict = "merge-batch-conflict"
	// BriefBatchTestsFailed: the batch's suite failed.
	BriefBatchTestsFailed = "merge-batch-tests-failed"
	// BriefBatchFailed: another step failed.
	BriefBatchFailed = "merge-batch-failed"
	// BriefBatchAgain: the lead stopped without answering the last one.
	BriefBatchAgain = "merge-batch-again"
)

// batchKeptRefPrefix is where what a batch came to is kept when its worktree is
// taken back to the main branch.
const batchKeptRefPrefix = "refs/zettel/batches/"

// startBatch puts Q's chosen batch in the lead's worktree: a finish of the lead's
// begins, whose gate brings the merges together.
func (o *orchestrator) startBatch(ctx context.Context, q checkedQueue, fields dlog.Context) error {
	lead, err := o.readyLead(ctx, deployRole, q, fields)
	if err != nil {
		return err
	}
	mode, err := o.updateBatching(ctx, q.key, func(m *wsm.QueueBatching) error {
		if m.Batch != nil && !m.Batch.Landed() {
			m.Batch.Started = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !mode.Batch.UnderWay() {
		return nil
	}
	fields = withField(withField(fields, "lead", string(lead.ws)), "merges", strings.Join(batchNames(*mode.Batch), ","))
	f, err := o.beginFinish(ctx, wsm.RemediationFinish{Workspace: lead.ws, Repo: q.key, StartedAt: o.deps.Now(), ServesEscalation: true}, fields)
	if err != nil {
		return err
	}
	o.deps.Log.Global().Info(opBatching, "the batch starts: its merges are brought together in the lead's worktree and tested as one", fields)
	o.holdForFinish(context.WithoutCancel(ctx), q.key, fields)
	o.startRemediationFinish(f, true)
	return nil
}

// batchPaused reports whether REPO's queue is paused, which stops a batch at the
// step it stands at: the resume runs that step (pauseRepos).
func (o *orchestrator) batchPaused(ctx context.Context, repo wsm.RepoKey, fields dlog.Context) (bool, error) {
	paused, err := o.deps.DB.MergeQueuePaused(ctx, repo)
	if err != nil {
		return false, err
	}
	if paused {
		o.deps.Log.Global().Info(opBatching, "the queue is paused, so the batch waits at its step; the resume carries it on", fields)
	}
	return paused, nil
}

// assembleBatch brings the merges of the batch finish F carries together in the
// lead's worktree, whose record is RECORD, on the tip of the main branch checked
// out in ROOT. READY is whether the gate goes on: true too for a finish of the
// lead's own, which carries no batch. Otherwise the finish was settled here.
func (o *orchestrator) assembleBatch(ctx context.Context, r *finishRun, f wsm.RemediationFinish, record wsm.Workspace, root string, fields dlog.Context) (ready bool, err error) {
	batch, mode, err := o.batchUnderWay(ctx, f.Repo)
	if err != nil {
		return false, err
	}
	if batch == nil {
		return true, nil
	}
	switch {
	case batch.Dissolving != "":
		return false, o.takeBatchApart(ctx, r, f, batch.Dissolving, batch.GivenUp, fields)
	case !mode.Enabled:
		return false, o.takeBatchApart(ctx, r, f, "batching was turned off", false, fields)
	}
	if paused, err := o.batchPaused(ctx, f.Repo, fields); err != nil || paused {
		return false, err
	}
	git := o.deps.Git
	mainBranch, err := git.CurrentBranch(ctx, root)
	if err != nil {
		return false, err
	}
	tip, err := git.ResolveRef(ctx, root, "HEAD")
	if err != nil {
		return false, err
	}
	members, direct, rebuild, err := o.batchMembersNow(ctx, f, *batch, record.Dir, root, tip)
	if err != nil {
		return false, err
	}
	if len(direct) > 0 {
		if _, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
			m.Direct = append(m.Direct, direct...)
			return nil
		}); err != nil {
			return false, err
		}
	}
	if len(members) == 0 {
		return false, o.takeBatchApart(ctx, r, f, "none of its merges is left in it", false, fields)
	}
	kept := batch.Kept
	// A MERGE STANDING UNFINISHED AT A GATE was cut under way: the lead hands a
	// batch back only with its conflict's merge committed (RepairBatch).
	standing, err := git.RefExists(ctx, record.Dir, "MERGE_HEAD")
	if err != nil {
		return false, err
	}
	if rebuild || batch.Base == "" {
		ref, clean, err := o.clearBatchWorktree(ctx, record, root, tip, fields)
		if err != nil {
			return false, err
		}
		kept = cmp.Or(ref, kept)
		if !clean {
			return false, o.resumeRemediation(ctx, r, f, BriefBatchFailed, map[string]string{
				"step": string(f.Step), "why": "your worktree holds uncommitted changes that are no merge's, so the batch cannot be brought together in it: commit them on a branch of their own or remove them"}, fields)
		}
	} else if standing {
		if err := git.AbortMerge(ctx, record.Dir); err != nil {
			return false, err
		}
	}
	conflict, err := o.mergeBatch(ctx, record.Dir, mainBranch, tip, members)
	if err != nil {
		return false, err
	}
	if _, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
		if m.Batch.UnderWay() {
			m.Batch.Members, m.Batch.Base, m.Batch.Kept, m.Batch.Resolving = members, tip, kept, ""
		}
		return nil
	}); err != nil {
		return false, err
	}
	if conflict == nil {
		o.deps.Log.Global().Info(opBatching, "the batch's merges are brought together; its gate runs", withField(withField(fields, "merges", strings.Join(batchMemberNames(members), ",")), "base", tip))
		return true, nil
	}
	o.deps.Log.Global().Info(opBatching, "a merge of the batch conflicted; the merge queue lead resolves it", dlog.Merge(fields, dlog.Context{"with": conflict.with, "files": strings.Join(conflict.files, ",")}))
	return false, o.resumeRemediation(ctx, r, f, BriefBatchConflict, map[string]string{
		"with": conflict.with, "files": "- " + strings.Join(conflict.files, "\n- "), "held": cmp.Or(strings.Join(conflict.held, ", "), "only the main branch")}, fields)
}

// batchMembersNow answers which members of BATCH are still to land, and whether
// what the lead's worktree DIR holds of the others has it brought together anew
// (REBUILD). A member out of the line is left out, and so are the DIRECT ones,
// which the queue's ordinary path judges: a branch that is gone, or whose
// commits are under another identity.
func (o *orchestrator) batchMembersNow(ctx context.Context, f wsm.RemediationFinish, batch wsm.QueueBatch, dir, root, tip string) (members []wsm.BatchMember, direct []ids.WorkspaceID, rebuild bool, err error) {
	git := o.deps.Git
	stored, err := o.deps.DB.MergeQueue(ctx, f.Repo)
	if err != nil {
		return nil, nil, false, err
	}
	inQueue := map[ids.WorkspaceID]bool{}
	for _, entry := range inLine(stored) {
		inQueue[entry.Workspace] = !entry.AheadFailed()
	}
	global, err := git.GlobalIdentity(ctx, root)
	if err != nil {
		return nil, nil, false, err
	}
	for _, m := range batch.Members {
		held := false
		if m.Head != "" && batch.Base != "" {
			if held, err = git.IsAncestor(ctx, dir, m.Head, "HEAD"); err != nil {
				return nil, nil, false, err
			}
		}
		why := ""
		head := ""
		if !inQueue[m.Workspace] {
			why = "it left the queue"
		} else if there, err := git.BranchExists(ctx, root, m.Branch); err != nil {
			return nil, nil, false, err
		} else if !there {
			why = "its branch is gone"
			direct = append(direct, m.Workspace)
		} else {
			if head, err = git.ResolveRef(ctx, root, m.Branch); err != nil {
				return nil, nil, false, err
			}
			commits, err := git.CommitIdentities(ctx, root, tip, head)
			if err != nil {
				return nil, nil, false, err
			}
			if refusal, _ := identityRefusal(global, commits); refusal != "" {
				why = refusal
				direct = append(direct, m.Workspace)
			}
		}
		if why != "" {
			o.deps.Log.Global().Info(opBatching, "a merge is out of its batch", dlog.Context{
				"repo": string(f.Repo), "merge": m.Name, dlog.KeyWorkspaceID: string(m.Workspace), "why": why, "was_brought_in": held})
			rebuild = rebuild || held
			continue
		}
		// A BRANCH REWRITTEN since it was brought in would land twice over, once
		// as it was; one with new commits on top is merged again.
		if held && head != m.Head {
			grew, err := git.IsAncestor(ctx, root, m.Head, head)
			if err != nil {
				return nil, nil, false, err
			}
			rebuild = rebuild || !grew
		}
		m.Head = head
		members = append(members, m)
	}
	return members, direct, rebuild, nil
}

// clearBatchWorktree takes the lead's worktree, whose record is RECORD, back to
// the main branch's TIP, keeping under a ref whatever it held that the main
// branch does not. CLEAN is whether nothing uncommitted is left in it.
func (o *orchestrator) clearBatchWorktree(ctx context.Context, record wsm.Workspace, root, tip string, fields dlog.Context) (kept string, clean bool, err error) {
	git := o.deps.Git
	head, err := git.ResolveRef(ctx, record.Dir, "HEAD")
	if err != nil {
		return "", false, err
	}
	standing, err := git.RefExists(ctx, record.Dir, "MERGE_HEAD")
	if err != nil {
		return "", false, err
	}
	if clean, err = git.IsClean(ctx, record.Dir); err != nil {
		return "", false, err
	}
	landed, err := git.IsAncestor(ctx, root, head, tip)
	if err != nil {
		return "", false, err
	}
	if !landed || !clean {
		ref := fmt.Sprintf("%s%s-%d", batchKeptRefPrefix, record.Name, o.deps.Now().UnixNano())
		if _, err := git.PreserveWorktree(ctx, root, record.Dir, ref, "what a merge queue batch came to before its worktree was taken back to the main branch"); err != nil {
			return "", false, err
		}
		kept = ref
	}
	if standing {
		if err := git.AbortMerge(ctx, record.Dir); err != nil {
			return "", false, err
		}
	}
	if head != tip {
		if err := git.RestoreBranchHead(ctx, record.Dir, tip); err != nil {
			return "", false, err
		}
	}
	if clean, err = git.IsClean(ctx, record.Dir); err != nil {
		return "", false, err
	}
	o.deps.Log.Global().Info(opBatching, "took the lead's worktree back to the main branch's tip", dlog.Merge(fields, dlog.Context{"was": head, "tip": tip, "kept": kept, "clean": clean}))
	return kept, clean, nil
}

// batchConflict is a merge that conflicted: what came in WITH it, its FILES, and
// the merges the worktree HELD already.
type batchConflict struct {
	with        string
	files, held []string
}

// mergeBatch merges TIP of MAINBRANCH and then each of MEMBERS, in order, into
// the branch checked out in DIR, leaving out what it holds already, and answers
// the first that conflicted, left standing there; nil when all are in.
func (o *orchestrator) mergeBatch(ctx context.Context, dir, mainBranch, tip string, members []wsm.BatchMember) (*batchConflict, error) {
	merge := func(name, commit string) ([]string, error) {
		held, err := o.deps.Git.IsAncestor(ctx, dir, commit, "HEAD")
		if err != nil || held {
			return nil, err
		}
		out, err := o.deps.Git.MergeNoFF(ctx, dir, commit, fmt.Sprintf("merge(batch): %s", name))
		return out.Conflicted, err
	}
	files, err := merge(mainBranch, tip)
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		return &batchConflict{with: mainBranch, files: files, held: batchMemberNames(members)}, nil
	}
	for i, m := range members {
		if files, err = merge(m.Name, m.Head); err != nil {
			return nil, err
		}
		if len(files) > 0 {
			return &batchConflict{with: m.Name, files: files, held: batchMemberNames(members[:i])}, nil
		}
	}
	return nil, nil
}

func batchMemberNames(members []wsm.BatchMember) []string {
	return batchNames(wsm.QueueBatch{Members: members})
}

// sendBatchBack hands the batch finish F carries to the lead for repair with
// BRIEF, the step BATCH's failure is told by, or takes it apart once it was
// repaired as often as it may be. A conflict is counted apart from the rest: each
// merge can bring one of its own.
func (o *orchestrator) sendBatchBack(ctx context.Context, r *finishRun, f wsm.RemediationFinish, batch wsm.QueueBatch, brief string, values map[string]string, fields dlog.Context) error {
	conflict := brief == BriefBatchConflict
	rounds, most := batch.FixRounds, MaxFixAttempts
	if conflict {
		rounds, most = batch.ConflictRounds, MaxFixAttempts+len(batch.Members)
	}
	if rounds >= most {
		return o.dissolveBatch(ctx, r, f, fmt.Sprintf("the merge queue lead could not repair it in %d attempts", most), true, fields)
	}
	origin := conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR
	text := map[string]string{"attempt": fmt.Sprint(rounds + 1), "max_attempts": fmt.Sprint(most), "kept": keptSentence(batch.Kept)}
	switch brief {
	case BriefBatchConflict:
		origin = conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR
		text["with"], text["files"], text["held"] = values["with"], values["files"], values["held"]
	case BriefRemediationGateFailed:
		brief = BriefBatchTestsFailed
		text["merges"], text["failing_tests"], text["archive_path"] = strings.Join(batchNames(batch), ", "), values["failing_tests"], values["archive_path"]
	default:
		brief = BriefBatchFailed
		text["merges"], text["step"], text["why"] = strings.Join(batchNames(batch), ", "), string(f.Step), values["why"]
	}
	if _, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
		if !m.Batch.UnderWay() {
			return nil
		}
		m.Batch.Reminded = false
		if conflict {
			m.Batch.Resolving = values["with"]
			m.Batch.ConflictRounds++
		} else {
			m.Batch.Resolving = ""
			m.Batch.FixRounds++
		}
		return nil
	}); err != nil {
		return err
	}
	moved, err := o.deps.DB.AdvanceRemediationFinish(ctx, f.Workspace, f.Step, wsm.RemediationFixing, o.deps.Now())
	if err != nil || !moved {
		return finishMoved(err, moved, f, wsm.RemediationFixing)
	}
	r.step = wsm.RemediationFixing
	if err := o.briefBatchLead(ctx, f, brief, text, origin, fields); err != nil {
		return err
	}
	o.deps.Log.Global().Info(opBatching, "handed the batch to the merge queue lead for repair", withField(withField(fields, "brief", brief), "attempt", rounds+1))
	return nil
}

// briefBatchLead gives finish F's lead BRIEF with VALUES, showing its session
// again for it.
func (o *orchestrator) briefBatchLead(ctx context.Context, f wsm.RemediationFinish, brief string, values map[string]string, origin conversationv1.PromptOrigin, fields dlog.Context) error {
	text, err := o.deps.Briefs(brief, values)
	if err != nil {
		return err
	}
	if err := o.deps.DeployChecks.Resume(ctx, f.Workspace); err != nil {
		return err
	}
	defer o.republishDeployCheck(ctx, f.Repo)
	return o.briefFixer(ctx, f.Repo, f.Workspace, text, origin, fields)
}

// keptSentence tells the lead where an earlier bringing together is kept.
func keptSentence(ref string) string {
	if ref == "" {
		return "Nothing of an earlier attempt at this batch is kept."
	}
	return fmt.Sprintf("The batch was brought together anew. What it came to before, with your repairs, is kept at `%s`: take a repair from there when it still applies.", ref)
}

// takeBatchApart is dissolveBatch carried whole in run R of finish F.
func (o *orchestrator) takeBatchApart(ctx context.Context, r *finishRun, f wsm.RemediationFinish, why string, givenUp bool, fields dlog.Context) error {
	return r.carry(ctx, finishSendBackBound, func() error { return o.dissolveBatch(ctx, r, f, why, givenUp, fields) })
}

// dissolveBatch takes the batch finish F carries apart, because WHY: the lead's
// worktree goes back to the main branch, the finish ends, and the queue goes on.
// R is the finish's run, nil when none runs. GIVENUP says nobody repaired it:
// each of its merges is then landed in a batch of its own, and the one merge of a
// batch of one leaves the queue.
//
// A BATCH ALREADY ON THE MAIN BRANCH IS NOT TAKEN APART: a landing cut after its
// merge, which its retries could not complete. Its merges conclude as landed.
func (o *orchestrator) dissolveBatch(ctx context.Context, r *finishRun, f wsm.RemediationFinish, why string, givenUp bool, fields dlog.Context) error {
	log := o.deps.Log.Global()
	fields = withField(withField(fields, "why", why), "given_up", givenUp)
	record, err := o.deps.DB.Workspace(ctx, f.Workspace)
	if err != nil {
		return err
	}
	root, err := o.deps.Git.MainWorktree(ctx, record.Dir)
	if err != nil {
		return err
	}
	tip, err := o.deps.Git.ResolveRef(ctx, root, "HEAD")
	if err != nil {
		return err
	}
	onMain := false
	if f.GatedHead != "" && f.Step == wsm.RemediationLanding {
		if onMain, err = o.deps.Git.IsAncestor(ctx, root, f.GatedHead, tip); err != nil {
			return err
		}
	}
	if onMain {
		log.Error(opBatching, "the batch is on the main branch, but its landing could not be completed: its changelog line or version tag may be missing, and no deploy was started for it", withField(fields, "gated", f.GatedHead))
		if err := o.batchLanded(ctx, f, tip); err != nil {
			return err
		}
	} else {
		if _, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
			if m.Batch.UnderWay() {
				m.Batch.Dissolving, m.Batch.GivenUp = why, givenUp
			}
			return nil
		}); err != nil {
			return err
		}
		// A WORKTREE THAT COULD NOT BE TAKEN BACK stops nothing: the next batch
		// takes it back before it brings anything together.
		if _, _, err := o.clearBatchWorktree(ctx, record, root, tip, fields); err != nil {
			log.Error(opBatching, "the lead's worktree could not be taken back to the main branch after its batch was taken apart; the next batch does it", withField(fields, "error", err.Error()))
		}
	}
	if err := o.endGivenUpFinish(ctx, f, fields); err != nil {
		return err
	}
	if r != nil {
		r.over = true
	}
	if !onMain {
		if err := o.batchDissolved(ctx, f.Repo, fields); err != nil {
			return err
		}
	}
	o.republishDeployCheck(ctx, f.Repo)
	o.kick(f.Repo)
	return nil
}

// batchDissolved puts away the batch REPO took apart, once its finish ended.
func (o *orchestrator) batchDissolved(ctx context.Context, repo wsm.RepoKey, fields dlog.Context) error {
	var gone *wsm.QueueBatch
	if _, err := o.updateBatching(ctx, repo, func(m *wsm.QueueBatching) error {
		if m.Batch == nil || m.Batch.Dissolving == "" {
			return nil
		}
		gone = m.Batch
		m.Batch = nil
		if gone.GivenUp && len(gone.Members) > 1 {
			for _, member := range gone.Members {
				if !slices.Contains(m.Alone, member.Workspace) {
					m.Alone = append(m.Alone, member.Workspace)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if gone == nil {
		return nil
	}
	o.deps.Log.Global().Warn(opBatching, "took the batch apart", dlog.Merge(fields, dlog.Context{
		"merges": strings.Join(batchNames(*gone), ","), "why": gone.Dissolving, "given_up": gone.GivenUp}))
	if gone.GivenUp && len(gone.Members) == 1 {
		return o.leaveBatch(ctx, gone.Members[0], gone.Dissolving)
	}
	o.kick(repo)
	return nil
}

// leaveBatch takes MEMBER off the queue without landing, because WHY.
func (o *orchestrator) leaveBatch(ctx context.Context, member wsm.BatchMember, why string) error {
	o.mu.Lock()
	o.batchDrops[member.Workspace] = why
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.batchDrops, member.Workspace)
		o.mu.Unlock()
	}()
	return o.dequeue(ctx, member.Workspace, CauseBatchDropped)
}

// batchDropSentence says why the merge of WS, taken out of its batch, left the
// queue.
func (o *orchestrator) batchDropSentence(ws ids.WorkspaceID) string {
	o.mu.Lock()
	why := o.batchDrops[ws]
	o.mu.Unlock()
	if why == "" {
		return abandonSummaries[CauseBatchDropped]
	}
	return abandonSummaries[CauseBatchDropped] + ": " + why
}

// batchLanded records the batch finish F carried as landed at HEAD, each merge
// under its own commit: they went through the queue, and conclude from here
// (concludesUnderHold). Recorded a second time it changes nothing.
func (o *orchestrator) batchLanded(ctx context.Context, f wsm.RemediationFinish, head string) error {
	now := o.deps.Now()
	mode, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
		if m.Batch.UnderWay() {
			m.Batch.LandedHead, m.Batch.LandedAt = head, now
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !mode.Batch.Landed() || mode.Batch.LandedHead != head {
		return nil
	}
	version := ""
	tags, err := o.deps.Git.TagsAt(ctx, string(f.Repo), head)
	if err != nil {
		o.deps.Log.Global().Error(opBatching, "could not read the version the batch landed as; its landings are recorded without it", dlog.Context{"repo": string(f.Repo), "head": head, "error": err.Error()})
	}
	if len(tags) > 0 {
		version = tags[0]
	}
	for _, m := range mode.Batch.Members {
		// A FAILED WRITE WAS RECORDED THERE, and the batch landed all the same.
		_ = o.recordLanding(ctx, wsm.MergeLanding{
			Repo: f.Repo, Head: m.Head, Path: wsm.LandingThroughQueue, Branch: m.Branch,
			Workspace: m.Workspace, WorkspaceName: m.Name, LandedAt: now, Duration: now.Sub(m.EnqueuedAt), Version: version})
	}
	o.deps.Log.Global().Info(opBatching, "the batch landed; its merges conclude", dlog.Context{
		"repo": string(f.Repo), "head": head, "merges": strings.Join(batchNames(*mode.Batch), ","), "took": now.Sub(mode.Batch.ChosenAt).String()})
	o.kick(f.Repo)
	return nil
}

// deployingBatch answers the batch finish F, at its deploy, landed, nil when F
// landed a fix of the lead's own. A LANDING CUT BEFORE ITS BATCH WAS RECORDED as
// landed is recorded here, from the finish's own record of it.
func (o *orchestrator) deployingBatch(ctx context.Context, f wsm.RemediationFinish) (*wsm.QueueBatch, error) {
	recorded, err := o.deps.DB.RemediationFinishOf(ctx, f.Workspace)
	if err != nil {
		return nil, err
	}
	if recorded == nil {
		return nil, nil
	}
	underWay, _, err := o.batchUnderWay(ctx, f.Repo)
	if err != nil {
		return nil, err
	}
	if underWay != nil {
		if err := o.batchLanded(ctx, f, recorded.LandedHead); err != nil {
			return nil, err
		}
	}
	return o.landedBatchOf(ctx, *recorded)
}

// batchGateStands answers whether the batch finish F gated may land on the main
// branch standing at TIP. AGAIN says it is to be gated anew: a merge left it or
// changed, batching was turned off, or the main branch moved. Neither is a batch
// that waits, for a paused queue. A landing cut after its merge only completes.
func (o *orchestrator) batchGateStands(ctx context.Context, f wsm.RemediationFinish, batch wsm.QueueBatch, mode wsm.QueueBatching, dir, root, tip string, fields dlog.Context) (lands, again bool, err error) {
	git := o.deps.Git
	if merged, err := git.IsAncestor(ctx, root, f.GatedHead, tip); err != nil || merged {
		return merged, false, err
	}
	if paused, err := o.batchPaused(ctx, f.Repo, fields); err != nil || paused {
		return false, false, err
	}
	current, err := git.IsAncestor(ctx, root, tip, f.GatedHead)
	if err != nil {
		return false, false, err
	}
	members, _, rebuild, err := o.batchMembersNow(ctx, f, batch, dir, root, tip)
	if err != nil {
		return false, false, err
	}
	if mode.Enabled && current && !rebuild && slices.Equal(members, batch.Members) {
		return true, false, nil
	}
	o.deps.Log.Global().Info(opBatching, "the batch is not what its gate passed any more, or the main branch moved; it is brought together and gated again", withField(withField(fields, "main_moved", !current), "on", mode.Enabled))
	return false, true, nil
}

// gateBatchAgain takes finish F from its landing back to its gate, and runs it.
func (o *orchestrator) gateBatchAgain(ctx context.Context, r *finishRun, f wsm.RemediationFinish, fields dlog.Context) error {
	err := r.carry(ctx, finishStoreBound, func() error {
		moved, err := o.deps.DB.AdvanceRemediationFinish(ctx, f.Workspace, wsm.RemediationLanding, wsm.RemediationGating, o.deps.Now())
		if err != nil || !moved {
			return finishMoved(err, moved, f, wsm.RemediationGating)
		}
		r.step = wsm.RemediationGating
		o.republishDeployCheck(ctx, f.Repo)
		return nil
	})
	if err != nil {
		return err
	}
	f.Step = wsm.RemediationGating
	return o.remediationGate(ctx, r, f, withField(fields, "step", string(f.Step)))
}

// landBatchAgain retries the landing of the batch finish F carries when it failed
// with its merge already on the main branch: the lead has nothing to repair, and
// the script completes such a landing. It answers whether it did, up to
// MaxFixAttempts times; past them the batch is settled as landed (dissolveBatch).
func (o *orchestrator) landBatchAgain(ctx context.Context, r *finishRun, ws ids.WorkspaceID, fields dlog.Context) (retried bool, err error) {
	f, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	if err != nil || f == nil || f.Step != wsm.RemediationLanding || f.GatedHead == "" {
		return false, err
	}
	batch, _, err := o.batchUnderWay(ctx, f.Repo)
	if err != nil || batch == nil || batch.FixRounds >= MaxFixAttempts {
		return false, err
	}
	target, err := o.remediationTarget(ctx, ws)
	if err != nil {
		return false, err
	}
	onMain, err := o.deps.Git.IsAncestor(ctx, target.repoRoot, f.GatedHead, "HEAD")
	if err != nil || !onMain {
		return false, err
	}
	if _, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
		if m.Batch.UnderWay() {
			m.Batch.FixRounds++
		}
		return nil
	}); err != nil {
		return false, err
	}
	o.deps.Log.Global().Info(opBatching, "the batch's landing failed after its merge; it is run again to complete it", withField(fields, "attempt", batch.FixRounds+1))
	return true, o.remediationLand(ctx, r, *f, fields)
}

// settleBatchFix settles the batch finish F carries once its lead, handed it for
// repair, has nothing more to do and did not answer: it is asked once more, and
// then the batch is taken apart. FALSE is a finish that carries no batch.
func (o *orchestrator) settleBatchFix(ctx context.Context, f wsm.RemediationFinish, fields dlog.Context) (bool, error) {
	batch, mode, err := o.batchUnderWay(ctx, f.Repo)
	if err != nil || batch == nil {
		return false, err
	}
	switch {
	case batch.Dissolving != "":
		return true, o.dissolveBatch(ctx, nil, f, batch.Dissolving, batch.GivenUp, fields)
	case !mode.Enabled:
		return true, o.dissolveBatch(ctx, nil, f, "batching was turned off", false, fields)
	case batch.Reminded:
		return true, o.dissolveBatch(ctx, nil, f, "the merge queue lead stopped without repairing it", true, fields)
	}
	if _, err := o.updateBatching(ctx, f.Repo, func(m *wsm.QueueBatching) error {
		if m.Batch.UnderWay() {
			m.Batch.Reminded = true
		}
		return nil
	}); err != nil {
		return true, err
	}
	stands := "its failure is not repaired"
	if batch.Resolving != "" {
		stands = fmt.Sprintf("its conflict with %s is not resolved", batch.Resolving)
	}
	o.deps.Log.Global().Info(opBatching, "the merge queue lead stopped without answering for the batch it was handed; it is asked once more", fields)
	return true, o.briefBatchLead(ctx, f, BriefBatchAgain, map[string]string{"merges": strings.Join(batchNames(*batch), ", "), "stands": stands},
		conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR, fields)
}

// batchInRepair answers the batch lead WS was handed for repair and its finish,
// or refuses: no batch is with it.
func (o *orchestrator) batchInRepair(ctx context.Context, q checkedQueue, ws ids.WorkspaceID) (wsm.QueueBatch, wsm.RemediationFinish, error) {
	batch, _, err := o.batchUnderWay(ctx, q.key)
	if err != nil {
		return wsm.QueueBatch{}, wsm.RemediationFinish{}, err
	}
	f, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	if err != nil {
		return wsm.QueueBatch{}, wsm.RemediationFinish{}, err
	}
	if batch == nil || batch.Dissolving != "" || f == nil || f.Step != wsm.RemediationFixing {
		return wsm.QueueBatch{}, wsm.RemediationFinish{}, refuseBatch(ws, BatchRefusal{NotRepairing: true})
	}
	return *batch, *f, nil
}

// gateRepairedBatch takes finish F of lead WS, which repaired its batch, to its
// gate.
func (o *orchestrator) gateRepairedBatch(ctx context.Context, q checkedQueue, prior wsm.RemediationFinish, fields dlog.Context) error {
	f, err := o.beginFinish(ctx, wsm.RemediationFinish{Workspace: prior.Workspace, Repo: q.key, StartedAt: o.deps.Now(), ServesEscalation: true}, fields)
	if err != nil {
		return err
	}
	o.observeActivity(LeadActivityFixing, ActivityRefinished, prior.StepAt)
	o.holdForFinish(context.WithoutCancel(ctx), q.key, fields)
	o.startRemediationFinish(f, true)
	return nil
}

// RepairBatch implements Orchestrator.
func (o *orchestrator) RepairBatch(ctx context.Context, ws ids.WorkspaceID) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	return o.asBatchLead(ws, fields, func(ctx context.Context, q checkedQueue) error {
		_, f, err := o.batchInRepair(ctx, q, ws)
		if err != nil {
			return err
		}
		record, err := o.deps.DB.Workspace(ctx, ws)
		if err != nil {
			return err
		}
		standing, err := o.deps.Git.RefExists(ctx, record.Dir, "MERGE_HEAD")
		if err != nil {
			return err
		}
		if standing {
			return refuseBatch(ws, BatchRefusal{Unfinished: "the conflicting merge is not committed yet: stage every resolved file and commit it"})
		}
		clean, err := o.deps.Git.IsClean(ctx, record.Dir)
		if err != nil {
			return err
		}
		if !clean {
			return refuseBatch(ws, BatchRefusal{Unfinished: "your worktree holds uncommitted changes: commit the repair, and remove what is no part of it"})
		}
		if err := o.gateRepairedBatch(ctx, q, f, fields); err != nil {
			return err
		}
		o.deps.Log.Global().Info(opBatching, "the merge queue lead repaired the batch; its gate runs again once the turn ends", withField(fields, "repo", string(q.key)))
		return nil
	})
}

// DropFromBatch implements Orchestrator. The merge leaves the QUEUE, not the batch
// alone: the batch's gate then finds it gone and brings the rest together without
// it (batchMembersNow).
func (o *orchestrator) DropFromBatch(ctx context.Context, ws ids.WorkspaceID, merge, why string) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "merge": merge, "why": why}
	return o.asBatchLead(ws, fields, func(ctx context.Context, q checkedQueue) error {
		batch, f, err := o.batchInRepair(ctx, q, ws)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(batch.Members, func(m wsm.BatchMember) bool { return m.Name == merge })
		if at < 0 {
			return refuseBatch(ws, BatchRefusal{Merges: []RefusedBatchMerge{{Name: merge, Why: "the batch holds no merge under this name", Closest: closestNames(merge, batchNames(batch))}}})
		}
		record, err := o.deps.DB.Workspace(ctx, ws)
		if err != nil {
			return err
		}
		// A STANDING MERGE'S CHANGES GO WITH IT (AbortMerge); others would be left
		// lying in the worktree the rest is brought together in.
		standing, err := o.deps.Git.RefExists(ctx, record.Dir, "MERGE_HEAD")
		if err != nil {
			return err
		}
		clean, err := o.deps.Git.IsClean(ctx, record.Dir)
		if err != nil {
			return err
		}
		if !standing && !clean {
			return refuseBatch(ws, BatchRefusal{Unfinished: "your worktree holds uncommitted changes: commit or remove them before a merge is taken out"})
		}
		if err := o.leaveBatch(ctx, batch.Members[at], why); err != nil {
			return err
		}
		o.deps.Log.Global().Info(opBatching, "the merge queue lead took a merge out of the batch; the rest is brought together again", withField(fields, "repo", string(q.key)))
		return o.gateRepairedBatch(ctx, q, f, fields)
	})
}
