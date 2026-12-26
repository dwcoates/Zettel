package merge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dirpath"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
)

// THE NEXT BATCH'S ROUND: the daemon asks the merge queue lead which of the merges
// waiting in line come next, whenever fewer than batchesWanted stand ready. One
// round runs per repository at a time, in the deploy checks' lifetime, and only in
// the daemon that serves the lead.
//
// NOTHING IS CHOSEN FOR THE LEAD (owner ruling, 2026-12-25). A turn that ends with
// no batch is asked once more; a lead that still chose none is recorded at WARN and
// told to the user, and the queue waits for its choice.
//
// A BATCH STEPPED ASIDE TO FIX ITS TESTS goes first once it is fixed, and the lead
// chooses the one that runs meanwhile, while the batch's mediator fixes them.
//
// A CUT ROUND IS TAKEN UP WHERE IT STOOD: the request and the batch are recorded
// before anything acts on them (mergestate.QueueBatching).

// The briefs that ask the lead for a batch.
const (
	// BriefBatchChoose asks for the next batch.
	BriefBatchChoose = "merge-batch-choose"
	// BriefBatchChooseAgain asks a second time.
	BriefBatchChooseAgain = "merge-batch-choose-again"
)

// batchChoiceBound bounds one asking, from its brief's submission to its turn's
// end. The answer is one command given from what the brief says, but the turn
// may first start the lead's session and compact its conversation. Not yet
// measured: each choice records how long it took ("took"), and the bound is set
// from those once there are some.
const batchChoiceBound = 3 * time.Minute

// batchPassOverLimit is how many batches the merge at the front of the line may
// be left out of before the next must take it.
const batchPassOverLimit = 3

// batchRound is a repository's running round: AGAIN asks for another after it.
type batchRound struct{ again bool }

// startBatchRound runs REPO's round, or has the one running run once more.
func (o *orchestrator) startBatchRound(repo mergestate.RepoKey) {
	o.oncePerQueue(o.batchRounds, repo, o.nextBatch)
}

// oncePerQueue does WORK for REPO, or has the one RUNNING do it once more after it.
func (o *orchestrator) oncePerQueue(running map[mergestate.RepoKey]*batchRound, repo mergestate.RepoKey, work func(ctx context.Context, repo mergestate.RepoKey)) {
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		o.deps.Log.Global().Info(opBatching, deployCheckNotRun, dlog.Context{"repo": string(repo)})
		return
	}
	o.mu.Lock()
	if standing := running[repo]; standing != nil {
		standing.again = true
		o.mu.Unlock()
		leave()
		return
	}
	round := &batchRound{}
	running[repo] = round
	o.mu.Unlock()
	run := func() {
		defer leave()
		for {
			work(life, repo)
			o.mu.Lock()
			if !round.again || life.Err() != nil {
				delete(running, repo)
				o.mu.Unlock()
				return
			}
			round.again = false
			o.mu.Unlock()
		}
	}
	if !o.async {
		run()
		return
	}
	inflight.Go(run)
}

// nextBatch is one round of REPO, its failure recorded.
func (o *orchestrator) nextBatch(ctx context.Context, repo mergestate.RepoKey) {
	fields := dlog.Context{"repo": string(repo)}
	if err := o.runBatchRound(ctx, repo, fields); err != nil {
		o.deployCheckFailedUnder(ctx, opBatching, fields, logsite.Msg("the queue's next batch could not be made; the queue's next change tries again"), err)
	}
}

// runBatchRound takes REPO's queue to its next batch.
func (o *orchestrator) runBatchRound(ctx context.Context, repo mergestate.RepoKey, fields dlog.Context) error {
	log := o.deps.Log.Global()
	held, err := o.queueHeld(ctx, repo)
	if err != nil {
		return err
	}
	if held {
		if prepares, err := o.preparesBatch(ctx, repo); err != nil || !prepares {
			return err
		}
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil || !mode.Enabled {
		return err
	}
	q, ok, err := o.checkedQueueOf(ctx, repo)
	if err != nil {
		return err
	}
	if !ok {
		log.Warn(opBatching, "the repository checks its deploys no more, so no merge queue lead chooses its batches; batching is turned off and its merges land one at a time", fields)
		_, err := o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error {
			*m = mergestate.QueueBatching{Bases: m.Bases, Rebased: m.Rebased, Mediators: m.Mediators, Making: m.Making}
			return nil
		})
		o.kick(repo)
		return err
	}
	lead, standing, err := o.leadStanding(ctx, deployRole, repo)
	if err != nil {
		return err
	}
	if standing != ServedHere {
		o.leadNotServed(withField(fields, "lead", string(lead)), standing)
		return nil
	}
	line, err := o.waitingLine(ctx, q, mode, nil)
	if err != nil {
		return err
	}
	stood := mode
	if mode, err = o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error { settleBatches(m, line); return nil }); err != nil {
		return err
	}
	if mode.Batch != nil && !sameBatch(stood.Batch, mode.Batch) {
		log.Info(opBatching, "the batch waiting behind the head takes it, ahead of any new one", withField(fields, "merges", strings.Join(batchNames(*mode.Batch), ",")))
		o.kick(repo)
	}
	switch {
	case !batchesShort(mode, line.entries):
		return nil
	case len(line.ending) > 0:
		log.Info(opBatching, "merges have nothing to land, or cannot be merged; they end before the next batch is chosen", withField(fields, "merges", ids.Strings(line.ending)))
		o.kick(repo)
		return nil
	case len(line.coming) > 0:
		// A LINE READ MID-HANDOVER IS SHORT OF WHAT IS STILL ON ITS WAY
		// (2026-12-26 02:28:14: the lead was offered 2 merges of 57 and told the
		// rest had left). Each one's taking here offers its queue again
		// (AdoptWorkspace, ReviewQueues), which runs this round again.
		log.Info(opBatching, "a handover is still bringing merges in line to this daemon; the next batch is chosen once they are here", withField(fields, "coming", ids.Strings(line.coming)))
		return nil
	case len(line.merges) == 0:
		log.Debug(opBatching, "no merge waits that a batch could take", fields)
		// A REQUEST NOBODY COULD ANSWER IS WITHDRAWN, so the next one tells what
		// waits then.
		if mode.Request != nil {
			_, err = o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error { m.Request = nil; return nil })
		}
		return err
	case mode.Request != nil && mode.Request.Unanswered && slices.Equal(mode.Told, line.told()):
		log.Debug(opBatching, "the merge queue lead has chosen no batch of the merges waiting; the queue waits for its choice", fields)
		return nil
	}
	return o.askForBatch(ctx, q, lead, line, fields)
}

