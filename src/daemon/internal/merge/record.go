package merge

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/mergerecord"
	"zettel/daemon/internal/state/mergestate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// THIS FILE IS THE ONLY WRITER OF MERGE RECORDS (internal/mergerecord). Every
// composition of a workspace's facts passes through surface, which records it
// here before any surface is handed it, so a surface never draws a step the
// record lacks, and a step is recorded before its work starts (setStep
// publishes before it returns).

const opRecord = "daemon.merge.record"

// recorder is the records this daemon writes, cached from the store.
type recorder struct {
	mu sync.Mutex
	// histories are the records loaded or begun here, by id.
	histories map[string]mergerecord.History
	// of is each workspace's record.
	of map[ids.WorkspaceID]string
	// states is each workspace's last recorded facts' state, which says whether
	// another merge of a batch is still being worked on.
	states map[ids.WorkspaceID]string
	// deploying marks the records whose landing waits for its deploy to end.
	deploying map[string]bool
	// loaded says the store's live records were read.
	loaded bool
}

func newRecorder() *recorder {
	return &recorder{
		histories: map[string]mergerecord.History{},
		of:        map[ids.WorkspaceID]string{},
		states:    map[ids.WorkspaceID]string{},
		deploying: map[string]bool{},
	}
}

// startsAMerge reports whether a record begun at STEP saw its merge from the
// start.
func startsAMerge(step mergefacts.MergeStep) bool {
	switch step {
	case mergefacts.StepAwaitingFree, mergefacts.StepEnqueued, mergefacts.StepFinishing,
		mergefacts.StepGithubMergeQueue, mergefacts.StepTestingFix:
		return true
	}
	return false
}

// recordOf is the record WS draws as it stands, nil when it has none. It
// writes nothing: the facts' composition is what records (recordFacts).
func (o *orchestrator) recordOf(ws ids.WorkspaceID) *frontendv1.MergeRecord {
	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.of[ws]
	if !ok {
		return nil
	}
	return mergerecord.Project(id, r.histories[id])
}

// recordFacts records what FACTS, WS's composed facts, say of its merge, and
// answers the record to draw, nil when WS has none.
func (o *orchestrator) recordFacts(ctx context.Context, ws ids.WorkspaceID, facts MergeFacts) *frontendv1.MergeRecord {
	batch := o.batchOfWorkspace(ws)
	lease, keyed := o.leaseOf(ws)

	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	o.loadRecordsLocked(ctx)
	// A LEAD'S LANDING IS WRITTEN BY ITS OWN STEPS ALONE (leadrecord.go): the
	// finish its facts are composed of says less than its record does.
	if id := r.of[ws]; r.liveLandingLocked(id) {
		r.states[ws] = facts.State
		return mergerecord.Project(id, r.histories[id])
	}
	switch facts.State {
	case StateQueued, StateMerging:
		id := r.of[ws]
		switch {
		case batch != nil:
			id = string(batch.ledger())
		case id == "" || r.histories[id].Ended() || r.histories[id].Mediator() != nil:
			if keyed {
				id = string(lease)
			} else {
				id = fmt.Sprintf("record-%s-%d", ws, o.deps.Now().UnixMilli())
			}
		}
		// A MERGE OF A BATCH WHOSE RECORD ENDED stands in line only to conclude
		// (its batch landed and deployed first), and its record stands.
		if batch != nil && facts.Step.RecordStep() == mergerecord.StepWaiting && r.histories[id].Ended() && r.histories[id].Has(string(ws)) {
			r.of[ws] = id
			break
		}
		id = r.openLocked(id)
		o.moveRecordLocked(ctx, ws, id)
		o.recordLiveLocked(ctx, id, ws, facts, batch)
	case StateFailed, StateMerged:
		o.recordTerminalLocked(ctx, ws, facts)
	}
	r.states[ws] = facts.State
	id, ok := r.of[ws]
	if !ok {
		return nil
	}
	return mergerecord.Project(id, r.histories[id])
}

// liveLandingLocked reports whether record ID is a lead's landing under way.
func (r *recorder) liveLandingLocked(id string) bool {
	return strings.HasPrefix(id, landingRecordPrefix) && r.histories[id].Current() != "" && !r.histories[id].Ended()
}

// openLocked is ID, or its first successor whose record has not ended: a merge
// that goes on after its record ended (a merge requeued under its ledger) begins
// a record of its own.
func (r *recorder) openLocked(id string) string {
	base, _, _ := strings.Cut(id, "~")
	out := id
	for n := 2; r.histories[out].Ended(); n++ {
		out = fmt.Sprintf("%s~%d", base, n)
	}
	return out
}

