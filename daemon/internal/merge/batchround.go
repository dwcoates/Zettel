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

	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/wsm"
)

// THE NEXT BATCH'S ROUND: the daemon sorts out what waits in line, asks the
// merge queue lead which merges come next, and puts the batch it chose in the
// lead's worktree. One round runs per repository at a time, in the deploy
// checks' lifetime, and only in the daemon that serves the lead.
//
// AN ANSWER IS ALWAYS HAD. A turn that ends with no batch is asked once more,
// and a lead that still chose none, or that ran past batchChoiceBound, is not
// waited for: the first merge waiting lands in a batch of its own, recorded at
// WARN.
//
// A CUT ROUND IS TAKEN UP WHERE IT STOOD: the request and the batch are recorded
// before anything acts on them (wsm.QueueBatching).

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
func (o *orchestrator) startBatchRound(repo wsm.RepoKey) {
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		o.deps.Log.Global().Info(opBatching, deployCheckNotRun, dlog.Context{"repo": string(repo)})
		return
	}
	o.mu.Lock()
	if running := o.batchRounds[repo]; running != nil {
		running.again = true
		o.mu.Unlock()
		leave()
		return
	}
	round := &batchRound{}
	o.batchRounds[repo] = round
	o.mu.Unlock()
	run := func() {
		defer leave()
		for {
			o.nextBatch(life, repo)
			o.mu.Lock()
			if !round.again || life.Err() != nil {
				delete(o.batchRounds, repo)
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
func (o *orchestrator) nextBatch(ctx context.Context, repo wsm.RepoKey) {
	fields := dlog.Context{"repo": string(repo)}
	if err := o.runBatchRound(ctx, repo, fields); err != nil {
		o.deployCheckFailedUnder(ctx, opBatching, fields, logsite.Msg("the queue's next batch could not be made; the queue's next change tries again"), err)
	}
}

// runBatchRound takes REPO's queue to its next batch.
func (o *orchestrator) runBatchRound(ctx context.Context, repo wsm.RepoKey, fields dlog.Context) error {
	log := o.deps.Log.Global()
	held, err := o.queueHeld(ctx, repo)
	if err != nil || held {
		return err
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
		_, err := o.updateBatching(ctx, repo, func(m *wsm.QueueBatching) error { *m = wsm.QueueBatching{}; return nil })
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
	line, err := o.waitingLine(ctx, q, mode)
	if err != nil {
		return err
	}
	// A BATCH CHOSEN AND NOT LANDED GOES ON, whatever joined the line since. One
	// marked started with no finish of the lead's behind it lost its finish with
	// the lead's workspace, and starts over.
	if mode.Batch != nil && !mode.Batch.Landed() {
		if mode.Batch.Dissolving != "" {
			return o.batchDissolved(ctx, repo, fields)
		}
		return o.startBatch(ctx, q, fields)
	}
	// THE ORDINARY PATH GOES FIRST: a round asked for before the merges set aside
	// for it were recorded runs again after, and would otherwise suspend the one
	// just admitted (2026-12-25). The last of them to leave asks for the next.
	if line.ordinary {
		log.Debug(opBatching, "the queue's ordinary path has a merge to run; the next batch waits for it", fields)
		o.kick(repo)
		return nil
	}
	if len(line.direct) > 0 || mode.Batch != nil {
		// WHAT IS LEFT OF A LANDED BATCH (a merge parked at its cold gate) takes
		// the ordinary path once it can, beside what never needed a batch.
		if _, err := o.updateBatching(ctx, repo, func(m *wsm.QueueBatching) error {
			for _, ws := range line.direct {
				if !slices.Contains(m.Direct, ws) {
					m.Direct = append(m.Direct, ws)
				}
			}
			if m.Batch.Landed() {
				for _, member := range m.Batch.Members {
					if line.standing[member.Workspace] && !slices.Contains(m.Direct, member.Workspace) {
						m.Direct = append(m.Direct, member.Workspace)
					}
				}
				m.Batch = nil
			}
			m.Prune(func(ws ids.WorkspaceID) bool { return line.standing[ws] })
			return nil
		}); err != nil {
			return err
		}
	}
	if len(line.direct) > 0 {
		log.Info(opBatching, "merges need no batch; they take the queue's ordinary path before the next batch is chosen", withField(fields, "merges", ids.Strings(line.direct)))
		o.kick(repo)
		return nil
	}
	first, any := line.firstAlone()
	switch {
	case !any:
		log.Debug(opBatching, "no merge waits that a batch could take", fields)
		return nil
	case len(line.merges) == 1:
		return o.batchOfOne(ctx, q, first, "it is the only merge waiting", dlog.LevelInfo, fields)
	}
	for _, m := range line.merges {
		if slices.Contains(mode.Alone, m.entry.Workspace) && !m.entry.HeldBehind() {
			return o.batchOfOne(ctx, q, m, "the batch it was in was taken apart, so it lands on its own", dlog.LevelInfo, fields)
		}
	}
	return o.askForBatch(ctx, q, line, first, fields)
}

// batchOfOne makes merge M a batch of its own, because WHY, recorded at LEVEL,
// and starts it.
func (o *orchestrator) batchOfOne(ctx context.Context, q checkedQueue, m waitingMerge, why string, level string, fields dlog.Context) error {
	if _, err := o.updateBatching(ctx, q.key, func(mode *wsm.QueueBatching) error {
		mode.Request = nil
		if mode.Batch == nil {
			mode.Batch = &wsm.QueueBatch{Members: []wsm.BatchMember{m.member()}, Why: why, ChosenAt: o.deps.Now()}
		}
		return nil
	}); err != nil {
		return err
	}
	o.deps.Log.Global().Log(level, opBatching, logsite.Msg("the daemon made a batch of one merge itself"), withField(withField(fields, "merge", m.name), "why", why))
	return o.startBatch(ctx, q, fields)
}

// askForBatch has the lead choose the next batch out of LINE and starts it, or a
// batch of FIRST when it chose none.
func (o *orchestrator) askForBatch(ctx context.Context, q checkedQueue, line waitingLine, first waitingMerge, fields dlog.Context) error {
	log := o.deps.Log.Global()
	undecided := ""
	for undecided == "" {
		closed, inTime, err := o.awaitBatchChoice(ctx, q, line, fields)
		if err != nil {
			return err
		}
		mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
		switch {
		case err != nil:
			return err
		case !mode.Enabled:
			return nil
		case mode.Batch != nil:
			// A QUEUE PAUSED WHILE THE LEAD CHOSE keeps the batch, which its
			// resume's round starts.
			held, err := o.queueHeld(ctx, q.key)
			if err != nil || held {
				return err
			}
			return o.startBatch(ctx, q, fields)
		case mode.Request == nil:
			return fmt.Errorf("merge: the request for a batch of %s was withdrawn with none chosen", q.key)
		case !inTime:
			undecided = "the merge queue lead did not choose a batch in time"
		case closed == wsm.CloseKilled:
			undecided = "the turn asking the merge queue lead for a batch was interrupted"
		case mode.Request.Reminded:
			undecided = "the merge queue lead chose no batch, asked twice"
		default:
			log.Info(opBatching, "the merge queue lead's turn ended with no batch chosen; it is asked once more", fields)
			if err := o.remindOfBatch(ctx, q, line, fields); err != nil {
				return err
			}
		}
	}
	return o.batchOfOne(ctx, q, first, undecided, dlog.LevelWarn, fields)
}

// awaitBatchChoice waits for the turn the standing request was given as, asking
// first when none stands, and answers how it ended and whether it did so within
// batchChoiceBound.
func (o *orchestrator) awaitBatchChoice(ctx context.Context, q checkedQueue, line waitingLine, fields dlog.Context) (wsm.TurnClose, bool, error) {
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
	if mode.Request != nil {
		turn, asked = mode.Request.Turn, mode.Request.AskedAt
	}
	bounded, cancel := context.WithTimeout(ctx, o.batchChoiceBound)
	defer cancel()
	var closed wsm.TurnClose
	if turn == "" {
		// THE LEAD'S OWN TURN IS WAITED OUT FIRST, unbounded: a turn the user
		// drives, or a check's, is no delay of the answer's.
		if err := o.awaitLeadFree(ctx, lead.ws); err != nil {
			return 0, false, err
		}
		if turn, err = o.askLead(ctx, q, lead.ws, brief, line, false); err != nil {
			return 0, false, err
		}
		cancel()
		bounded, cancel = context.WithTimeout(ctx, o.batchChoiceBound)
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

// awaitLeadFree waits for every turn WS runs now to end.
func (o *orchestrator) awaitLeadFree(ctx context.Context, ws ids.WorkspaceID) error {
	open, err := o.deps.DB.OpenTurns(ctx, ws)
	if err != nil {
		return err
	}
	for _, turn := range open {
		if _, err := o.deps.AwaitTurnEnd(ctx, ws, turn.ID); err != nil {
			return err
		}
	}
	return nil
}

// askLead submits BRIEF to lead WS as a request for a batch out of LINE, recorded
// before it is submitted. REMINDED marks the second asking.
func (o *orchestrator) askLead(ctx context.Context, q checkedQueue, ws ids.WorkspaceID, brief string, line waitingLine, reminded bool) (ids.TurnID, error) {
	turn, _, _, err := o.submitMarkedTurn(ctx, ws, brief, conversationv1.PromptOrigin_PROMPT_ORIGIN_DEPLOY_MEDIATION, func(turn ids.TurnID) (bool, error) {
		_, err := o.updateBatching(ctx, q.key, func(m *wsm.QueueBatching) error {
			m.Request = &wsm.BatchRequest{Turn: turn, AskedAt: o.deps.Now(), Reminded: reminded}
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
func (o *orchestrator) forgetTold(ctx context.Context, repo wsm.RepoKey, fields dlog.Context) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err == nil && len(mode.Told) == 0 {
		return
	}
	if err == nil {
		_, err = o.updateBatching(ctx, repo, func(m *wsm.QueueBatching) error { m.Told = nil; return nil })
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
	entry        wsm.MergeQueueEntry
	name, branch string
	head         string
	paths        []string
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
func (m waitingMerge) member() wsm.BatchMember {
	out := wsm.BatchMember{Workspace: m.entry.Workspace, Name: m.name, Branch: m.branch, EnqueuedAt: m.entry.EnqueuedAt}
	if v := m.entry.Source.Version; v != nil {
		out.Part, out.ChangelogLine = v.Part.String(), v.ChangelogLine
	}
	return out
}

// waitingLine is a queue's line as a batch is chosen from it.
type waitingLine struct {
	// merges are the merges a batch may take, front first.
	merges []waitingMerge
	// direct are the ones the ordinary path takes, not noted as such before.
	direct []ids.WorkspaceID
	// ordinary is whether the ordinary path runs a merge, or has one to admit.
	ordinary bool
	// standing holds every merge in line, a parked one included.
	standing map[ids.WorkspaceID]bool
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

func (l waitingLine) told() []wsm.BatchTold {
	out := make([]wsm.BatchTold, 0, len(l.merges))
	for _, m := range l.merges {
		out = append(out, wsm.BatchTold{Workspace: m.entry.Workspace, Name: m.name})
	}
	return out
}

// waitingLine reads Q's line and sorts the merges a batch may take from the ones
// that need none.
func (o *orchestrator) waitingLine(ctx context.Context, q checkedQueue, mode wsm.QueueBatching) (waitingLine, error) {
	stored, err := o.deps.DB.MergeQueue(ctx, q.key)
	if err != nil {
		return waitingLine{}, err
	}
	root, err := o.deps.Git.MainWorktree(ctx, q.repository.Dir)
	if err != nil {
		return waitingLine{}, err
	}
	tip, err := o.deps.Git.ResolveRef(ctx, root, "HEAD")
	if err != nil {
		return waitingLine{}, err
	}
	out := waitingLine{standing: map[ids.WorkspaceID]bool{}}
	_, out.ordinary, _ = nextInLine(batchAdmissible(mode, stored), o.awayOf)
	for _, entry := range inLine(stored) {
		out.ordinary = out.ordinary || entry.State == wsm.MergeAdmitted
		out.standing[entry.Workspace] = true
		if entry.State != wsm.MergeQueued || entry.Skipped() || entry.AheadFailed() || slices.Contains(mode.Direct, entry.Workspace) {
			continue
		}
		if _, away := o.awayOf(entry); away {
			continue
		}
		m, why, err := o.batchable(ctx, root, tip, entry)
		if err != nil {
			return waitingLine{}, err
		}
		if why != "" {
			o.deps.Log.Global().Info(opBatching, "a merge is left to the queue's ordinary path", dlog.Context{
				"repo": string(q.key), dlog.KeyWorkspaceID: string(entry.Workspace), "why": why})
			out.direct = append(out.direct, entry.Workspace)
			continue
		}
		out.merges = append(out.merges, m)
	}
	return out, nil
}

// batchable answers the merge of ENTRY as a batch would take it onto the main
// branch checked out in ROOT at TIP, or WHY it takes the ordinary path instead: a
// batch runs one suite and one landing for all of its merges, so a merge that
// asks for anything else, or needs neither, is not one of them.
func (o *orchestrator) batchable(ctx context.Context, root, tip string, entry wsm.MergeQueueEntry) (m waitingMerge, why string, err error) {
	of := entry.Workspace
	switch {
	case entry.Source.Kind == wsm.MergeSourceWorkspace:
		of = entry.Source.Workspace
	case entry.Source.Kind != wsm.MergeSourceOwnBranch:
		return m, "it lands a branch no workspace holds", nil
	case entry.Source.ProfileGate:
		return m, "its own test gate is to be profiled", nil
	case entry.Resolved != nil:
		return m, "its rebase is resolved already and stands in its worktree", nil
	}
	job, err := o.layoutFor(ctx, of)
	if refusal := (*RefusalError)(nil); errors.As(err, &refusal) {
		return m, "it records no merge geometry", nil
	}
	if err != nil {
		return m, "", err
	}
	target, err := o.deps.Git.MainWorktree(ctx, job.Layout.TargetDir)
	if err != nil {
		return m, "", err
	}
	switch {
	case path.Clean(job.Layout.TargetDir) != path.Clean(target) || path.Clean(target) != path.Clean(root):
		return m, "it does not land on the main branch", nil
	case !job.Hooks.Empty():
		return m, "it has deploy hooks of its own", nil
	}
	branch, err := o.requestedBranch(ctx, entry.Workspace, entry.Source, job.Layout.SourceDir)
	if err != nil {
		return m, "", err
	}
	there, err := o.deps.Git.BranchExists(ctx, root, branch)
	if err != nil {
		return m, "", err
	}
	if !there {
		return m, "its branch is gone", nil
	}
	head, err := o.deps.Git.ResolveRef(ctx, root, branch)
	if err != nil {
		return m, "", err
	}
	landed, err := o.deps.Git.IsAncestor(ctx, root, head, tip)
	if err != nil {
		return m, "", err
	}
	if landed {
		return m, "its branch is on the main branch already", nil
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
	paths, err := o.deps.Git.ChangedPaths(ctx, root, tip+"..."+head)
	if err != nil {
		return m, "", err
	}
	return waitingMerge{entry: entry, name: record.Name, branch: branch, head: head, paths: paths, parent: parent}, "", nil
}

// batchBrief composes the request for a batch out of LINE: what joined the line
// since MODE's lead was last told, with what each merge does, what left it, and
// the names of everything that still waits. A lead told nothing yet, or whose
// conversation was compacted since, is told every merge as new.
func (o *orchestrator) batchBrief(ctx context.Context, q checkedQueue, line waitingLine, mode wsm.QueueBatching) (string, error) {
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
		if !slices.ContainsFunc(line.merges, func(m waitingMerge) bool { return m.entry.Workspace == t.Workspace }) {
			gone = append(gone, t.Name)
		}
	}
	return o.deps.Briefs(BriefBatchChoose, map[string]string{
		"new":     cmp.Or(strings.Join(fresh, "\n"), "None."),
		"left":    cmp.Or(strings.Join(gone, ", "), "None."),
		"waiting": cmp.Or(strings.Join(still, ", "), "None."),
		"must":    cmp.Or(strings.Join(o.mustTake(line, mode), "\n"), "- Nothing is required: take what lands best together."),
	})
}

// mustTake says what the next batch out of LINE has to hold, a line for each.
func (o *orchestrator) mustTake(line waitingLine, mode wsm.QueueBatching) []string {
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
func (o *orchestrator) ChooseBatch(ctx context.Context, ws ids.WorkspaceID, names []string, why string) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "merges": strings.Join(names, ","), "why": why}
	return o.asBatchLead(ws, fields, func(ctx context.Context, q checkedQueue) error {
		mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
		if err != nil {
			return err
		}
		if !mode.Enabled || mode.Request == nil || mode.Batch != nil {
			return refuseBatch(ws, BatchRefusal{NotAsked: true})
		}
		line, err := o.waitingLine(ctx, q, mode)
		if err != nil {
			return err
		}
		chosen, wrong := chooseFrom(line, mode, names)
		if len(wrong) > 0 {
			return refuseBatch(ws, BatchRefusal{Merges: wrong})
		}
		members := make([]wsm.BatchMember, 0, len(chosen))
		for _, m := range chosen {
			members = append(members, m.member())
		}
		_, err = o.updateBatching(ctx, q.key, func(m *wsm.QueueBatching) error {
			// THE TIME TO ANSWER MAY HAVE PASSED since the read above.
			if !m.Enabled || m.Request == nil || m.Batch != nil {
				return refuseBatch(ws, BatchRefusal{NotAsked: true})
			}
			m.Request = nil
			m.Batch = &wsm.QueueBatch{Members: members, Why: why, ByLead: true, ChosenAt: o.deps.Now()}
			if first, found := line.firstAlone(); found && !m.Batch.Has(first.entry.Workspace) {
				if m.PassedOver == nil {
					m.PassedOver = map[ids.WorkspaceID]int{}
				}
				m.PassedOver[first.entry.Workspace]++
			}
			return nil
		})
		if err != nil {
			return err
		}
		o.deps.Log.Global().Info(opBatching, "the merge queue lead chose the next batch", withField(fields, "repo", string(q.key)))
		return nil
	})
}

// chooseFrom answers the merges of LINE that NAMES chooses, in its order, or
// every one it got WRONG: a name no merge a batch may take has, one given twice,
// one put ahead of the merge it lands after, and one left out that MODE or the
// line requires.
func chooseFrom(line waitingLine, mode wsm.QueueBatching, names []string) (chosen []waitingMerge, wrong []RefusedBatchMerge) {
	at := map[string]waitingMerge{}
	for _, m := range line.merges {
		at[m.name] = m
	}
	taken := map[ids.WorkspaceID]bool{}
	ordinary := ""
	for _, name := range names {
		m, found := at[name]
		switch {
		case !found:
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: "no merge a batch can take waits under this name", Closest: closestNames(name, line.names())})
			continue
		case taken[m.entry.Workspace]:
			wrong = append(wrong, RefusedBatchMerge{Name: name, Why: "it is named twice"})
			continue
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
	if first, found := line.firstAlone(); found && !taken[first.entry.Workspace] && mode.PassedOver[first.entry.Workspace] >= batchPassOverLimit {
		wrong = append(wrong, RefusedBatchMerge{Name: first.name, Why: fmt.Sprintf("it was passed over at the front of the line %d times, so this batch must take it", mode.PassedOver[first.entry.Workspace])})
	}
	return chosen, wrong
}

// asBatchLead runs ACT for lead WS on its queue, in the deploy checks' lifetime:
// the request comes from the lead's own session, whose end would cut it. Any
// workspace but a repository's merge queue lead is refused, and a refusal or a
// failure is recorded with FIELDS.
func (o *orchestrator) asBatchLead(ws ids.WorkspaceID, fields dlog.Context, act func(ctx context.Context, q checkedQueue) error) error {
	log := o.deps.Log.Global()
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		log.Info(opBatching, deployCheckNotRun, fields)
		return errDeployCheckStopped
	}
	defer leave()
	repo, isLead, err := o.queueOfLead(life, wsm.SpaceMergeQueue, ws)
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
