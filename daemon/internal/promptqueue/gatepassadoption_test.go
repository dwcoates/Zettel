package promptqueue

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
)

// THE 2026-12-26 INCIDENT, deterministically: at a handover the carried gate
// stood, and the prompts were driven to it, before the successor had adopted
// the workspace. The pass asked for then was refused not_yet_adopted and taken
// for a failed one, so each prompt lost its one pass.

// adoption is how a scripted wait for the adoption ends.
type adoption struct {
	served bool
	err    error
}

// unadopted scripts the harness's workspace not adopted yet: each wait for the
// adoption is announced on the first channel, and ends as the test sends on the
// second, or with its context.
func unadopted(h *harness) (<-chan struct{}, chan<- adoption) {
	waiting := make(chan struct{}, 8)
	ends := make(chan adoption)
	h.gatePass.await = func(ctx context.Context, _ ids.WorkspaceID) (bool, error) {
		waiting <- struct{}{}
		select {
		case a := <-ends:
			return a.served, a.err
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return waiting, ends
}

// submitAgents submits an agent's prompt for each of TURNS.
func submitAgents(t *testing.T, h *harness, turns ...ids.TurnID) {
	t.Helper()
	for _, turn := range turns {
		if _, err := h.q.Submit(context.Background(), agentSubmission(turn, "hello")); err != nil {
			t.Fatalf("Submit(%s): %v", turn, err)
		}
	}
}

// succeed replaces the harness's queue with the next daemon's over the same
// store, which serves the workspace and raises its gate again.
func succeed(t *testing.T, h *harness) {
	t.Helper()
	successor, err := newQueue(h.q.deps)
	if err != nil {
		t.Fatalf("newQueue: %v", err)
	}
	h.q = successor
	h.gatePass.mu.Lock()
	h.gatePass.await = nil
	h.gatePass.mu.Unlock()
	successor.ReleaseReconnectHolds(theWorkspace)
}

func TestAPassAskedForBeforeTheAdoptionRunsOnceAtIt(t *testing.T) {
	tests := []struct {
		name  string
		turns []ids.TurnID
		// raisedAgain raises the gate again while the pass waits.
		raisedAgain bool
	}{
		{name: "one prompt", turns: []ids.TurnID{"t1"}},
		{name: "two prompts", turns: []ids.TurnID{"t1", "t2"}},
		{name: "one prompt, its gate raised again meanwhile", turns: []ids.TurnID{"t1"}, raisedAgain: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			parkAtGate(h)
			waiting, ends := unadopted(h)
			h.gatePass.run = func(ids.WorkspaceID) GatePass { return GatePass{End: GatePassUp} }

			// Act: the prompts meet the gate before the adoption.
			submitAgents(t, h, tt.turns...)
			<-waiting
			if tt.raisedAgain {
				h.q.ReleaseReconnectHolds(theWorkspace)
			}

			// Assert: no pass is asked for yet.
			if got := h.gatePass.passed(); len(got) != 0 {
				t.Fatalf("passes before the adoption = %v, want none", got)
			}

			// Act
			ends <- adoption{served: true}

			// Assert
			passesOfTheWorkspace(t, h, 1)
			if got := h.gatePass.toldFailed(); len(got) != 0 {
				t.Fatalf("told = %+v, want no sender told of a failure", got)
			}
		})
	}
}

func TestAPassThatNeverBeganIsMadeByTheNextDaemon(t *testing.T) {
	errBound := errors.New("the workspace was not adopted within the bound")
	tests := []struct {
		name string
		// end ends the first daemon's wait for the adoption.
		end         func(h *harness, ends chan<- adoption)
		wantLevel   string
		wantMessage string
	}{
		{name: "the workspace was transferred away before the adoption",
			end:       func(_ *harness, ends chan<- adoption) { ends <- adoption{} },
			wantLevel: dlog.LevelInfo, wantMessage: "another daemon serves the workspace, so its cold gate is that daemon's to pass; the prompts keep their pass"},
		{name: "the adoption did not come within its bound",
			end:       func(_ *harness, ends chan<- adoption) { ends <- adoption{err: errBound} },
			wantLevel: dlog.LevelError, wantMessage: "the workspace was not adopted, so its cold gate is not passed; the prompts keep their pass"},
		{name: "the daemon exited before the adoption",
			end:       func(h *harness, _ chan<- adoption) { h.q.endLife(bounce.ErrExiting) },
			wantLevel: dlog.LevelInfo, wantMessage: "the pass of the cold gate found no gate to answer or was abandoned; the prompts wait for the gate's next answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			parkAtGate(h)
			waiting, ends := unadopted(h)
			submitAgents(t, h, "t1")
			<-waiting

			// Act
			tt.end(h, ends)

			// Assert: nothing passed, nobody told, and the prompt still waits.
			passesOfTheWorkspace(t, h, 0)
			waitsUnder(t, h, "t1", promptstate.WaitColdGate)
			if got := h.gatePass.toldFailed(); len(got) != 0 {
				t.Fatalf("told = %+v, want no sender told of a compaction that never began", got)
			}
			if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: tt.wantLevel, Operation: opGatePass, Message: tt.wantMessage}); !ok {
				t.Fatalf("records = %+v, want %q at %s", h.log.Records(), tt.wantMessage, tt.wantLevel)
			}

			// Act: the next daemon raises the gate.
			succeed(t, h)
			passesOfTheWorkspace(t, h, 1)
		})
	}
}