// settleBatches takes MODE to what LINE says stands: a batch no merge of is left
// is over, and one whose tests are fixed is the next to run.
func settleBatches(m *mergestate.QueueBatching, line waitingLine) {
	m.Prune(func(ws ids.WorkspaceID) bool { return line.standing[ws] })
	for _, ws := range line.ending {
		if !slices.Contains(m.Ending, ws) {
			m.Ending = append(m.Ending, ws)
		}
	}
	if m.Batch != nil && len(batchMembersIn(*m.Batch, line.entries)) == 0 {
		m.Batch = nil
	}
	m.Repairing = slices.DeleteFunc(m.Repairing, func(b mergestate.QueueBatch) bool {
		return !slices.ContainsFunc(b.Members, func(member mergestate.BatchMember) bool { return line.standing[member.Workspace] })
	})
	if waiting := waitingBatches(*m, line.entries); m.Batch == nil && len(waiting) > 0 {
		next := waiting[0]
		m.Repairing = slices.DeleteFunc(m.Repairing, func(b mergestate.QueueBatch) bool { return sameBatch(&b, &next) })
		m.Batch = &next
	}
	if !batchesShort(*m, line.entries) {
		m.Request = nil
	}
}

// sameBatch reports whether A and B are one batch, or both none.
func sameBatch(a, b *mergestate.QueueBatch) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ChosenAt.Equal(b.ChosenAt) && slices.EqualFunc(a.Members, b.Members, func(x, y mergestate.BatchMember) bool { return x.Workspace == y.Workspace })
}

// askForBatch has LEAD choose the next batch out of LINE, asking twice at most.
func (o *orchestrator) askForBatch(ctx context.Context, q checkedQueue, lead ids.WorkspaceID, line waitingLine, fields dlog.Context) error {
	log := o.deps.Log.Global()
	mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
	if err != nil {
		return err
	}
	if lead != "" && (mode.Request == nil || mode.Request.Unanswered) {
		// THE LEAD'S OWN TURN IS WAITED OUT FIRST, unbounded: a turn the user
		// drives, a check's or a repair's is no delay of the answer's. What waits
		// may be another line by its end, a fixed batch among it, so it is read
		// again.
		waited, err := o.awaitTurns(ctx, lead)
		if err != nil {
			return err
		}
		if waited {
			o.kick(q.key)
			return nil
		}
	}
	unanswered := ""
	for unanswered == "" {
		closed, inTime, err := o.awaitBatchChoice(ctx, q, line, fields)
		if err != nil {
			return err
		}
		mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
		switch {
		case err != nil:
			return err
		case !mode.Enabled || mode.Request == nil:
			// IT WAS CHOSEN (ChooseBatch), or batching was turned off.
			o.kick(q.key)
			return nil
		case closed == promptstate.CloseKilled:
			unanswered = "the turn asking the merge queue lead for a batch was interrupted"
		case mode.Request.Reminded && !inTime:
			unanswered = "the merge queue lead did not choose a batch in time, asked twice"
		case mode.Request.Reminded:
			unanswered = "the merge queue lead chose no batch, asked twice"
		default:
			log.Info(opBatching, "the merge queue lead chose no batch; it is asked once more", withField(fields, "in_time", inTime))
			if err := o.remindOfBatch(ctx, q, line, fields); err != nil {
				return err
			}
		}
	}
	mode, err = o.updateBatching(ctx, q.key, func(m *mergestate.QueueBatching) error {
		if m.Request != nil {
			m.Request.Unanswered = true
		}
		return nil
	})
	if err != nil || mode.Request == nil {
		return err
	}
	log.Warn(opBatching, "no batch was chosen; the queue waits for the merge queue lead to choose one", withField(fields, "why", unanswered))
	o.deps.Banners.Checked(lead, "The merge queue waits for its lead to choose the next merges: "+unanswered)
	return nil
}

