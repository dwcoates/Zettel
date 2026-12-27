package merge

import (
	"context"
	"fmt"
	"time"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/mergerecord"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// A MERGE QUEUE LEAD'S BRANCH AT ITS GATE (owner ruling, 2026-11-19). The full
// gate remediationGate runs on the lead's branch is drawn in the LEAD'S OWN FEED
// as it runs: one tests run per gate attempt in the merge bubble of the lead's
// landing (leadbubble.go). Its lines are read by the same suiteTracker a queue merge's gate
// reads its lines through, so the two draw a run alike.

// fixGateLabel is what attempt ATTEMPT's tab is called: its number is said from
// the second on.
func fixGateLabel(attempt int) string {
	if attempt == 1 {
		return "testing"
	}
	return fmt.Sprintf("testing %d", attempt)
}

// fixGateLog names the log of attempt ROUND of merge queue lead WS's gate: its
// token is the lead and the attempt, which TestLogPath resolves for the
// lead's own feed.
func (o *orchestrator) fixGateLog(ws ids.WorkspaceID, round int) testLog {
	return o.testsLogOf(string(ws), round)
}

// fixGateRun is one attempt of a lead's fix at its gate, as its card
// draws it.
type fixGateRun struct {
	o       *orchestrator
	f       deploystate.RemediationFinish
	attempt int
	log     testLog
	begun   time.Time
	tracker *suiteTracker
	fields  dlog.Context
}

// newFixGateRun answers finish F's next gate attempt, begun now, and draws
// its card live. The attempt runs the full suite, so its card lists SUITES,
// every suite a full run of the tested tree runs, waiting from its start.
func (o *orchestrator) newFixGateRun(f deploystate.RemediationFinish, suites []string, fields dlog.Context) *fixGateRun {
	g := &fixGateRun{o: o, f: f, attempt: f.GateRounds + 1, begun: o.deps.Now(), tracker: newSuiteTracker(o.nowMS, suites), fields: fields}
	g.log = o.fixGateLog(f.Workspace, g.attempt)
	g.publish(g.live(), false)
	return g
}

// line follows one line of the gate's run: a line that moved the run's
// tests view redraws the card, and one the tracker cannot read is recorded
// and moves nothing (suiteTracker.take).
func (g *fixGateRun) line(line string) {
	took, err := g.tracker.take(line)
	recordUnreadLine(g.o.deps.Log.Global(), opRemediationFinish, line, err, g.fields)
	if took.moved {
		g.publish(g.live(), false)
	}
}

// passed settles the attempt on a run every suite passed.
func (g *fixGateRun) passed() {
	g.publish(tabState{startedMS: g.begun.UnixMilli(), settled: true, endedMS: g.o.nowMS()}, true)
}

// failed settles the attempt on a run that failed, or a gate that could not
// run, with SUMMARY its one-line account.
func (g *fixGateRun) failed(summary string) {
	g.publish(tabState{startedMS: g.begun.UnixMilli(), settled: true, endedMS: g.o.nowMS(), failure: summary}, true)
}

// live is the attempt's state while the suites run.
func (g *fixGateRun) live() tabState { return tabState{startedMS: g.begun.UnixMilli()} }

// publish draws the attempt at ST, with the run's tests view, in the bubble of
// the lead's landing. WRITTEN reports that the run's log is on disk, so the
// attempt links it.
func (g *fixGateRun) publish(st tabState, written bool) {
	var link *frontendv1.FeedMergeTestLog
	if written {
		link = g.o.testLogLink(g.log)
	}
	g.o.landingTesting(g.f.Workspace, g.f.LandingStartedAt, leadGate{attempt: g.attempt, state: st, output: g.tracker.view(link)})
}

// endFinish removes F's finish, answering whether one was recorded, and settles
// its landing's bubble, MERGED or given up. EVERY REMOVAL OF A FINISH SETTLES ITS BUBBLE,
// here or, for one only as its lead stopped at it, in endStoppedFinish: a bubble
// is live between a landing's tabs, so a finish ended any other way would leave
// it live for good.
func (o *orchestrator) endFinish(ctx context.Context, f deploystate.RemediationFinish, merged bool) (bool, error) {
	ended, err := o.deps.DB.EndRemediationFinish(ctx, f.Workspace)
	if err != nil {
		return false, err
	}
	o.landingEnded(f.Workspace, f.LandingStartedAt, merged, f.LandedHead)
	return ended, nil
}

// endStaleLandings settles every bubble the durable store holds of a landing
// still on its lead's part, in the feeds of SCOPE (every workspace when empty),
// that no finish is under way for: a daemon that stopped between ending a
// finish and settling its bubble left it live. One whose newest gate passed had
// landed. A read that fails is an ERROR answered to the caller.
func (o *orchestrator) endStaleLandings(ctx context.Context, scope []ids.WorkspaceID) error {
	rows, err := o.deps.DB.MatchDurableFeedRows(ctx, scope, func(ws ids.WorkspaceID, id string) bool {
		ledger, head := mergeHeadLedger(id)
		_, landing := landingStart(ws, ledger)
		return head && landing
	})
	if err != nil {
		o.deps.Log.Global().Error(opLiveBubbles, "could not read the landing bubbles the store holds", dlog.WithCause(dlog.Context{"workspaces": len(scope)}, err))
		return err
	}
	for _, stored := range rows {
		fields := dlog.Context{dlog.KeyWorkspaceID: string(stored.Workspace), "row": stored.RowID}
		row, err := o.decodeStored(stored)
		if err != nil {
			o.deps.Log.Global().Error(opLiveBubbles, "a stored landing bubble could not be decoded", dlog.WithCause(fields, err))
			return err
		}
		if !headRowIsLive(row) {
			continue
		}
		ledger, _ := mergeHeadLedger(stored.RowID)
		started, _ := landingStart(stored.Workspace, ledger)
		f, err := o.deps.DB.RemediationFinishOf(ctx, stored.Workspace)
		if err != nil {
			o.deps.Log.Global().Error(opLiveBubbles, "could not read the finish of a landing bubble the store holds live", dlog.WithCause(fields, err))
			return err
		}
		if f != nil && f.Step != deploystate.RemediationDeployed && f.LandingStartedAt.UnixMilli() == started.UnixMilli() {
			continue
		}
		commit := ""
		if f != nil {
			commit = f.LandedHead
		}
		current := o.historyOf(ctx, string(ledger)).Current()
		o.landingEnded(stored.Workspace, started, current == mergerecord.StepCommitting || current == mergerecord.StepDeploying, commit)
	}
	return nil
}

// fixGateLogPath resolves merge queue lead WS's own gate log for ROUND, or
// answers false when WS is no merge queue lead (TestLogPath).
func (o *orchestrator) fixGateLogPath(ctx context.Context, ws ids.WorkspaceID, round int) (string, bool, error) {
	_, isLead, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil || !isLead {
		return "", false, err
	}
	return o.fixGateLog(ws, round).path, true, nil
}