func TestWhichEndsOfAPassTheNextDaemonMakesAgain(t *testing.T) {
	cause := errors.New("the pass's own cause")
	tests := []struct {
		name string
		pass GatePass
		// wantTold is whether the sender is told, WANTAGAIN whether the next
		// daemon makes the pass.
		wantTold, wantAgain bool
		wantRecord          string
	}{
		{name: "a compaction that began and failed is spent", pass: GatePass{End: GatePassFailed, Err: cause}, wantTold: true,
			wantRecord: "the pass of the cold gate an agent's prompt started failed; the prompts wait at the gate for the user's answer"},
		{name: "a pass that failed before its compaction is not", pass: GatePass{End: GatePassNotBegun, Err: cause}, wantTold: true, wantAgain: true,
			wantRecord: "the pass of the cold gate an agent's prompt started could not begin its compaction; the prompts wait at the gate for the user's answer"},
		{name: "a pass that was cut is not", pass: GatePass{End: GatePassNone, Err: cause}, wantAgain: true},
	}
	prompts := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
	}{
		{name: "a sent prompt", arrange: func(t *testing.T, h *harness) { submitAgents(t, h, "t1") }},
		{name: "a create prompt", arrange: func(t *testing.T, h *harness) {
			agentCreated(h)
			submitCreatePrompt(t, h)
		}},
	}
	for _, prompt := range prompts {
		for _, tt := range tests {
			t.Run(prompt.name+"/"+tt.name, func(t *testing.T) {
				// Arrange
				h := newHarness(t)
				parkAtGate(h)
				h.gatePass.run = func(ids.WorkspaceID) GatePass { return tt.pass }

				// Act
				prompt.arrange(t, h)
				passesOfTheWorkspace(t, h, 1)

				// Assert
				var want []toldPassFailed
				if tt.wantTold {
					want = []toldPassFailed{{sender: theSender, ws: theWorkspace, end: tt.pass.End, cause: cause.Error()}}
				}
				if got := h.gatePass.toldFailed(); !slices.Equal(got, want) {
					t.Fatalf("told = %+v, want %+v", got, want)
				}
				if tt.wantRecord != "" {
					if rec, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opGatePass, Message: tt.wantRecord}); !ok || rec.Context["cause"] != cause.Error() {
						t.Fatalf("records = %+v, want %q at ERROR with its cause", h.log.Records(), tt.wantRecord)
					}
				}

				// Act: this daemon raises the failed pass's gate again.
				if tt.wantTold {
					h.q.ReleaseReconnectHolds(theWorkspace)
					passesOfTheWorkspace(t, h, 1)
				}

				// Act: the next daemon raises it.
				succeed(t, h)

				// Assert
				wantPasses := 1
				if tt.wantAgain {
					wantPasses = 2
				}
				passesOfTheWorkspace(t, h, wantPasses)
			})
		}
	}
}

func TestAWorkspaceDisabledBeforeItsAdoptionHasNoPass(t *testing.T) {
	// Arrange
	h := newHarness(t)
	parkAtGate(h)
	waiting, ends := unadopted(h)
	submitAgents(t, h, "t1")
	<-waiting
	h.disable(true)

	// Act
	ends <- adoption{served: true}

	// Assert
	passesOfTheWorkspace(t, h, 0)
	waitsUnder(t, h, "t1", promptstate.WaitColdGate)
	if got := h.gatePass.toldFailed(); len(got) != 0 {
		t.Fatalf("told = %+v, want nobody told", got)
	}
}