// awaitBatchChoice waits for the turn the standing request was given as, asking
// first when none stands, and answers how it ended and whether it did so within
// batchChoiceBound.
func (o *orchestrator) awaitBatchChoice(ctx context.Context, q checkedQueue, line waitingLine, fields dlog.Context) (promptstate.TurnClose, bool, error) {
	lead, err := o.readyLead(ctx, deployRole, q, fields)
	if err != nil {
		return 0, false, err
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
	if err != nil {
		return 0, false, err
	}
	brief, err := o.batchBrief(ctx, q, line, mode)
	if err != nil {
		return 0, false, err
	}
	asked := o.deps.Now()
	turn := ids.TurnID("")
	if mode.Request != nil && !mode.Request.Unanswered {
		turn, asked = mode.Request.Turn, mode.Request.AskedAt
	}
	bounded, cancel := clock.System{}.WithTimeout(ctx, o.batchChoiceBound)
	defer cancel()
	var closed promptstate.TurnClose
	if turn == "" {
		if turn, err = o.askLead(ctx, q, lead.ws, brief, line, false); err != nil {
			return 0, false, err
		}
		cancel()
		bounded, cancel = clock.System{}.WithTimeout(ctx, o.batchChoiceBound)
		defer cancel()
		closed, err = o.deps.AwaitTurnEnd(bounded, lead.ws, turn)
	} else {
		closed, err = o.reattachTurn(bounded, lead.ws, fields, turn, brief, conversationv1.PromptOrigin_PROMPT_ORIGIN_DEPLOY_MEDIATION)
	}
	if ctx.Err() != nil {
		return 0, false, context.Cause(ctx)
	}
	took := withField(withField(fields, "turn", string(turn)), "took", o.deps.Now().Sub(asked).String())
	if bounded.Err() != nil {
		o.deps.Log.Global().Info(opBatching, "the time the merge queue lead had to choose a batch passed", took)
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("merge: awaiting the merge queue lead's choice of a batch: %w", err)
	}
	o.deps.Log.Global().Info(opBatching, "the turn asking the merge queue lead for a batch ended", withField(took, "close", closed.String()))
	return closed, true, nil
}

// awaitTurns waits for every turn WS runs now to end, and answers whether it ran
// any.
func (o *orchestrator) awaitTurns(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	open, err := o.deps.DB.OpenTurns(ctx, ws)
	if err != nil {
		return false, err
	}
	for _, turn := range open {
		if _, err := o.deps.AwaitTurnEnd(ctx, ws, turn.ID); err != nil {
			return false, err
		}
	}
	return len(open) > 0, nil
}

// askLead submits BRIEF to lead WS as a request for a batch out of LINE, recorded
// before it is submitted. REMINDED marks the second asking.
func (o *orchestrator) askLead(ctx context.Context, q checkedQueue, ws ids.WorkspaceID, brief string, line waitingLine, reminded bool) (ids.TurnID, error) {
	turn, _, _, err := o.submitMarkedTurn(ctx, ws, brief, conversationv1.PromptOrigin_PROMPT_ORIGIN_DEPLOY_MEDIATION, func(turn ids.TurnID) (bool, error) {
		_, err := o.updateBatching(ctx, q.key, func(m *mergestate.QueueBatching) error {
			m.Request = &mergestate.BatchRequest{Turn: turn, AskedAt: o.deps.Now(), Reminded: reminded}
			m.Told = line.told()
			m.Prune(func(ws ids.WorkspaceID) bool { return line.standing[ws] })
			return nil
		})
		return err == nil, err
	})
	if err != nil {
		return "", fmt.Errorf("merge: asking the merge queue lead for a batch: %w", err)
	}
	o.deps.Log.Global().Info(opBatching, "asked the merge queue lead for the next batch", dlog.Context{
		"repo": string(q.key), "lead": string(ws), "turn": string(turn), "waiting": len(line.merges), "reminded": reminded})
	return turn, nil
}

// forgetTold has the lead of REPO, whose conversation was compacted, told of every
// waiting merge anew at its next request.
func (o *orchestrator) forgetTold(ctx context.Context, repo mergestate.RepoKey, fields dlog.Context) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err == nil && len(mode.Told) == 0 {
		return
	}
	if err == nil {
		_, err = o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error { m.Told = nil; return nil })
	}
	if err != nil {
		o.deployCheckFailedUnder(ctx, opBatching, fields, logsite.Msg("could not record that the compacted lead is to be told of every waiting merge again; its next request names only what is new"), err)
	}
}

// remindOfBatch asks the lead a second time.
func (o *orchestrator) remindOfBatch(ctx context.Context, q checkedQueue, line waitingLine, fields dlog.Context) error {
	lead, err := o.readyLead(ctx, deployRole, q, fields)
	if err != nil {
		return err
	}
	brief, err := o.deps.Briefs(BriefBatchChooseAgain, map[string]string{"waiting": strings.Join(line.listed(), ", ")})
	if err != nil {
		return err
	}
	_, err = o.askLead(ctx, q, lead.ws, brief, line, true)
	return err
}

