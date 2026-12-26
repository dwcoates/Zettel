package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/shimclient"
)

// A START IN FLIGHT WHEN ITS WORKSPACE IS HANDED OVER serves nothing: the
// handover lands while the bring-up probes the socket (the start's own first
// step), exactly as a deploy's transfer lands under a selection-triggered
// start (e2e TestEmacsHandoverTransfersAtFreeness, 2026-10-03).
func TestAStartAHandoverLandsUnderLeavesItsShimToTheSuccessor(t *testing.T) {
	tests := []struct {
		name  string
		check func(t *testing.T, f *fleetFixture, err error)
	}{
		{"the start answers that it was handed over", func(t *testing.T, _ *fleetFixture, err error) {
			if !errors.Is(err, ErrShimTaken) || !errors.Is(err, bringup.ErrNotServed) {
				t.Fatalf("Start = %v, want ErrShimTaken (and so bringup.ErrNotServed)", err)
			}
		}},
		{"its shim is detached, never stopped", func(t *testing.T, f *fleetFixture, _ error) {
			if f.client.detached != 1 || len(f.client.kills) != 0 {
				t.Fatalf("detached = %d, killed = %t; want the shim detached once and left running", f.client.detached, len(f.client.kills) != 0)
			}
		}},
		{"the serving row is not claimed back", func(t *testing.T, f *fleetFixture, _ error) {
			if len(f.db.claims) != 0 {
				t.Fatalf("serving claims = %v, want none after the handover", f.db.claims)
			}
		}},
		{"no session is held", func(t *testing.T, f *fleetFixture, _ error) {
			if f.fleet.Live("w1") {
				t.Fatal("the fleet holds a session for a workspace it handed over")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			f.onSocketProbe = func(string) {
				if _, err := f.fleet.HandOver(ws.ID); err != nil {
					t.Fatalf("HandOver: %v", err)
				}
			}

			// Act.
			err := f.fleet.Start(context.Background(), ws.ID)

			// Assert.
			tt.check(t, f, err)
		})
	}
}

// A HANDOVER THAT LANDS WHILE StartSession RUNS takes the held shim: it is
// detached for the successor, and the start serves nothing.
func TestAHandoverLandingWhileTheStartRunsTakesItsHeldShim(t *testing.T) {
	tests := []struct {
		name  string
		check func(t *testing.T, f *fleetFixture, err error)
	}{
		{"the start answers that its shim was taken", func(t *testing.T, _ *fleetFixture, err error) {
			if !errors.Is(err, ErrShimTaken) || !errors.Is(err, bringup.ErrNotServed) {
				t.Fatalf("Start = %v, want ErrShimTaken (and so bringup.ErrNotServed)", err)
			}
		}},
		{"its shim is detached once, never stopped", func(t *testing.T, f *fleetFixture, _ error) {
			if f.client.detached != 1 || len(f.client.kills) != 0 {
				t.Fatalf("detached = %d, stops = %d; want one detach and no stop", f.client.detached, len(f.client.kills))
			}
		}},
		{"the serving row is claimed only at the spawn", func(t *testing.T, f *fleetFixture, _ error) {
			if len(f.db.claims) != 1 {
				t.Fatalf("serving claims = %v, want the spawn's alone", f.db.claims)
			}
		}},
		{"nothing is held", func(t *testing.T, f *fleetFixture, _ error) {
			if f.fleet.Held("w1") {
				t.Fatal("the fleet holds a shim for a workspace it handed over")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			f.client.onStart = func() {
				if _, err := f.fleet.HandOver(ws.ID); err != nil {
					t.Fatalf("HandOver: %v", err)
				}
			}

			// Act.
			err := f.fleet.Start(context.Background(), ws.ID)

			// Assert.
			tt.check(t, f, err)
		})
	}
}

// A RECLAIMED WORKSPACE IS SERVED AGAIN: a transfer that failed after its
// HandOver gives the workspace back, and a start then serves it here.
func TestAReclaimedWorkspaceIsServedByItsNextStart(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if _, err := f.fleet.HandOver(ws.ID); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	f.fleet.Reclaimed(ws.ID)

	// Act.
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert.
	if err != nil || !f.fleet.Live(ws.ID) || len(f.db.claims) != 1 {
		t.Fatalf("Start = %v, live = %t, claims = %v; want the reclaimed workspace served", err, f.fleet.Live(ws.ID), f.db.claims)
	}
}

// A HANDOVER OF ONE WORKSPACE LEAVES EVERY OTHER WORKSPACE'S START ALONE.
func TestAHandoverOfOneWorkspaceLeavesAnothersStartServing(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	f.workspace("w1")
	other := f.workspace("w2")
	if _, err := f.fleet.HandOver("w1"); err != nil {
		t.Fatalf("HandOver: %v", err)
	}

	// Act.
	err := f.fleet.Start(context.Background(), other.ID)

	// Assert.
	if err != nil || !f.fleet.Live(other.ID) {
		t.Fatalf("Start(w2) = %v, live = %t; want it served", err, f.fleet.Live(other.ID))
	}
}

// TestShimTakenFromLabelsEveryStartPathTheSameWay pins the one function both
// start paths (the cold start's bring-up and the cold gate's re-open) label
// their failure through: a start whose shim the fleet no longer holds, and a
// call the handover's Detach cut (shimclient.ErrDetached), are each its shim
// taken; a failure on a shim still held is the start's own.
func TestShimTakenFromLabelsEveryStartPathTheSameWay(t *testing.T) {
	tests := []struct {
		name      string
		held      bool
		err       error
		wantTaken bool
	}{
		{name: "no failure is never taken", held: true, err: nil, wantTaken: false},
		{name: "a failure on a held shim is the start's own", held: true, err: errFake, wantTaken: false},
		{name: "a failure once the fleet let the shim go is taken", held: false, err: errFake, wantTaken: true},
		{name: "a call the handover's detach cut is taken while the shim is still held", held: true,
			err: fmt.Errorf("%w: unavailable: unexpected EOF", shimclient.ErrDetached), wantTaken: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: w1 is brought up, so the fleet holds its client; a
			// handover lets it go.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if !tt.held {
				if _, err := f.fleet.HandOver(ws.ID); err != nil {
					t.Fatalf("HandOver: %v", err)
				}
			}

			// Act.
			got := f.fleet.shimTakenFrom(ws.ID, f.client, tt.err)

			// Assert.
			if (got != nil) != tt.wantTaken {
				t.Fatalf("shimTakenFrom = %v, want taken %v", got, tt.wantTaken)
			}
			if tt.wantTaken && (!errors.Is(got, ErrShimTaken) || !errors.Is(got, tt.err)) {
				t.Fatalf("shimTakenFrom = %v, want ErrShimTaken wrapping the failure", got)
			}
		})
	}
}

