package merge

import (
	"context"
	"fmt"
	"strings"
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/leadlanding"
	"zettel/daemon/internal/mergerecord"
	"zettel/shared/ids"
)

// A MERGE QUEUE LEAD'S LANDING HAS A MERGE RECORD TOO (record.go), written
// from the one interface its bubble is drawn through, so no landing is drawn
// that the record does not stand on: a gate at work is testing, a failed one
// is the lead fixing, a passed one is committing, a landed one deploys.

// recordedLandings records each thing said of a lead's landing before its
// bubble draws it.
type recordedLandings struct {
	o *orchestrator
	Landings
}

func (l recordedLandings) Testing(ws ids.WorkspaceID, started time.Time, gate *frontendv1.FeedFixGate) {
	settled := gate.GetSettled()
	l.o.recordLeadLanding(ws, started, true, func(id string) {
		if settled == nil {
			l.o.enterLanding(id, mergerecord.StepTestRun)
			return
		}
		outcome, next := mergerecord.OutcomePassed, mergerecord.StepCommitting
		if settled.GetSucceeded() == nil {
			outcome, next = mergerecord.OutcomeFailed, mergerecord.StepFixing
		}
		l.o.appendLocked(context.Background(), id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.Came(outcome, l.o.deps.Now().UnixMilli())
		})
		l.o.enterLanding(id, next)
	})
	l.Landings.Testing(ws, started, gate)
}

func (l recordedLandings) Landed(ws ids.WorkspaceID, started time.Time) {
	l.o.recordLeadLanding(ws, started, false, func(id string) { l.o.enterLanding(id, mergerecord.StepDeploying) })
	l.Landings.Landed(ws, started)
}

func (l recordedLandings) End(ws ids.WorkspaceID, started time.Time, standing leadlanding.Standing) {
	result := mergerecord.ResultMerged
	if standing == leadlanding.GivenUp {
		result = mergerecord.ResultFailed
	}
	l.o.recordLeadLanding(ws, started, false, func(id string) {
		l.o.appendLocked(context.Background(), id, func(h mergerecord.History) (mergerecord.Event, bool) {
			return h.End(result, l.o.deps.Now().UnixMilli())
		})
	})
	l.Landings.End(ws, started, standing)
}

// landingRecordID is the record of the landing lead WS began at STARTED.
func landingRecordID(ws ids.WorkspaceID, started time.Time) string {
	return fmt.Sprintf("landing-%s-%d", ws, started.UnixMilli())
}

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
	r.of[ws] = id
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
	if !strings.HasPrefix(id, "landing-") || len(members) != 1 {
		return false, false, nil
	}
	f, err := o.deps.DB.RemediationFinishOf(ctx, ids.WorkspaceID(members[0].Workspace))
	if err != nil {
		return false, false, fmt.Errorf("merge: reading the finish of the landing record %s: %w", id, err)
	}
	return f != nil && landingRecordID(f.Workspace, f.LandingStartedAt) == id, true, nil
}