// waitingMerge is one merge a batch may take.
type waitingMerge struct {
	entry        mergestate.MergeQueueEntry
	name, branch string
	head         string
	paths        []string
	// target is the checkout it lands in, empty for the repository's main one.
	target string
	// parent names the workspace it was made from, empty for none.
	parent string
}

// lineage says whose child M is, for the lead to batch siblings together.
func (m waitingMerge) lineage() string {
	if m.parent == "" {
		return "no parent"
	}
	return "child of `" + m.parent + "`"
}

// member is M as a member of a batch.
func (m waitingMerge) member() mergestate.BatchMember {
	out := mergestate.BatchMember{Workspace: m.entry.Workspace, Name: m.name, Branch: m.branch, EnqueuedAt: m.entry.EnqueuedAt}
	if v := m.entry.Source.Version; v != nil {
		out.Part, out.ChangelogLine = v.Part.String(), v.ChangelogLine
	}
	return out
}

// waitingLine is a queue's line as a batch is chosen from it.
type waitingLine struct {
	// merges are the merges a batch may take, front first.
	merges []waitingMerge
	// ending are the merges a batch would land nothing of: ones the main branch
	// carries already, and ones that cannot be merged at all.
	ending []ids.WorkspaceID
	// coming are the merges in line a handover is still bringing to this daemon.
	coming []ids.WorkspaceID
	// held are the merges placed behind one no batch chosen now can put ahead of
	// them: it runs in a batch already, or cannot be taken itself.
	held []waitingMerge
	// passed names the merges in line, in no batch, that none can take now: one
	// parked or behind a failed one, one of a workspace not free here, and the held.
	passed []string
	// entries is the queue as it was read, and standing every merge on it.
	entries  []mergestate.MergeQueueEntry
	standing map[ids.WorkspaceID]bool
}

// batchBackInLine reports whether batch B, which stepped aside, waits in line whole,
// given the queue's stored ENTRIES: nothing of it is repaired or runs.
func batchBackInLine(b mergestate.QueueBatch, entries []mergestate.MergeQueueEntry) bool {
	return !slices.ContainsFunc(entries, func(e mergestate.MergeQueueEntry) bool {
		return b.Has(e.Workspace) && e.State != mergestate.MergeQueued
	})
}

// firstAlone is the first merge that can land without another, false for none.
func (l waitingLine) firstAlone() (waitingMerge, bool) {
	for _, m := range l.merges {
		if !m.entry.HeldBehind() {
			return m, true
		}
	}
	return waitingMerge{}, false
}

func (l waitingLine) names() []string {
	out := make([]string, 0, len(l.merges))
	for _, m := range l.merges {
		out = append(out, m.name)
	}
	return out
}

// listed are the merges with their parents, front first.
func (l waitingLine) listed() []string {
	out := make([]string, 0, len(l.merges))
	for _, m := range l.merges {
		out = append(out, m.listed())
	}
	return out
}

func (m waitingMerge) listed() string { return fmt.Sprintf("`%s` (%s)", m.name, m.lineage()) }

func (l waitingLine) told() []mergestate.BatchTold {
	out := make([]mergestate.BatchTold, 0, len(l.merges))
	for _, m := range l.merges {
		out = append(out, mergestate.BatchTold{Workspace: m.entry.Workspace, Name: m.name})
	}
	return out
}

// holdBack moves out of the merges a batch may take each one placed behind a merge
// that is neither among them nor in the batch INTO, nil for a new batch: whatever
// was chosen, it would be refused (chooseFrom).
func (l *waitingLine) holdBack(into *mergestate.QueueBatch) {
	for {
		takable := map[ids.WorkspaceID]bool{}
		for _, m := range l.merges {
			takable[m.entry.Workspace] = true
		}
		var kept []waitingMerge
		for _, m := range l.merges {
			if ahead := m.entry.WaitsOn; m.entry.HeldBehind() && !takable[ahead] && (into == nil || !into.Has(ahead)) {
				l.held = append(l.held, m)
				l.passed = append(l.passed, fmt.Sprintf("%s (lands only after %s)", m.name, m.entry.WaitsOnName))
				continue
			}
			kept = append(kept, m)
		}
		// ONE HELD BACK MAY HOLD ANOTHER, so it is read until none is.
		if len(kept) == len(l.merges) {
			return
		}
		l.merges = kept
	}
}

// waitingLine reads Q's line, and which of its merges a batch of MODE may take,
// INTO or a new one for nil: every one that waits, that no batch holds, and that is
// placed behind none the batch could not land first.
func (o *orchestrator) waitingLine(ctx context.Context, q checkedQueue, mode mergestate.QueueBatching, into *mergestate.QueueBatch) (waitingLine, error) {
	stored, err := o.deps.DB.MergeQueue(ctx, q.key)
	if err != nil {
		return waitingLine{}, err
	}
	out := waitingLine{entries: stored, standing: map[ids.WorkspaceID]bool{}}
	for _, entry := range stored {
		out.standing[entry.Workspace] = true
	}
	for _, entry := range inLine(stored) {
		if entry.State != mergestate.MergeQueued || mode.BatchOf(entry.Workspace) != nil || slices.Contains(mode.Ending, entry.Workspace) {
			continue
		}
		at, away := o.awayOf(entry)
		if away && o.stillComing(entry, at) {
			out.coming = append(out.coming, entry.Workspace)
			continue
		}
		if away || entry.Skipped() || entry.AheadFailed() {
			name, err := o.workspaceName(ctx, opBatching, entry.Workspace)
			if err != nil {
				return waitingLine{}, err
			}
			out.passed = append(out.passed, name)
			continue
		}
		landed, err := o.landedMember(ctx, q.key, mode, entry.Workspace)
		if err != nil {
			return waitingLine{}, err
		}
		if landed != nil {
			continue
		}
		m, ending, err := o.batchable(ctx, mode, entry)
		if err != nil {
			return waitingLine{}, err
		}
		if ending != "" {
			o.deps.Log.Global().Info(opBatching, "a merge only ends; no batch is to take it", dlog.Context{
				"repo": string(q.key), dlog.KeyWorkspaceID: string(entry.Workspace), "why": ending})
			out.ending = append(out.ending, entry.Workspace)
			continue
		}
		out.merges = append(out.merges, m)
	}
	out.holdBack(into)
	return out, nil
}