// A COLD GATE'S RE-OPEN WHOSE SUMMARY THE HANDOVER CUT is the handover's
// doing: the compaction ran on the shim the handover detached, so the re-open
// answers that its shim was taken, which the gate's answer reads as abandoned
// (no fault, no gate stood again) and the gate pass as a pass to run again at
// the successor. MEASURED, deploy 2026-12-06T01:58:56Z: sidebar-space-wire's
// 47s compaction was cut by the handover and recorded as a failed re-open.
func TestAReopenWhoseSummaryTheHandoverCutAnswersItsShimTaken(t *testing.T) {
	tests := []struct {
		name  string
		check func(t *testing.T, f *fleetFixture, err error)
	}{
		{"the re-open answers that its shim was taken", func(t *testing.T, _ *fleetFixture, err error) {
			if !errors.Is(err, ErrShimTaken) || !errors.Is(err, shimclient.ErrDetached) {
				t.Fatalf("ResumeCold = %v, want ErrShimTaken wrapping the detached call", err)
			}
		}},
		{"the summary's cut is recorded at info, never as a failed call", func(t *testing.T, f *fleetFixture, _ error) {
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "info",
				Message: "the SummarizeConversation call ended in the handover of its shim to a successor"}); !ok {
				t.Fatalf("records = %+v, want the cut at info", f.log.logger.Records())
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "error", Operation: opSummarize}); ok {
				t.Fatalf("records = %+v, want no summarize error", f.log.logger.Records())
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a parked gate whose compaction the handover's detach
			// cuts, as the shim client reports it.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			parkedGate(t, f, ws)
			f.client.summarizeErr = fmt.Errorf("%w: unavailable: unexpected EOF", shimclient.ErrDetached)

			// Act.
			err := f.fleet.ResumeCold(context.Background(), ws.ID, ColdResume{VendorSessionID: "vendor-1",
				Remediation: &conversationv1.SessionColdRemediation{Remediation: &conversationv1.SessionColdRemediation_Compact{Compact: wantSummarizer}}})

			// Assert.
			tt.check(t, f, err)
		})
	}
}

