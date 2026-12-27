package merge

import (
	"context"
	"fmt"
	"strings"
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/mergerecord"
	"zettel/shared/ids"
)

// A MERGE QUEUE LEAD'S LANDING HAS A MERGE RECORD TOO (record.go), and draws the
// merge bubble that record is drawn in (leadbubble.go): a gate at work is
// testing, a failed one is the lead fixing, a passed one is committing, a landed
// one deploys. Each is recorded before the bubble draws it.

// leadGate is one gate attempt of a lead's landing, as its run stands.
type leadGate struct {
	attempt int
	state   tabState
	output  *frontendv1.FeedMergeTestsRunOutput
}

// landingTesting records and draws gate attempt GATE of the landing WS began at
// STARTED.
func (o *orchestrator) landingTesting(ws ids.WorkspaceID, started time.Time, gate leadGate) {
	o.recordLeadLanding(ws, started, true, func(id string) {
		if !gate.state.settled {
			o.enterLanding(id, mergerecord.StepTestRun)
			return
		}
		outcome, next := mergerecord.OutcomePassed, mergerecord.StepCommitting
		if gate.state.failure != "" {
			outcome, next = mergerecord.OutcomeFailed, mergerecord.StepFixing
		}
		o.appendLocked(context.Background(), id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.Came(outcome, o.deps.Now().UnixMilli())
		})
		o.enterLanding(id, next)
	})
	id := landingRecordID(ws, started)
	o.drawLeadTab(ws, id, runKey(gate.attempt), leadGateTab(gate))
	o.drawLanding(ws, id, "")
}

// leadGateTab is GATE as its row of the bubble: the tests run of a queue merge,
// called by its attempt.
func leadGateTab(gate leadGate) *frontendv1.FeedMergeTab {
	tab := runTab(gate.attempt, gate.state, gate.output)
	tab.Label = textLabel(fixGateLabel(gate.attempt), 1)
	return tab
}

// landingLanded records that the landing WS began at STARTED is on the main
// branch: the next deploy carries it, and its hot reload is drawn in the
// landing's bubble (TakeLanded).
func (o *orchestrator) landingLanded(ws ids.WorkspaceID, started time.Time) {
	o.recordLeadLanding(ws, started, false, func(id string) { o.enterLanding(id, mergerecord.StepDeploying) })
	o.lead.landed(ws, started.UnixMilli())
	o.drawLanding(ws, landingRecordID(ws, started), "")
}

// landingEnded ends the landing WS began at STARTED: merged, on COMMIT when that
// is known, or given up. A gate still running judges nothing any more and
// settles with it. A landing never drawn ends nothing.
//
// A LANDING WHOSE DEPLOY STILL RELOADS IS DEPLOYING UNTIL THE RELOAD SETTLES,
// which ends it (Reloading).
func (o *orchestrator) landingEnded(ws ids.WorkspaceID, started time.Time, merged bool, commit string) {
	id := landingRecordID(ws, started)
	if merged && o.lead.landOn(id, commit) {
		return
	}
	result := mergerecord.ResultMerged
	if !merged {
		result = mergerecord.ResultFailed
	}
	o.endLanding(ws, started, result, commit)
}

// endLanding writes the landing's RESULT and draws it.
func (o *orchestrator) endLanding(ws ids.WorkspaceID, started time.Time, result mergerecord.Result, commit string) {
	o.recordLeadLanding(ws, started, false, func(id string) {
		o.appendLocked(context.Background(), id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.End(result, o.deps.Now().UnixMilli())
		})
	})
	id := landingRecordID(ws, started)
	o.settleLeadTabs(ws, id, summaryCutGate)
	o.drawLanding(ws, id, commit)
}

// landingRecordID is the record of the landing lead WS began at STARTED, and the
// ledger its bubble is keyed by.
func landingRecordID(ws ids.WorkspaceID, started time.Time) string {
	return fmt.Sprintf("%s%s-%d", landingRecordPrefix, ws, started.UnixMilli())
}

// landingRecordPrefix opens every landing's record id.
const landingRecordPrefix = "landing-"

// recordLeadLanding runs WRITE over the record of the landing WS began at STARTED,
// beginning the record when BEGINS, and surfaces WS when the write moved it. A
// landing with no record, and one that BEGINS none, writes nothing.
func (o *orchestrator) recordLeadLanding(ws ids.WorkspaceID, started time.Time, begins bool, write func(id string)) {
	ctx := context.Background()
	id := landingRecordID(ws, started)
	r := o.records
	r.mu.Lock()
	o.loadRecordsLocked(ctx)
	before := r.histories[id].Revision()
	if len(r.histories[id]) == 0 {
		if !begins {
			r.mu.Unlock()
			return
		}
		member := o.recordMember(ctx, ws)
		member.QueuedMS = started.UnixMilli()
		o.appendLocked(ctx, id, func(h mergerecord.History) (mergerecord.Event, bool) { return h.Join(member, o.deps.Now().UnixMilli()) })
	}
	// WHAT THE FINISH'S FACTS RECORDED BEFORE THE FIRST GATE is this landing's. An
	// earlier landing ending while a later one runs leaves WS the later one.
	if from := r.of[ws]; begins || from == "" || r.histories[from].Ended() {
		o.moveRecordLocked(ctx, ws, id)
	}
	write(id)
	moved := r.histories[id].Revision() != before
	r.mu.Unlock()
	if moved {
		o.surface(ws)
	}
}

// enterLanding records the landing of record ID standing on STEP. The caller
// holds the recorder's lock.
func (o *orchestrator) enterLanding(id string, step mergerecord.Step) {
	o.appendLocked(context.Background(), id, func(h mergerecord.History) (mergerecord.Event, bool) {
		return h.Enter(step, "", o.deps.Now().UnixMilli())
	})
}

// standingLanding reads record ID, of HISTORY, as a lead's landing: whether it
// is one, and whether its finish is still under way.
func (o *orchestrator) standingLanding(ctx context.Context, id string, history mergerecord.History) (stands, landing bool, err error) {
	members := history.Members()
	if !strings.HasPrefix(id, landingRecordPrefix) || len(members) != 1 {
		return false, false, nil
	}
	f, err := o.deps.DB.RemediationFinishOf(ctx, ids.WorkspaceID(members[0].Workspace))
	if err != nil {
		return false, false, fmt.Errorf("merge: reading the finish of the landing record %s: %w", id, err)
	}
	return f != nil && landingRecordID(f.Workspace, f.LandingStartedAt) == id, true, nil
}