// stillComing reports whether the merge of ENTRY, which this daemon may not act on
// because of AT, is one a handover is still bringing here, rather than one an older
// daemon keeps or a suspension of this daemon's own holds.
func (o *orchestrator) stillComing(entry mergestate.MergeQueueEntry, at away) bool {
	if at.ws != entry.Workspace || o.holds(entry.Workspace) {
		return false
	}
	return at.suspendedBy == untakenHere || o.deps.Standing.MergesComing(entry.Workspace)
}

// batchable answers the merge of ENTRY as a batch would take it,
// or why it is ENDING: there is nothing of it to land, or no way to merge it. MODE
// says what its own commits stand on (mergestate.QueueBatching.Bases).
func (o *orchestrator) batchable(ctx context.Context, mode mergestate.QueueBatching, entry mergestate.MergeQueueEntry) (m waitingMerge, ending string, err error) {
	target, err := o.targetDirOf(ctx, entry.Workspace, entry.Source)
	if refusal := (*RefusalError)(nil); errors.As(err, &refusal) {
		return m, "it records no merge geometry", nil
	}
	if err != nil {
		return m, "", err
	}
	source := ""
	if entry.Source.Kind != mergestate.MergeSourceBranch {
		of := entry.Workspace
		if entry.Source.Kind == mergestate.MergeSourceWorkspace {
			of = entry.Source.Workspace
		}
		job, err := o.layoutFor(ctx, of)
		if err != nil {
			return m, "", err
		}
		source = job.Layout.SourceDir
	}
	branch, err := o.requestedBranch(ctx, entry.Workspace, entry.Source, source)
	if err != nil {
		return m, "", err
	}
	there, err := o.deps.Git.BranchExists(ctx, target, branch)
	if err != nil {
		return m, "", err
	}
	if !there {
		return m, "its branch is gone", nil
	}
	head, err := o.deps.Git.ResolveRef(ctx, target, branch)
	if err != nil {
		return m, "", err
	}
	tip, err := o.deps.Git.ResolveRef(ctx, target, "HEAD")
	if err != nil {
		return m, "", err
	}
	landed, err := o.deps.Git.IsAncestor(ctx, target, head, tip)
	if err != nil {
		return m, "", err
	}
	if landed {
		return m, "its target carries its branch already", nil
	}
	record, err := o.deps.DB.Workspace(ctx, entry.Workspace)
	if err != nil {
		return m, "", fmt.Errorf("merge: reading workspace %s, whose merge a batch may take: %w", entry.Workspace, err)
	}
	parent := ""
	if record.Parent != nil {
		if parent, err = o.workspaceName(ctx, opBatching, *record.Parent); err != nil {
			return m, "", err
		}
	}
	changed, err := o.ownRange(ctx, target, tip, head, mode.Bases[entry.Workspace])
	if err != nil {
		return m, "", err
	}
	paths, err := o.deps.Git.ChangedPaths(ctx, target, changed)
	if err != nil {
		return m, "", err
	}
	m = waitingMerge{entry: entry, name: record.Name, branch: branch, head: head, paths: paths, parent: parent}
	main, err := o.deps.Git.MainWorktree(ctx, target)
	if err != nil {
		return m, "", fmt.Errorf("merge: resolving the main worktree of %s's target %s: %w", entry.Workspace, target, err)
	}
	if !dirpath.Same(target, main) {
		m.target = target
	}
	return m, "", nil
}

// ownRange is the range of a branch's own changes, its HEAD judged against TIP in
// DIR: from the merge BASE says a batch left it standing on, when TIP lacks that
// one, and otherwise from where it left TIP's branch.
func (o *orchestrator) ownRange(ctx context.Context, dir, tip, head string, base mergestate.BatchBase) (string, error) {
	for _, commit := range []string{base.Next, base.Base} {
		if commit == "" {
			continue
		}
		under, err := o.deps.Git.IsAncestor(ctx, dir, commit, head)
		if err != nil {
			return "", err
		}
		if !under {
			continue
		}
		carried, err := o.deps.Git.IsAncestor(ctx, dir, commit, tip)
		if err != nil {
			return "", err
		}
		if carried {
			break
		}
		return commit + ".." + head, nil
	}
	return tip + "..." + head, nil
}