func TestASpentPassThatCannotBeRecordedIsSurfaced(t *testing.T) {
	// Arrange
	h := newHarness(t)
	parkAtGate(h)
	h.db.spendErr = errors.New("database is locked")
	h.gatePass.run = func(ids.WorkspaceID) GatePass {
		return GatePass{End: GatePassFailed, Err: errors.New("the summarizer refused")}
	}

	// Act
	submitAgents(t, h, "t1")
	passesOfTheWorkspace(t, h, 1)

	// Assert: recorded, and the sender is told all the same.
	rec, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opGatePass,
		Message: "could not record that the prompts' pass of the cold gate failed; a later daemon may make it again"})
	if !ok || rec.Context["cause"] != "database is locked" {
		t.Fatalf("records = %+v, want the failed write at ERROR with its cause", h.log.Records())
	}
	if got := h.gatePass.toldFailed(); len(got) != 1 {
		t.Fatalf("told = %+v, want the sender told", got)
	}
}

func TestAGateRaisedDrivesOnlyAnAgentsPromptAlreadyWaitingAtIt(t *testing.T) {
	agent, daemon := agentSubmission("t1", "").Origin.String(), notice("t1").Origin.String()
	tests := []struct {
		name string
		edge arrivalEdge
		wait promptstate.ArrivalWait
		want bool
	}{
		{name: "an agent's prompt at the gate", edge: arrivalGateRaised, wait: promptstate.ArrivalWait{Reason: promptstate.WaitColdGate, Origin: agent}, want: true},
		{name: "a daemon notice at the gate", edge: arrivalGateRaised, wait: promptstate.ArrivalWait{Reason: promptstate.WaitColdGate, Origin: daemon}},
		{name: "a daemon notice waiting on the session", edge: arrivalGateRaised, wait: promptstate.ArrivalWait{Reason: promptstate.WaitSession, Origin: daemon}, want: true},
		{name: "an agent's prompt at the gate as the lease changes", edge: arrivalLeaseChanged, wait: promptstate.ArrivalWait{Reason: promptstate.WaitColdGate, Origin: agent}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act, Assert
			if got := tt.edge.drives(tt.wait); got != tt.want {
				t.Fatalf("%s drives %+v = %v, want %v", tt.edge, tt.wait, got, tt.want)
			}
		})
	}
}

func TestThePromptsDrivenToTheGateAsAPassEndedShareOneMore(t *testing.T) {
	tests := []struct {
		name string
		end  adoption
	}{
		{name: "the workspace was transferred away"},
		{name: "the adoption did not come within its bound", end: adoption{err: errors.New("not adopted within the bound")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: t2 and t3 are driven to the gate while t1's pass waits.
			h := newHarness(t)
			parkAtGate(h)
			waiting, ends := unadopted(h)
			submitAgents(t, h, "t1", "t2", "t3")
			<-waiting

			// Act: that wait ends unserved, and the next ends the same way.
			ends <- tt.end
			<-waiting
			ends <- tt.end

			// Assert: the two shared one more wait, and nothing passed.
			passesOfTheWorkspace(t, h, 0)
			if len(waiting) != 0 {
				t.Fatalf("further waits for the adoption = %d, want none", len(waiting))
			}
		})
	}
}

func TestAWorkspaceTakenBackOverAStandingGatePassesItAsItsLeaseEnds(t *testing.T) {
	// Arrange: the transfer refused the pass, and its lease stands.
	h := newHarness(t)
	parkAtGate(h)
	waiting, ends := unadopted(h)
	submitAgents(t, h, "t1")
	<-waiting
	ends <- adoption{}
	h.q.gatePasses.Wait()
	h.gatePass.mu.Lock()
	h.gatePass.await = nil
	h.gatePass.mu.Unlock()

	// Act: the transfer failed, and the lease it took is gone.
	h.q.OnLeaseChanged(theWorkspace)

	// Assert
	passesOfTheWorkspace(t, h, 1)
	waitsUnder(t, h, "t1", promptstate.WaitColdGate)
}

func TestALeaseTakenOverAStandingGatePassesNothing(t *testing.T) {
	// Arrange: t1's pass was refused by the transfer.
	h := newHarness(t)
	parkAtGate(h)
	waiting, ends := unadopted(h)
	submitAgents(t, h, "t1")
	<-waiting
	ends <- adoption{}
	h.q.gatePasses.Wait()
	h.lease(sessionstate.HolderRestart, sessionstate.PolicyHold)

	// Act
	h.q.OnLeaseChanged(theWorkspace)

	// Assert
	passesOfTheWorkspace(t, h, 0)
	waitsUnder(t, h, "t1", promptstate.WaitColdGate)
}