// A HANDOVER THAT LANDS BETWEEN A GATE'S ANSWER AND ITS SHIM'S SPAWN finds no
// shim held, so it leaves the gate taken; the spawned shim is left to the
// successor and the answer ends with it taken. The answer settles its own gate,
// so a workspace taken back offers the menu again, whichever of the settlement
// and the take-back comes first, rather than waiting on an answer that has
// ended.
func TestAnAnsweredGateHandedOverBeforeItsSpawnIsSettled(t *testing.T) {
	tests := []struct {
		name string
		// takenBackBefore and takenBackAfter are whether the transfer failed
		// and gave the workspace back before or after the answer settled.
		takenBackBefore, takenBackAfter bool
		want                            TakenGateSettlement
		wantOffered                     bool
	}{
		{name: "handed over, the gate waits", want: TakenGateAwaitsTakeBack},
		{name: "taken back before the answer settled, the gate stands again", takenBackBefore: true, want: TakenGateStandsAgain, wantOffered: true},
		{name: "taken back after the answer settled, the gate stands again", takenBackAfter: true, want: TakenGateAwaitsTakeBack, wantOffered: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a gate that stands with its shim stood down, answered, and
			// a handover landing as the answer's bring-up probes the socket.
			f := newFleetFixture(t)
			ws := parkAtColdGate(t, f)
			vendorSession := f.fleet.coldGates[ws].served.VendorSessionID
			if !f.fleet.TakeColdGate(ws, vendorSession) {
				t.Fatal("the standing gate was not taken")
			}
			f.onSocketProbe = func(string) {
				if handed, err := f.fleet.HandOver(ws); err != nil || handed {
					t.Fatalf("HandOver = %t, %v; want it to find no shim held", handed, err)
				}
			}
			err := f.fleet.ResumeCold(context.Background(), ws, ColdResume{VendorSessionID: vendorSession, Remediation: payRemediation()})
			if !errors.Is(err, ErrShimTaken) {
				t.Fatalf("ResumeCold = %v, want ErrShimTaken", err)
			}
			if tt.takenBackBefore {
				f.fleet.Reclaimed(ws)
			}

			// Act.
			got := f.fleet.SettleTakenColdGate(ws, vendorSession)
			if tt.takenBackAfter {
				f.fleet.Reclaimed(ws)
			}

			// Assert.
			_, offered := f.fleet.ColdGate(ws)
			if got != tt.want || offered != tt.wantOffered {
				t.Fatalf("settlement = %s, menu offered = %t; want %s, %t", got, offered, tt.want, tt.wantOffered)
			}
		})
	}
}