// batchBrief composes the request for a batch out of LINE: what joined the line
// since MODE's lead was last told, with what each merge does, what left it, and
// the names of everything that still waits. A lead told nothing yet, or whose
// conversation was compacted since, is told every merge as new.
func (o *orchestrator) batchBrief(ctx context.Context, q checkedQueue, line waitingLine, mode mergestate.QueueBatching) (string, error) {
	told := map[ids.WorkspaceID]bool{}
	for _, t := range mode.Told {
		told[t.Workspace] = true
	}
	var fresh, still, gone []string
	for _, m := range line.merges {
		if told[m.entry.Workspace] {
			still = append(still, m.listed())
			continue
		}
		said, err := o.describeMerge(ctx, m, line)
		if err != nil {
			return "", err
		}
		fresh = append(fresh, said)
	}
	for _, t := range mode.Told {
		if !line.standing[t.Workspace] {
			gone = append(gone, t.Name)
		}
	}
	ended := "None."
	if e := mode.Ended; e != nil {
		ended = fmt.Sprintf("%s: %s", strings.Join(e.Names, ", "), e.Why)
	}
	return o.deps.Briefs(BriefBatchChoose, map[string]string{
		"ended":   ended,
		"new":     cmp.Or(strings.Join(fresh, "\n"), "None."),
		"left":    cmp.Or(strings.Join(gone, ", "), "None."),
		"waiting": cmp.Or(strings.Join(still, ", "), "None."),
		"passed":  cmp.Or(strings.Join(line.passed, ", "), "None."),
		"must":    cmp.Or(strings.Join(o.mustTake(line, mode), "\n"), "- Nothing is required: take what lands best together."),
	})
}

// mustTake says what the next batch out of LINE has to hold, a line for each.
func (o *orchestrator) mustTake(line waitingLine, mode mergestate.QueueBatching) []string {
	var out []string
	var front []string
	for _, m := range line.merges {
		if m.entry.Source.Front {
			front = append(front, m.name)
		}
	}
	if len(front) > 0 && len(front) < len(line.merges) {
		out = append(out, "- These were placed at the front of the queue, so the batch takes no other merge while one of them is left out: "+strings.Join(front, ", ")+".")
	}
	if first, found := line.firstAlone(); found && mode.PassedOver[first.entry.Workspace] >= batchPassOverLimit {
		out = append(out, fmt.Sprintf("- `%s` was passed over at the front %d times, so the batch takes it.", first.name, mode.PassedOver[first.entry.Workspace]))
	}
	return out
}

// describeMerge is one merge of LINE as the lead is told of it: whose child it
// is, its size, the subsystems it changes, the merges it shares files with, and
// its workspace's summary.
func (o *orchestrator) describeMerge(ctx context.Context, m waitingMerge, line waitingLine) (string, error) {
	facts := []string{m.lineage(), fmt.Sprintf("%d files", len(m.paths))}
	if areas := areasOf(m.paths); len(areas) > 0 {
		facts = append(facts, "in "+strings.Join(areas, ", "))
	}
	if m.entry.Source.Front {
		facts = append(facts, "placed at the front")
	}
	if m.target != "" {
		facts = append(facts, "lands in "+m.target+", so it is a batch of its own")
	}
	if m.entry.HeldBehind() {
		facts = append(facts, "lands only after `"+m.entry.WaitsOnName+"`")
	}
	if shared := sharedWith(m, line.merges); shared != "" {
		facts = append(facts, "shares files with "+shared)
	}
	summary, found, err := o.deps.DB.WorkspaceSummaryOf(ctx, m.entry.Workspace)
	if err != nil {
		return "", fmt.Errorf("merge: reading the summary of %s: %w", m.name, err)
	}
	said := "no summary"
	if found {
		said = cmp.Or(strings.TrimSpace(summary.Long), strings.TrimSpace(summary.Short), said)
	}
	return fmt.Sprintf("- `%s` (%s): %s", m.name, strings.Join(facts, "; "), strings.Join(strings.Fields(said), " ")), nil
}

// areasOf names the subsystems PATHS change, the most changed first, up to five
// and how many more: each the directory a file is in, three levels deep at most
// (daemon/internal/merge, webapp/src/sidebar).
func areasOf(paths []string) []string {
	const depth, most = 3, 5
	count := map[string]int{}
	for _, p := range paths {
		dirs := strings.Split(path.Dir(p), "/")
		area := strings.Join(dirs[:min(len(dirs), depth)], "/")
		if area == "." {
			area = "the root"
		}
		count[area]++
	}
	out := make([]string, 0, len(count))
	for area := range count {
		out = append(out, area)
	}
	sort.Slice(out, func(i, j int) bool {
		if count[out[i]] != count[out[j]] {
			return count[out[i]] > count[out[j]]
		}
		return out[i] < out[j]
	})
	if len(out) > most {
		out = append(out[:most:most], fmt.Sprintf("%d more", len(out)-most))
	}
	return out
}