// moveRecordLocked has WS's merge stand in record ID, ending the record it
// leaves when no other merge is in it.
func (o *orchestrator) moveRecordLocked(ctx context.Context, ws ids.WorkspaceID, id string) {
	r := o.records
	from, had := r.of[ws]
	r.of[ws] = id
	if !had || from == id {
		return
	}
	if len(r.histories[from].Members()) == 1 {
		o.appendLocked(ctx, from, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.End(mergerecord.ResultAbandoned, o.deps.Now().UnixMilli())
		})
	}
}

// recordLiveLocked records WS's merge, in line or being worked on.
func (o *orchestrator) recordLiveLocked(ctx context.Context, id string, ws ids.WorkspaceID, facts MergeFacts, batch *batchBubble) {
	r := o.records
	now := o.deps.Now().UnixMilli()
	fresh := r.histories[id].Current() == ""
	if !r.histories[id].Has(string(ws)) {
		queued := facts.QueuedAt.UnixMilli()
		if facts.QueuedAt.IsZero() {
			queued = now
		}
		member := o.recordMember(ctx, ws)
		member.QueuedMS = queued
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) { return h.Join(member, now) })
	}
	if batch != nil && r.histories[id].Mediator() == nil {
		mediator := o.recordMember(ctx, batch.ws())
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) { return h.Mediate(mediator, now) })
		r.of[batch.ws()] = id
	}
	// A MERGE OF A BATCH STANDING IN LINE MOVES NOTHING: it stands in line
	// between its own run and the run of the merge that lands the batch, while
	// the batch is worked on.
	moves := facts.State == StateMerging || fresh || batch == nil
	if moves {
		step := facts.Step.RecordStep()
		// ONLY A CONFLICT IS ONE WORKSPACE'S ALONE: every other step of a batch
		// covers its merges together.
		owner := ""
		if step == mergerecord.StepResolvingConflicts {
			owner = string(ws)
		}
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) {
			e, ok := h.Enter(step, owner, now)
			e.Partial = ok && fresh && !startsAMerge(facts.Step)
			return e, ok
		})
	}
	// A HOLD IS THE RECORD'S WHOEVER SAYS IT, but for a merge of a batch in line
	// while another of it is worked on, whose hold is that one's.
	if moves || !o.anotherMergingLocked(id, ws) {
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) { return h.Hold(facts.Held, now) })
	}
}

// anotherMergingLocked reports whether a merge of record ID other than WS's is
// being worked on.
func (o *orchestrator) anotherMergingLocked(id string, ws ids.WorkspaceID) bool {
	for _, m := range o.records.histories[id].Members() {
		if other := ids.WorkspaceID(m.Workspace); other != ws && o.records.states[other] == StateMerging {
			return true
		}
	}
	return false
}

// anotherLiveLocked reports whether a merge of record ID other than WS's is in
// line or being worked on.
func (o *orchestrator) anotherLiveLocked(id string, ws ids.WorkspaceID) bool {
	for _, m := range o.records.histories[id].Members() {
		other := ids.WorkspaceID(m.Workspace)
		if state := o.records.states[other]; other != ws && (state == StateQueued || state == StateMerging) {
			return true
		}
	}
	return false
}

// recordTerminalLocked records WS's merge ending as FACTS say: the record ends
// once no other merge of it is live, and a landing whose deploy is owed stands
// on deploying until that ends (recordDeployEnded).
func (o *orchestrator) recordTerminalLocked(ctx context.Context, ws ids.WorkspaceID, facts MergeFacts) {
	r := o.records
	id, ok := r.of[ws]
	if !ok || o.anotherLiveLocked(id, ws) {
		return
	}
	now := o.deps.Now().UnixMilli()
	if facts.State == StateMerged && facts.DeployPending {
		r.deploying[id] = true
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.Enter(mergerecord.StepDeploying, "", now)
		})
		return
	}
	if r.deploying[id] {
		return
	}
	result := mergerecord.ResultMerged
	if facts.State == StateFailed {
		result = mergerecord.ResultFailed
	}
	o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) { return h.End(result, now) })
}

