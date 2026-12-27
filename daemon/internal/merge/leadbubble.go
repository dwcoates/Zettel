package merge

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/mergerecord"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// A MERGE QUEUE LEAD'S LANDING DRAWS THE MERGE BUBBLE in the lead's root feed,
// keyed by its record: its head is that record (leadrecord.go), and its gate
// attempts and its deploy's hot reload are the detail rows of the record's steps.
//
// A DEPLOY THAT CARRIES NO LANDING of the lead's draws a merge bubble of its own
// there, of the one deploying step, whose record is read off the reload itself
// and is no merge's (deployRecord).
//
// THE MERGE A DEPLOY CARRIES DRAWS ITS RELOAD TOO, in its own bubble or its
// batch's, for as long as its record stands on deploying. Its part ends with the
// deploy, while the reload may go on, so the row is then settled as it last stood
// (settleReloads).

// TabHotReload is the row of a deploying step's hot reload, one per deploy.
const TabHotReload = "hot_reload"

// deployRecordPrefix opens the id of a deploy's own bubble.
const deployRecordPrefix = "deploy-"

const opLeadBubble = "daemon.merge.lead_bubble"

// The accounts of a landing given up, and of its gate still running then.
const (
	summaryGivenUp = "the landing was given up"
	summaryCutGate = "the landing was given up while its gate ran"
)

// leadLandings is what is remembered of the leads' landings between their finish
// and the hot reload of the deploy that carries them.
type leadLandings struct {
	mu sync.Mutex
	// waiting is the landing each lead landed that no deploy has taken yet, by
	// its start, epoch ms.
	waiting map[ids.WorkspaceID]int64
	// reloading are the landings whose deploy reloads, by record id, each with
	// the commit it landed once its finish said so.
	reloading map[string]string
}

func newLeadLandings() *leadLandings {
	return &leadLandings{waiting: map[ids.WorkspaceID]int64{}, reloading: map[string]string{}}
}

func (l *leadLandings) landed(ws ids.WorkspaceID, startedMS int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting[ws] = startedMS
}

// landOn notes the COMMIT landing ID made, answering whether its deploy still
// reloads.
func (l *leadLandings) landOn(id, commit string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, reloads := l.reloading[id]; !reloads {
		return false
	}
	l.reloading[id] = commit
	return true
}

// reloads notes that landing ID's deploy reloads, or that it SETTLED, answering
// the commit the landing made when it is known.
func (l *leadLandings) reloads(id string, settled bool) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	commit := l.reloading[id]
	if settled {
		delete(l.reloading, id)
	} else {
		l.reloading[id] = commit
	}
	return commit
}

// TakeLanded answers the start, epoch ms, of the landing of lead WS a deploy
// beginning now carries, and forgets it, so one deploy alone joins it. Zero is a
// deploy that carries none.
func (o *orchestrator) TakeLanded(ws ids.WorkspaceID) int64 {
	o.lead.mu.Lock()
	defer o.lead.mu.Unlock()
	started := o.lead.waiting[ws]
	delete(o.lead.waiting, ws)
	return started
}

// Reloading draws RELOAD, the hot reload of the deploy that began at DEPLOYMS,
// in lead WS's feed (in the bubble of the landing begun at LANDINGMS, or at zero
// in one of its own) and in the bubble of the merge the deploy carries.
func (o *orchestrator) Reloading(ws ids.WorkspaceID, landingMS, deployMS int64, reload *frontendv1.FeedHotReload) {
	ctx := context.Background()
	key := reloadKey(deployMS)
	tab := reloadTab(reload)
	settled := reload.GetSettled()
	if landingMS != 0 && len(o.historyOf(ctx, landingRecordID(ws, time.UnixMilli(landingMS)))) > 0 {
		started := time.UnixMilli(landingMS)
		id := landingRecordID(ws, started)
		commit := o.lead.reloads(id, settled != nil)
		o.drawLeadTab(ws, id, key, tab)
		if settled != nil {
			result := mergerecord.ResultMerged
			if settled.GetFailed() != nil {
				result = mergerecord.ResultFailed
			}
			o.endLanding(ws, started, result, commit)
		}
	} else {
		id := deployRecordPrefix + string(ws) + "-" + strconv.FormatInt(deployMS, 10)
		record := mergerecord.Project(id, o.deployRecord(ctx, ws, deployMS, settled))
		o.heads.mu.Lock()
		o.upsertLeadTab(ws, id, key, tab, record)
		o.upsertLeadHead(ws, id, branchLine{source: "deploy"}, record, "", settled.GetFailed().GetSummary())
		o.heads.mu.Unlock()
	}
	o.reloadCarriedMerge(ctx, ws, key, tab)
}