// sharedWith names the merges of LINE that change the most of the files M
// changes, up to five, each with how many: where a conflict is likeliest.
func sharedWith(m waitingMerge, line []waitingMerge) string {
	const most = 5
	mine := map[string]bool{}
	for _, p := range m.paths {
		mine[p] = true
	}
	type share struct {
		name string
		n    int
	}
	var shares []share
	for _, other := range line {
		if other.entry.Workspace == m.entry.Workspace {
			continue
		}
		n := 0
		for _, p := range other.paths {
			if mine[p] {
				n++
			}
		}
		if n > 0 {
			shares = append(shares, share{other.name, n})
		}
	}
	sort.SliceStable(shares, func(i, j int) bool { return shares[i].n > shares[j].n })
	var out []string
	for i := 0; i < len(shares) && i < most; i++ {
		out = append(out, fmt.Sprintf("`%s` (%d)", shares[i].name, shares[i].n))
	}
	return strings.Join(out, ", ")
}

// ChooseBatch implements Orchestrator.
//
// THE BATCH'S MEDIATOR IS MADE BEFORE THE BATCH IS RECORDED (makeMediator), so no
// batch stands without one, and is taken back when the batch is not taken after all.
func (o *orchestrator) ChooseBatch(ctx context.Context, ws ids.WorkspaceID, names []string, name, why string) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "merges": strings.Join(names, ","), "name": name, "why": why}
	return o.asBatchLead(ws, false, fields, func(ctx context.Context, q checkedQueue) error {
		defer o.mediatorLocks.Lock(q.key)()
		mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
		if err != nil {
			return err
		}
		if !mode.Enabled || mode.Request == nil {
			return refuseBatch(ws, BatchRefusal{NotAsked: true})
		}
		line, err := o.waitingLine(ctx, q, mode, nil)
		if err != nil {
			return err
		}
		if !batchesShort(mode, line.entries) {
			return refuseBatch(ws, BatchRefusal{NotAsked: true})
		}
		chosen, wrong := chooseFrom(line, mode, nil, names)
		if len(wrong) > 0 {
			return refuseBatch(ws, BatchRefusal{Merges: wrong})
		}
		members := make([]mergestate.BatchMember, 0, len(chosen))
		for _, m := range chosen {
			members = append(members, m.member())
		}
		mediator, err := o.makeMediator(ctx, q, ws, name, fields)
		if err != nil {
			return err
		}
		_, err = o.updateBatching(ctx, q.key, func(m *mergestate.QueueBatching) error {
			// THE QUEUE MAY WANT NONE ANY MORE since the read above.
			if !m.Enabled || m.Request == nil || !batchesShort(*m, line.entries) {
				return refuseBatch(ws, BatchRefusal{NotAsked: true})
			}
			m.Request, m.Ended, m.Making = nil, nil, nil
			m.Mediators = append(m.Mediators, mediator)
			batch := mergestate.QueueBatch{Members: members, Why: why, Mediator: mediator, Name: name, ChosenAt: o.deps.Now(), Target: chosen[0].target}
			if first, found := line.firstAlone(); found && !batch.Has(first.entry.Workspace) {
				if m.PassedOver == nil {
					m.PassedOver = map[ids.WorkspaceID]int{}
				}
				m.PassedOver[first.entry.Workspace]++
			}
			// IT GOES BEHIND WHAT STANDS READY, and takes the head when nothing does.
			if m.Batch == nil && len(waitingBatches(*m, line.entries)) == 0 {
				m.Batch = &batch
			} else {
				m.Repairing = append(m.Repairing, batch)
			}
			return nil
		})
		if err != nil {
			return errors.Join(err, o.undoMediator(ctx, q.key, mediator, fields))
		}
		o.deps.Log.Global().Info(opBatching, "the merge queue lead chose the next batch", withField(withField(fields, "repo", string(q.key)), "mediator", string(mediator)))
		o.kick(q.key)
		return nil
	})
}

// chooseFrom answers the merges of LINE that NAMES chooses, in its order, or
// every one it got WRONG: a name no merge a batch may take has, one given twice,
// one put ahead of the merge it lands after, and one left out that MODE or the
// line requires. They are chosen for a new batch, or to go behind those of the
// batch INTO, which owes nothing to a merge passed over.
func chooseFrom(line waitingLine, mode mergestate.QueueBatching, into *mergestate.QueueBatch, names []string) (chosen []waitingMerge, wrong []RefusedBatchMerge) {
	at := map[string]waitingMerge{}
	for _, m := range line.merges {
		at[m.name] = m
	}
	if len(names) == 0 {
		return nil, []RefusedBatchMerge{{Why: "a batch has at least one merge"}}
	}
	taken := map[ids.WorkspaceID]bool{}
	if into != nil {
		for _, member := range into.Members {
			taken[member.Workspace] = true
		}
	}
	ordinary := ""
	for _, name := range names {
		m, found := at[name]
		held := slices.IndexFunc(line.held, func(h waitingMerge) bool { return h.name == name })
		switch {
		case held >= 0:
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: fmt.Sprintf("it lands only after %s, which this batch cannot land ahead of it", line.held[held].entry.WaitsOnName)})
			continue
		case !found:
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: "no merge a batch can take waits under this name", Closest: closestNames(name, line.names())})
			continue
		case taken[m.entry.Workspace]:
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: "it is named twice"})
			continue
		case m.target != "" && (into != nil || len(names) > 1):
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: "it does not land on the main branch, so it is a batch of its own"})
		case m.entry.HeldBehind() && !taken[m.entry.WaitsOn]:
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: fmt.Sprintf("it lands only after %s, which must come before it in the batch", m.entry.WaitsOnName)})
		}
		if !m.entry.Source.Front && ordinary == "" {
			ordinary = name
		}
		taken[m.entry.Workspace] = true
		chosen = append(chosen, m)
	}
	if ordinary != "" {
		for _, m := range line.merges {
			if m.entry.Source.Front && !taken[m.entry.Workspace] {
				wrong = append(wrong, RefusedBatchMerge{Name: m.name, Why: fmt.Sprintf("it was placed at the front of the queue, so it comes before %s, which was not", ordinary)})
			}
		}
	}
	if first, found := line.firstAlone(); into == nil && found && !taken[first.entry.Workspace] && mode.PassedOver[first.entry.Workspace] >= batchPassOverLimit {
		wrong = append(wrong, RefusedBatchMerge{Name: first.name, Why: fmt.Sprintf("it was passed over at the front of the line %d times, so this batch must take it", mode.PassedOver[first.entry.Workspace])})
	}
	return chosen, wrong
}