// recordForgotten records that WS's merge is gone from every surface: a record
// no other merge holds ends, and WS draws it no more. A landing waiting for its
// deploy stands.
//
// ONLY A MERGE ACTUALLY REMOVED IS SAID GONE, never one a composition finds no
// facts for: a daemon that has not yet recovered a merge composes none.
func (o *orchestrator) recordForgotten(ctx context.Context, ws ids.WorkspaceID) {
	if mediator := o.forgetMerge(ctx, ws); mediator != "" {
		o.surfaceOne(mediator)
	}
}

// forgetMerge is recordForgotten's write. It answers the batch's mediator when
// the last of its merges left, which then draws the record no more.
func (o *orchestrator) forgetMerge(ctx context.Context, ws ids.WorkspaceID) ids.WorkspaceID {
	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	o.loadRecordsLocked(ctx)
	delete(r.states, ws)
	id, ok := r.of[ws]
	if !ok || r.deploying[id] || r.liveLandingLocked(id) {
		return ""
	}
	if !o.anotherLiveLocked(id, ws) {
		result := mergerecord.ResultAbandoned
		if r.histories[id].Current() == mergerecord.StepDeploying {
			result = mergerecord.ResultMerged
		}
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) { return h.End(result, o.deps.Now().UnixMilli()) })
	}
	delete(r.of, ws)
	m := r.histories[id].Mediator()
	if m == nil {
		return ""
	}
	mediator := ids.WorkspaceID(m.Workspace)
	if mediator == ws || r.of[mediator] != id {
		return ""
	}
	for _, member := range r.histories[id].Members() {
		if r.of[ids.WorkspaceID(member.Workspace)] == id {
			return ""
		}
	}
	delete(r.of, mediator)
	return mediator
}

// reconcileRecords ends every live record no merge stands behind, at boot, once
// the queues are recovered: a record says a step only while something does it.
// A record of a landed merge still deploying, which QUEUES' repositories hold,
// is kept until its deploy ends.
func (o *orchestrator) reconcileRecords(ctx context.Context, queues map[mergestate.RepoKey][]mergestate.MergeQueueEntry, repos []mergestate.RepoKey) error {
	queued := map[ids.WorkspaceID]bool{}
	for _, entries := range queues {
		for _, entry := range entries {
			queued[entry.Workspace] = true
		}
	}
	deploying := map[ids.WorkspaceID]bool{}
	for _, repo := range repos {
		m, err := o.deps.DB.DeployingMergeOf(ctx, repo)
		if err != nil {
			return fmt.Errorf("merge: reading the merge still deploying in %s: %w", repo, err)
		}
		if m != nil {
			deploying[m.Workspace] = true
		}
	}
	o.mu.Lock()
	for ws := range o.finishing {
		queued[ws] = true
	}
	for ws := range o.facts {
		queued[ws] = true
	}
	o.mu.Unlock()

	r := o.records
	r.mu.Lock()
	o.loadRecordsLocked(ctx)
	var restate []ids.WorkspaceID
	for id, history := range r.histories {
		// GITHUB'S QUEUE is told of by the Watcher after boot.
		if history.Ended() || history.Current() == mergerecord.StepGithubQueue {
			continue
		}
		held, stands := false, false
		for _, ws := range recordWorkspaces(history) {
			held = held || deploying[ws]
			stands = stands || queued[ws]
		}
		// A LEAD'S LANDING STANDS WHILE ITS FINISH DOES, and one that reached
		// its deploy with no finish left has merged.
		if lead, landing, err := o.standingLanding(ctx, id, history); err != nil {
			r.mu.Unlock()
			return err
		} else if landing {
			if !lead {
				result := mergerecord.ResultFailed
				if history.Current() == mergerecord.StepDeploying {
					result = mergerecord.ResultMerged
				}
				o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) {
					return h.End(result, o.deps.Now().UnixMilli())
				})
			}
			continue
		}
		switch {
		case held:
			r.deploying[id] = true
			restate = append(restate, recordWorkspaces(history)...)
		case !stands:
			o.deps.Log.Global().Warn(opRecord, "a live merge record has no merge behind it; it ends as failed", dlog.Context{
				"record": id, "step": string(history.Current())})
			o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) {
				return h.End(mergerecord.ResultFailed, o.deps.Now().UnixMilli())
			})
		}
	}
	r.mu.Unlock()
	for _, ws := range restate {
		o.surface(ws)
	}
	return nil
}