// deployRecord is the history of a deploy that carries no landing of lead WS's:
// its one deploying step, from DEPLOYMS until it SETTLED. It is read off the
// reload alone, so every daemon that draws the deploy draws one record.
func (o *orchestrator) deployRecord(ctx context.Context, ws ids.WorkspaceID, deployMS int64, settled *frontendv1.FeedMergeTabSettled) mergerecord.History {
	member := o.recordMember(ctx, ws)
	member.QueuedMS = deployMS
	h := mergerecord.History{}
	h = h.With(h.Join(member, deployMS))
	h = h.With(h.Enter(mergerecord.StepDeploying, "", deployMS))
	if settled == nil {
		return h
	}
	result := mergerecord.ResultMerged
	if settled.GetFailed() != nil {
		result = mergerecord.ResultFailed
	}
	return h.With(h.End(result, settled.GetEndedAtMs()))
}

// reloadKey is the row of the hot reload of the deploy that began at DEPLOYMS.
func reloadKey(deployMS int64) tabKey {
	return tabKey{id: TabHotReload, sub: strconv.FormatInt(deployMS, 10)}
}

// reloadTab is RELOAD as a deploying step's row.
func reloadTab(reload *frontendv1.FeedHotReload) *frontendv1.FeedMergeTab {
	inner := &frontendv1.FeedMergeTabHotReload{Reload: reload}
	switch st := reload.GetState().(type) {
	case *frontendv1.FeedHotReload_Live:
		inner.State = &frontendv1.FeedMergeTabHotReload_Live{Live: st.Live}
	case *frontendv1.FeedHotReload_Settled:
		inner.State = &frontendv1.FeedMergeTabHotReload_Settled{Settled: st.Settled}
	default:
		panic(fmt.Sprintf("merge: a hot reload stands as %T, which is no state", st))
	}
	return &frontendv1.FeedMergeTab{Label: textLabel("reloading", 1), Kind: &frontendv1.FeedMergeTab_HotReload{HotReload: inner}}
}

// reloadCarriedMerge draws TAB under KEY in the bubble of the merge of lead WS's
// queue still deploying, while its record stands on deploying.
func (o *orchestrator) reloadCarriedMerge(ctx context.Context, ws ids.WorkspaceID, key tabKey, tab *frontendv1.FeedMergeTab) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	repo, leads, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil {
		o.deps.Log.Global().Error(opLeadBubble, "could not read the queue whose deploy reloads; the merge it carries keeps the reload it last drew", dlog.WithCause(fields, err))
		return
	}
	if !leads {
		return
	}
	m, err := o.deps.DB.DeployingMergeOf(ctx, repo)
	if err != nil {
		o.deps.Log.Global().Error(opLeadBubble, "could not read the merge a deploy carries; it keeps the reload it last drew", dlog.WithCause(fields, err))
		return
	}
	if m == nil {
		return
	}
	// THE RECORD IS READ UNDER THE LOCK ITS RELOAD IS DRAWN UNDER: settleReloads
	// takes it after the record left deploying, so no row is drawn live after it.
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	id, history, ok := o.standingRecord(m.Workspace)
	if !ok || history.Current() != mergerecord.StepDeploying || history.Ended() {
		return
	}
	feed, ledger, ok := recordBubble(id, history)
	if !ok {
		return
	}
	if _, elsewhere := o.servedAway(feed); elsewhere {
		return
	}
	o.upsertLeadTab(feed, string(ledger), key, tab, mergerecord.Project(id, history))
}

// standingRecord is WS's record and its id, false when it has none here.
func (o *orchestrator) standingRecord(ws ids.WorkspaceID) (string, mergerecord.History, bool) {
	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.of[ws]
	return id, r.histories[id], ok
}

// recordBubble is the bubble record ID, of HISTORY, draws: the workspace whose
// feed holds it and its ledger. False is a record no bubble is keyed by.
func recordBubble(id string, history mergerecord.History) (ids.WorkspaceID, ids.LeaseID, bool) {
	ledger, _, _ := strings.Cut(id, "~")
	if m := history.Mediator(); m != nil {
		return ids.WorkspaceID(m.Workspace), ids.LeaseID(ledger), true
	}
	members := history.Members()
	if strings.HasPrefix(ledger, "record-") || len(members) != 1 {
		return "", "", false
	}
	return ids.WorkspaceID(members[0].Workspace), ids.LeaseID(ledger), true
}

