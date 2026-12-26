package merge

import (
	"context"
	"fmt"
	"time"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/leadlanding"
)

// A MERGE QUEUE LEAD'S BRANCH AT ITS GATE (frontend.v1.FeedFixGate; owner
// ruling, 2026-11-19). The full gate remediationGate runs on the lead's branch
// is drawn in the LEAD'S OWN FEED as it runs: one tab per gate attempt in the
// bubble of the lead's landing (internal/leadlanding), holding the tests tab's run
// output. Its lines are read by the same suiteTracker a queue merge's gate
// reads its lines through, so the two draw a run alike.

// Landings draws a lead's landing in its feed. The landing book is the
// production one (leadlanding.Book).
type Landings interface {
	// Testing draws gate attempt GATE of the landing WS began at STARTED.
	Testing(ws ids.WorkspaceID, started time.Time, gate *frontendv1.FeedFixGate)
	// Landed records that the landing is on the main branch, for the next
	// deploy's hot reload to join its bubble.
	Landed(ws ids.WorkspaceID, started time.Time)
	// End settles the landing's bubble once the lead's part is over.
	End(ws ids.WorkspaceID, started time.Time, standing leadlanding.Standing)
}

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

// passed settles the card on a run every suite passed.
func (g *fixGateRun) passed() {
	g.publish(g.settled(&frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}), true)
}

// failed settles the card on a run that failed, or a gate that could not
// run, with SUMMARY its one-line account.
func (g *fixGateRun) failed(summary string) {
	g.publish(g.settled(&frontendv1.FeedMergeTabSettled_Failed{Failed: &frontendv1.FeedMergeTabFailed{Summary: summary}}), true)
}

// live is the card's state while the suites run.
func (g *fixGateRun) live() *frontendv1.FeedFixGate {
	return &frontendv1.FeedFixGate{State: &frontendv1.FeedFixGate_Live{Live: &frontendv1.FeedMergeTabLive{StartedAtMs: g.begun.UnixMilli()}}}
}

// settled is the card's state once the run ended, with OUTCOME.
func (g *fixGateRun) settled(outcome any) *frontendv1.FeedFixGate {
	st := &frontendv1.FeedMergeTabSettled{StartedAtMs: g.begun.UnixMilli(), EndedAtMs: g.o.nowMS()}
	switch o := outcome.(type) {
	case *frontendv1.FeedMergeTabSettled_Succeeded:
		st.Outcome = o
	case *frontendv1.FeedMergeTabSettled_Failed:
		st.Outcome = o
	default:
		panic(fmt.Sprintf("merge: a fix gate settles with %T, which is no outcome", outcome))
	}
	return &frontendv1.FeedFixGate{State: &frontendv1.FeedFixGate_Settled{Settled: st}}
}

// publish draws CARD, with the head and the run's tests view, as the attempt's
// tab of the lead's landing. WRITTEN reports that the
// run's log is on disk, so the card links it.
func (g *fixGateRun) publish(card *frontendv1.FeedFixGate, written bool) {
	var link *frontendv1.FeedMergeTestLog
	if written {
		link = g.o.testLogLink(g.log)
	}
	card.Head = &frontendv1.FeedFixGateHead{
		Label:       &frontendv1.FeedFixGateLabel{Text: fixGateLabel(g.attempt)},
		Attempt:     uint32(g.attempt),
		MaxAttempts: uint32(MaxFixAttempts),
	}
	card.Output = g.tracker.view(link)
	g.o.deps.Landings.Testing(g.f.Workspace, g.f.LandingStartedAt, card)
}

// endFinish removes F's finish, answering whether one was recorded, and settles
// its landing's bubble as STANDING. EVERY REMOVAL OF A FINISH SETTLES ITS BUBBLE,
// here or, for one only as its lead stopped at it, in endStoppedFinish: a bubble
// is live between a landing's tabs, so a finish ended any other way would leave
// it live for good.
func (o *orchestrator) endFinish(ctx context.Context, f deploystate.RemediationFinish, standing leadlanding.Standing) (bool, error) {
	ended, err := o.deps.DB.EndRemediationFinish(ctx, f.Workspace)
	if err != nil {
		return false, err
	}
	o.deps.Landings.End(f.Workspace, f.LandingStartedAt, standing)
	return ended, nil
}

// endStaleLandings settles every bubble the durable store holds of a landing
// still on its lead's part, in the feeds of SCOPE (every workspace when empty),
// that no finish is under way for: a daemon that stopped between ending a
// finish and settling its bubble left it live. One whose newest gate passed had
// landed. A read that fails is an ERROR answered to the caller.
func (o *orchestrator) endStaleLandings(ctx context.Context, scope []ids.WorkspaceID) error {
	rows, err := o.deps.DB.MatchDurableFeedRows(ctx, scope, func(_ ids.WorkspaceID, id string) bool {
		_, isLanding := leadlanding.StartOf(id)
		return isLanding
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
		started, passed, open := leadlanding.Open(stored.RowID, row)
		if !open {
			continue
		}
		f, err := o.deps.DB.RemediationFinishOf(ctx, stored.Workspace)
		if err != nil {
			o.deps.Log.Global().Error(opLiveBubbles, "could not read the finish of a landing bubble the store holds live", dlog.WithCause(fields, err))
			return err
		}
		if f != nil && f.Step != deploystate.RemediationDeployed && f.LandingStartedAt.UnixMilli() == started.UnixMilli() {
			continue
		}
		standing := leadlanding.GivenUp
		if passed {
			standing = leadlanding.Deployed
		}
		o.deps.Landings.End(stored.Workspace, started, standing)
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