// recordDeployEnded ends the record of WS's landing, its deploy having ended,
// and restates it on the surfaces.
func (o *orchestrator) recordDeployEnded(ctx context.Context, ws ids.WorkspaceID) {
	r := o.records
	r.mu.Lock()
	o.loadRecordsLocked(ctx)
	id, ok := r.of[ws]
	var members []ids.WorkspaceID
	var ended mergerecord.History
	if ok {
		delete(r.deploying, id)
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.End(mergerecord.ResultMerged, o.deps.Now().UnixMilli())
		})
		ended = r.histories[id]
		members = recordWorkspaces(ended)
	}
	r.mu.Unlock()
	if ok {
		o.settleReloads(ctx, id, ended)
	}
	for _, member := range members {
		o.surface(member)
	}
}

// recordOutcome records how WS's current step came out, before the record
// leaves it.
func (o *orchestrator) recordOutcome(ctx context.Context, ws ids.WorkspaceID, outcome mergerecord.Outcome) {
	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	if id, ok := r.of[ws]; ok {
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.Came(outcome, o.deps.Now().UnixMilli())
		})
	}
}

// forgetRecord drops WS's cached record: another daemon writes it now, or did
// until now, so it is read again from the store.
func (o *orchestrator) forgetRecord(ws ids.WorkspaceID) {
	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	if id, ok := r.of[ws]; ok {
		delete(r.histories, id)
		delete(r.deploying, id)
	}
	delete(r.of, ws)
	delete(r.states, ws)
	r.loaded = false
}

// recordWorkspaces is every workspace that draws H: its merges and its
// mediator, in id order.
func recordWorkspaces(h mergerecord.History) []ids.WorkspaceID {
	var out []ids.WorkspaceID
	for _, m := range h.Members() {
		out = append(out, ids.WorkspaceID(m.Workspace))
	}
	if m := h.Mediator(); m != nil {
		out = append(out, ids.WorkspaceID(m.Workspace))
	}
	slices.Sort(out)
	return out
}

// loadRecordsLocked reads the store's live records, once. A read that fails is
// recorded at ERROR and tried again at the next write.
func (o *orchestrator) loadRecordsLocked(ctx context.Context) {
	r := o.records
	if r.loaded {
		return
	}
	live, err := o.deps.DB.LiveMergeRecords(ctx)
	if err != nil {
		o.deps.Log.Global().Error(opRecord, "could not read the live merge records", dlog.Context{"error": err.Error()})
		return
	}
	for _, id := range live {
		if _, held := r.histories[id]; held {
			continue
		}
		history, err := o.deps.DB.MergeRecordHistory(ctx, id)
		if err != nil {
			o.deps.Log.Global().Error(opRecord, "could not read a merge record", dlog.Context{"record": id, "error": err.Error()})
			return
		}
		r.histories[id] = history
		for _, ws := range recordWorkspaces(history) {
			r.of[ws] = id
		}
	}
	r.loaded = true
}

// appendLocked writes to record ID the event NEXT answers, when it answers one.
// An event the store refuses is recorded at ERROR and never cached, so the next
// write of the record offers the change again.
func (o *orchestrator) appendLocked(ctx context.Context, id string, next func(mergerecord.History) (mergerecord.Event, bool)) {
	r := o.records
	history := r.histories[id]
	event, ok := next(history)
	if !ok {
		return
	}
	// THE WRITE OUTLIVES THE RUN'S CONTEXT: a step already decided is recorded.
	if err := o.deps.DB.AppendMergeRecordEvent(context.WithoutCancel(ctx), id, event); err != nil {
		o.deps.Log.Global().Error(opRecord, "could not write a merge record; the surfaces draw it as it last stood", dlog.Context{
			"record": id, "seq": event.Seq, "error": err.Error()})
		return
	}
	r.histories[id] = append(history, event)
}

// recordMember is WS as a record names it.
func (o *orchestrator) recordMember(ctx context.Context, ws ids.WorkspaceID) mergerecord.Member {
	member := mergerecord.Member{Workspace: string(ws)}
	record, err := o.deps.DB.Workspace(ctx, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRecord, "could not read a merge's workspace to name it in its record", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "error": err.Error()})
		member.Name = string(ws)
		return member
	}
	member.Dir, member.Name = record.Dir, record.Name
	return member
}

// batchOfWorkspace answers the batch WS's merge draws in, nil for none.
func (o *orchestrator) batchOfWorkspace(ws ids.WorkspaceID) *batchBubble {
	lease, ok := o.leaseOf(ws)
	if !ok {
		return nil
	}
	return o.bubbleTabs.batchOf(lease)
}