// AddToBatch implements Orchestrator.
//
// ONLY A BATCH WHOSE TESTS NEVER BEGAN takes more merges, at the head or behind it:
// what it has brought in stands, and no test run is thrown away for them.
func (o *orchestrator) AddToBatch(ctx context.Context, ws ids.WorkspaceID, batch string, names []string, why string) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "batch": batch, "merges": strings.Join(names, ","), "why": why}
	return o.asBatchLead(ws, false, fields, func(ctx context.Context, q checkedQueue) error {
		mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
		if err != nil {
			return err
		}
		if closed := closedToMerges(mode, batch); closed != "" {
			return refuseBatch(ws, BatchRefusal{Closed: closed})
		}
		line, err := o.waitingLine(ctx, q, mode, batchNamed(&mode, batch))
		if err != nil {
			return err
		}
		chosen, wrong := chooseFrom(line, mode, batchNamed(&mode, batch), names)
		if len(wrong) > 0 {
			return refuseBatch(ws, BatchRefusal{Merges: wrong})
		}
		_, err = o.updateBatching(ctx, q.key, func(m *mergestate.QueueBatching) error {
			// ITS TESTS MAY HAVE BEGUN since the read above.
			if closed := closedToMerges(*m, batch); closed != "" {
				return refuseBatch(ws, BatchRefusal{Closed: closed})
			}
			into := batchNamed(m, batch)
			for _, merge := range chosen {
				if m.BatchOf(merge.entry.Workspace) == nil {
					into.Members = append(into.Members, merge.member())
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		o.deps.Log.Global().Info(opBatching, "the merge queue lead added merges to a batch", withField(fields, "repo", string(q.key)))
		o.kick(q.key)
		return nil
	})
}

// closedToMerges says why the batch called NAME takes no more merges in MODE, empty
// when it does.
func closedToMerges(mode mergestate.QueueBatching, name string) string {
	if !mode.Enabled || mode.Batch == nil && len(mode.Repairing) == 0 {
		return "the queue has no batch"
	}
	batch := batchNamed(&mode, name)
	switch {
	case batch == nil:
		var names []string
		if mode.Batch != nil {
			names = append(names, cmp.Or(mode.Batch.Name, "one without a name"))
		}
		for _, b := range mode.Repairing {
			names = append(names, cmp.Or(b.Name, "one without a name"))
		}
		return "no batch of the queue has this name; its batches are " + strings.Join(names, ", ")
	case batch.Target != "":
		return "it does not land on the main branch, so it is a batch of its own"
	case batch.Tested || batch.Repaired:
		return "its tests have begun"
	}
	return ""
}

// asBatchLead runs ACT for lead WS on its queue, in the deploy checks' lifetime:
// the request comes from the lead's own session, whose end would cut it. Any
// workspace but a repository's merge queue lead is refused, or, with MEDIATORS, but
// one and the mediator of a batch; a refusal or a failure is recorded with FIELDS.
func (o *orchestrator) asBatchLead(ws ids.WorkspaceID, mediators bool, fields dlog.Context, act func(ctx context.Context, q checkedQueue) error) error {
	log := o.deps.Log.Global()
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		log.Info(opBatching, deployCheckNotRun, fields)
		return errDeployCheckStopped
	}
	defer leave()
	repo, isLead, err := o.queueOfLead(life, workspacestate.SpaceMergeQueue, ws)
	if err == nil && !isLead && mediators {
		repo, isLead, err = o.mediates(life, ws)
	}
	var q checkedQueue
	if err == nil && isLead {
		q, isLead, err = o.checkedQueueOf(life, repo)
	}
	if err == nil && !isLead {
		err = refuse(ArmNotMergeQueueLead, ws, "this workspace is no repository's merge queue lead")
	}
	if err == nil {
		err = act(life, q)
	}
	if refusal := (*RefusalError)(nil); errors.As(err, &refusal) {
		log.Info(opBatching, "refused the word of a workspace on a batch", withField(withField(fields, "arm", refusal.Arm), "reason", refusal.Reason))
		return err
	}
	if err != nil {
		log.Error(opBatching, "the word of the merge queue lead on a batch could not be taken", withField(fields, "error", err.Error()))
	}
	return err
}