// TestReclaimedStandsAgainOnlyAGateWhoseAnswerEnded covers which gate a
// take-back shows and announces again: the one whose answer the handover ended,
// and neither one an answer still runs for nor one nobody answered.
func TestReclaimedStandsAgainOnlyAGateWhoseAnswerEnded(t *testing.T) {
	const stoodAgain = "the workspace was taken back after the handover ended its cold gate's answer; the gate stands again"
	tests := []struct {
		name string
		// take is whether an answer took the gate before the handover, and
		// settle whether that answer settled before the take-back.
		take, settle bool
		wantRaised   []ColdGateRaise
	}{
		{name: "a gate whose answer ended is announced as standing", take: true, settle: true, wantRaised: []ColdGateRaise{RaiseStanding}},
		{name: "a gate whose answer still runs is left to it", take: true},
		{name: "an unanswered gate is left standing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("ws-take-back").ID
			f.fleet.raiseColdGate(ws, "vendor-1", coldResponse().GetFailure().GetCold(), "/config", RaiseJudged)
			if tt.take {
				f.fleet.TakeColdGate(ws, "vendor-1")
			}
			if _, err := f.fleet.HandOver(ws); err != nil {
				t.Fatalf("HandOver: %v", err)
			}
			if tt.settle {
				f.fleet.SettleTakenColdGate(ws, "vendor-1")
			}
			var raised []ColdGateRaise
			f.fleet.deps.ColdGateRaised = func(_ ids.WorkspaceID, raise ColdGateRaise) { raised = append(raised, raise) }

			// Act.
			f.fleet.Reclaimed(ws)

			// Assert.
			if !slices.Equal(raised, tt.wantRaised) {
				t.Fatalf("raises told = %v, want %v", raised, tt.wantRaised)
			}
			rec, recorded := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opFleetRollout, Message: stoodAgain})
			if recorded != (len(tt.wantRaised) > 0) || (recorded && rec.Context[dlog.KeyWorkspaceID] != string(ws)) {
				t.Fatalf("record = %+v (found %t), want one exactly when the gate stood again", rec, recorded)
			}
		})
	}
}

// TestAFinishedWorkspaceGivenBackKeepsNoColdGate covers a workspace another
// daemon finished during its transfer: whatever its gate had come to, no menu
// is offered or announced for it here, and an answer that settles later finds
// no gate to stand again.
func TestAFinishedWorkspaceGivenBackKeepsNoColdGate(t *testing.T) {
	const dropped = "the workspace finished during its transfer; the cold gate kept for its take-back is dropped"
	tests := []struct {
		name string
		// gated is whether a gate stood, take whether an answer took it before
		// the handover, and settle whether that answer settled before the
		// workspace was given back.
		gated, take, settle bool
	}{
		{name: "a gate whose answer the handover ended", gated: true, take: true, settle: true},
		{name: "a gate whose answer still runs", gated: true, take: true},
		{name: "an unanswered gate", gated: true},
		{name: "no gate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("ws-finished").ID
			if tt.gated {
				f.fleet.raiseColdGate(ws, "vendor-1", coldResponse().GetFailure().GetCold(), "/config", RaiseJudged)
			}
			if tt.take {
				f.fleet.TakeColdGate(ws, "vendor-1")
			}
			if _, err := f.fleet.HandOver(ws); err != nil {
				t.Fatalf("HandOver: %v", err)
			}
			if tt.settle {
				f.fleet.SettleTakenColdGate(ws, "vendor-1")
			}
			var raised []ColdGateRaise
			f.fleet.deps.ColdGateRaised = func(_ ids.WorkspaceID, raise ColdGateRaise) { raised = append(raised, raise) }

			// Act.
			f.fleet.ReclaimedFinished(ws)
			settled := f.fleet.SettleTakenColdGate(ws, "vendor-1")

			// Assert.
			_, offered := f.fleet.ColdGate(ws)
			if offered || len(raised) != 0 || settled != TakenGateGone || f.fleet.handedOver[ws] {
				t.Fatalf("offered = %t, raises told = %v, settled = %s, handed over = %t; want no gate, none told, %s, given back",
					offered, raised, settled, f.fleet.handedOver[ws], TakenGateGone)
			}
			rec, recorded := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opFleetRollout, Message: dropped})
			if recorded != tt.gated || (recorded && rec.Context[dlog.KeyWorkspaceID] != string(ws)) {
				t.Fatalf("record = %+v (found %t), want one exactly when a gate was dropped", rec, recorded)
			}
		})
	}
}