// settleReloads settles every hot reload still live in the bubble of record ID,
// of HISTORY, whose deploy ended: the services still at work are said to go on.
// A read that fails is an ERROR, and the rows keep how they last stood.
func (o *orchestrator) settleReloads(ctx context.Context, id string, history mergerecord.History) {
	feed, ledger, ok := recordBubble(id, history)
	if !ok {
		return
	}
	o.eachLeadTab(ctx, feed, ledger, func(tab *frontendv1.FeedMergeTab) bool {
		inner := tab.GetHotReload()
		if inner.GetLive() == nil {
			return false
		}
		inner.State = &frontendv1.FeedMergeTabHotReload_Settled{Settled: succeededAt(inner.GetLive().GetStartedAtMs(), o.nowMS())}
		for _, svc := range inner.GetReload().GetServices() {
			leaveReloading(svc.GetState())
			for _, step := range svc.GetSteps() {
				leaveReloading(step.GetState())
			}
			for _, instance := range svc.GetInstances() {
				leaveReloading(instance.GetState())
			}
		}
		return true
	})
}

// succeededAt is a row that succeeded, from STARTEDMS to ENDEDMS.
func succeededAt(startedMS, endedMS int64) *frontendv1.FeedMergeTabSettled {
	return &frontendv1.FeedMergeTabSettled{StartedAtMs: startedMS, EndedAtMs: endedMS,
		Outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}}
}

// leaveReloading has STATE, when it is still at work, say it went on after the
// merge's deploy.
func leaveReloading(state *frontendv1.FeedHotReloadState) {
	switch state.GetState().(type) {
	case *frontendv1.FeedHotReloadState_Scheduled, *frontendv1.FeedHotReloadState_Running, *frontendv1.FeedHotReloadState_Waiting:
		state.State = &frontendv1.FeedHotReloadState_Skipped{Skipped: &frontendv1.FeedHotReloadSkipped{
			Words: &frontendv1.FeedHotReloadWords{Text: "went on after this deploy"}}}
	}
}

// settleLeadTabs settles every row still running of lead WS's bubble ID with
// SUMMARY, but a hot reload, which is its deploy's to settle.
func (o *orchestrator) settleLeadTabs(ws ids.WorkspaceID, id, summary string) {
	o.eachLeadTab(context.Background(), ws, ids.LeaseID(id), func(tab *frontendv1.FeedMergeTab) bool {
		return tab.GetHotReload() == nil && settleRunningStates(tab.ProtoReflect(), o.nowMS(), summary)
	})
}

// eachLeadTab hands every stored tab row of LEDGER's bubble in FEED to EDIT and
// draws again each it changed. A row that cannot be read is an ERROR and is left.
func (o *orchestrator) eachLeadTab(ctx context.Context, feed ids.WorkspaceID, ledger ids.LeaseID, edit func(*frontendv1.FeedMergeTab) bool) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(feed), "ledger": string(ledger)}
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	rows, err := o.deps.DB.MatchDurableFeedRows(ctx, []ids.WorkspaceID{feed}, func(_ ids.WorkspaceID, id string) bool {
		_, head := mergeHeadLedger(id)
		return !head && bubbleRowOf(id, ledger)
	})
	if err != nil {
		o.deps.Log.Global().Error(opLeadBubble, "could not read the rows of an ended bubble; they keep how they last stood", dlog.WithCause(fields, err))
		return
	}
	for _, stored := range rows {
		row, err := o.decodeStored(stored)
		if err != nil {
			o.deps.Log.Global().Error(opLeadBubble, "a stored row of an ended bubble could not be decoded; it keeps how it last stood", dlog.WithCause(withField(fields, "row", stored.RowID), err))
			continue
		}
		if tab := row.GetMergeTab(); tab != nil && edit(tab) {
			o.deps.Feed.UpsertDurable(feed, mergeFeed(ledger), row)
		}
	}
}

// historyOf is record ID's history: the one held here, else the store's. A read
// that fails is an ERROR, and answers none.
func (o *orchestrator) historyOf(ctx context.Context, id string) mergerecord.History {
	r := o.records
	r.mu.Lock()
	defer r.mu.Unlock()
	if held := r.histories[id]; len(held) > 0 {
		return held
	}
	history, err := o.deps.DB.MergeRecordHistory(ctx, id)
	if err != nil {
		o.deps.Log.Global().Error(opRecord, "could not read the merge record a bubble is drawn from", dlog.Context{"record": id, "error": err.Error()})
		return nil
	}
	return history
}

// drawLeadTab draws TAB under KEY in lead WS's bubble ID.
func (o *orchestrator) drawLeadTab(ws ids.WorkspaceID, id string, key tabKey, tab *frontendv1.FeedMergeTab) {
	record := mergerecord.Project(id, o.historyOf(context.Background(), id))
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	o.upsertLeadTab(ws, id, key, tab, record)
}

// upsertLeadTab writes TAB under KEY in bubble ID of WS's feed, stamped with the
// latest step of RECORD it can be the detail of. The caller holds the head book's
// lock.
func (o *orchestrator) upsertLeadTab(ws ids.WorkspaceID, id string, key tabKey, tab *frontendv1.FeedMergeTab, record *frontendv1.MergeRecord) {
	drawn := proto.Clone(tab).(*frontendv1.FeedMergeTab)
	drawn.StepId = stepOfTab(record, drawn, "")
	o.upsertTab(nil, ws, ids.LeaseID(id), key, drawn)
}

// drawLanding draws the head of lead WS's landing ID as its record stands,
// landed on COMMIT when that is known. A landing with no record draws none.
func (o *orchestrator) drawLanding(ws ids.WorkspaceID, id, commit string) {
	ctx := context.Background()
	record := mergerecord.Project(id, o.historyOf(ctx, id))
	if record == nil {
		return
	}
	line := o.landingLine(ctx, ws)
	o.heads.mu.Lock()
	defer o.heads.mu.Unlock()
	o.upsertLeadHead(ws, id, line, record, commit, summaryGivenUp)
}

// landingLine is what a landing of lead WS lands, and where.
func (o *orchestrator) landingLine(ctx context.Context, ws ids.WorkspaceID) branchLine {
	name := o.recordMember(ctx, ws).Name
	repo, leads, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil {
		o.deps.Log.Global().Error(opLeadBubble, "could not read where a lead's landing lands; its bubble names the lead alone", dlog.WithCause(dlog.Context{dlog.KeyWorkspaceID: string(ws)}, err))
	}
	if err != nil || !leads {
		return branchLine{source: name}
	}
	return branchLineOf(name, filepath.Base(string(repo)))
}

// upsertLeadHead writes the head of bubble ID in WS's feed as RECORD stands. It
// is pinned to the feed's bottom while the lead is still at the landing, and
// placed for good once it deploys. The caller holds the head book's lock.
func (o *orchestrator) upsertLeadHead(ws ids.WorkspaceID, id string, line branchLine, record *frontendv1.MergeRecord, commit, failure string) {
	var result any = liveHead{}
	switch {
	case record.GetMerged() != nil:
		result = &frontendv1.FeedMergeSuccess{EndedAtMs: record.GetMerged().GetEndedAtMs(), Commit: commit}
	case record.GetFailed() != nil:
		result = &frontendv1.FeedMergeError{EndedAtMs: record.GetFailed().GetEndedAtMs(),
			Reason: &frontendv1.FeedMergeError_Failed{Failed: &frontendv1.FeedMergeFailed{Summary: failure}}}
	case record.GetAbandoned() != nil:
		result = &frontendv1.FeedMergeError{EndedAtMs: record.GetAbandoned().GetEndedAtMs(),
			Reason: &frontendv1.FeedMergeError_Abandoned{Abandoned: &frontendv1.FeedMergeAbandoned{Summary: failure}}}
	}
	row := headRow(ws, ids.LeaseID(id), line, "", record.GetQueuedAtMs(), result)
	row.GetActivity().GetMerge().GetHead().Record = record
	if headIsLive(result) && !standsOnDeploying(record) {
		o.deps.Feed.UpsertDurablePinned(ws, feedid.Feed{Root: true}, row)
		return
	}
	o.deps.Feed.UpsertDurable(ws, feedid.Feed{Root: true}, row)
}

// standsOnDeploying reports whether RECORD's current step is its deploy.
func standsOnDeploying(record *frontendv1.MergeRecord) bool {
	tabs := record.GetTabs()
	steps := tabs[len(tabs)-1].GetSteps()
	return steps[len(steps)-1].GetDeploying() != nil
}

// leadBubble reports whether LEDGER keys a bubble of this file, which no queue
// entry stands behind.
func leadBubble(ledger ids.LeaseID) bool {
	return strings.HasPrefix(string(ledger), landingRecordPrefix) || strings.HasPrefix(string(ledger), deployRecordPrefix)
}

// landingStart is the start of the landing lead WS's bubble LEDGER is, false for
// any other bubble.
func landingStart(ws ids.WorkspaceID, ledger ids.LeaseID) (time.Time, bool) {
	ms, found := strings.CutPrefix(string(ledger), landingRecordPrefix+string(ws)+"-")
	if !found {
		return time.Time{}, false
	}
	at, err := strconv.ParseInt(ms, 10, 64)
	return time.UnixMilli(at), err == nil
}
