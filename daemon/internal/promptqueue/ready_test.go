package promptqueue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/networkapi"
	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/netstate"
)

// TestAnEditReadiesTheClassifierOnlyForAPromptItWouldJudge pins which edits
// start a vendor process: one behind a turn a prompt is judged against, and no
// other.
func TestAnEditReadiesTheClassifierOnlyForAPromptItWouldJudge(t *testing.T) {
	const ws = string(theWorkspace)
	tests := []struct {
		name    string
		arrange func(*testing.T, *harness)
		want    []string
	}{
		{name: "a running turn", arrange: func(t *testing.T, h *harness) { running(t, h, "t1", "the work") },
			want: []string{"prepare " + ws + " t1"}},
		{name: "no turn", arrange: func(*testing.T, *harness) {}},
		{name: "no session", arrange: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.q.deps.Watcher = func(ids.WorkspaceID) (Watcher, bool) { return nil, false }
		}},
		{name: "a stopping turn", arrange: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.q.OnTurnStopping(context.Background(), theWorkspace, "t1")
		}},
		{name: "a context cut", arrange: func(_ *testing.T, h *harness) {
			h.beginCut("t1", conversationv1.SessionCommand_SESSION_COMMAND_COMPACT)
		}},
		{name: "a turn that ends as the process starts", arrange: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.judge.onPrepare = h.watcher.idle
		}, want: []string{"prepare " + ws + " t1", "unprepare t1"}},
		{name: "a workspace moved to another daemon", arrange: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.sealed(true)
		}},
		{name: "a workspace that moves as the process starts", arrange: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.judge.onPrepare = func() { h.sealed(true) }
		}, want: []string{"prepare " + ws + " t1", "unprepare t1"}},
		{name: "a workspace whose move was undone", arrange: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.sealed(true)
			h.sealed(false)
		}, want: []string{"prepare " + ws + " t1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)

			// Act
			h.q.ComposerEdited(theWorkspace)

			// Assert
			if got := h.judge.notes(); !slices.Equal(got, tt.want) {
				t.Fatalf("the classifier was told %q, want %q", got, tt.want)
			}
		})
	}
}

// sealed puts theWorkspace behind a move that sealed it, or takes the seal off.
func (h *harness) sealed(on bool) {
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	h.q.stateLocked(theWorkspace).bounce = &pendingBounce{sealed: on}
}

// TestASendsOwnChangeOfTheComposerIsNoTyping pins that emptying the composer,
// which a send does, readies nothing, and that the next edit does.
func TestASendsOwnChangeOfTheComposerIsNoTyping(t *testing.T) {
	tests := []struct {
		name string
		sub  Submission
		// wantFirst is what the first change of the composer after it readies.
		wantFirst int
	}{
		{name: "the person sent it", sub: submission("later", "a follow-up"), wantFirst: 0},
		{name: "an agent sent it", sub: agentSubmission("later", "a follow-up"), wantFirst: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			running(t, h, "running-turn", "the running work")
			h.judge.verdict = classifier.Verdict{Route: classifier.RouteQueue, Reason: "independent"}
			if _, err := h.q.Submit(context.Background(), tt.sub); err != nil {
				t.Fatalf("Submit: %v", err)
			}
			h.q.waitForClassifications()
			prepared := func() (n int) {
				for _, note := range h.judge.notes() {
					if strings.HasPrefix(note, "prepare ") {
						n++
					}
				}
				return n
			}
			before := prepared()

			// Act
			h.q.ComposerEdited(theWorkspace)
			first := prepared() - before
			h.q.ComposerEdited(theWorkspace)
			second := prepared() - before - first

			// Assert
			if first != tt.wantFirst || second != 1 {
				t.Fatalf("the two changes readied %d and %d, want %d and 1", first, second, tt.wantFirst)
			}
		})
	}
}

// TestTheReadyProcessStopsWithWhatItWaitedBehind pins the three ends of the
// wait the queue owns.
func TestTheReadyProcessStopsWithWhatItWaitedBehind(t *testing.T) {
	tests := []struct {
		name string
		end  func(*testing.T, *harness)
		want string
	}{
		{name: "the turn ends", end: func(t *testing.T, h *harness) {
			running(t, h, "t1", "the work")
			h.watcher.idle()
			h.q.OnTurnEnded(theWorkspace, "t1", promptstate.CloseCompleted)
		}, want: "unprepare t1"},
		{name: "the workspace moves to another daemon", end: func(t *testing.T, h *harness) {
			transfer := sealedBusyMove(t, h)
			if _, _, err := h.q.SealMove(context.Background(), theWorkspace); err != nil {
				t.Fatalf("SealMove: %v", err)
			}
			transfer.finish(h, nil)
		}, want: "unprepare running-turn"},
		{name: "the daemon exits", end: func(_ *testing.T, h *harness) { h.q.Drain(time.Second) }, want: "close"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			tt.end(t, h)

			// Assert
			if got := h.judge.notes(); !slices.Contains(got, tt.want) {
				t.Fatalf("the classifier was told %q, want %q among it", got, tt.want)
			}
		})
	}
}

// TestAMovedWorkspaceWithNoTurnStopsNothing pins that a seal of a free
// workspace names no turn.
func TestAMovedWorkspaceWithNoTurnStopsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.q.unprepareMoved(theWorkspace)

	// Assert
	if got := h.judge.notes(); len(got) != 0 {
		t.Fatalf("the classifier was told %q, want nothing", got)
	}
}

// TestEveryVerdictIsTimedByTheProcessThatGaveIt pins the record and the metric
// the hit rate is read from, for a prompt judged against the running turn and
// for one judged against a queued prompt.
func TestEveryVerdictIsTimedByTheProcessThatGaveIt(t *testing.T) {
	failure := errors.New("exit_status: exit status 1")
	const (
		routed       = "the classifier routed the prompt"
		failed       = "the classifier failed; the prompt waits for the running turn to end"
		routedBehind = "the classifier routed the prompt behind a queued prompt"
		failedBehind = "the classifier failed on a prompt behind a queued prompt; it waits its turn"
		offline      = "the classifier failed on a prompt behind a queued prompt because this machine cannot reach the network; it waits its turn"
	)
	tests := []struct {
		name    string
		process classifier.Process
		err     error
		// behind reports that a queued prompt stands ahead.
		behind  bool
		network bool
		level   string
		message string
	}{
		{name: "a ready process routes", process: classifier.ProcessReady, level: "info", message: routed},
		{name: "a cold process routes", process: classifier.ProcessCold, level: "info", message: routed},
		{name: "a ready process fails", process: classifier.ProcessReady, err: failure, level: "error", message: failed},
		{name: "no process was asked", process: classifier.ProcessNone, level: "info", message: routed},
		{name: "a ready process routes behind a queued prompt", process: classifier.ProcessReady, behind: true, level: "info", message: routedBehind},
		{name: "a cold process fails behind a queued prompt", process: classifier.ProcessCold, err: failure, behind: true, level: "error", message: failedBehind},
		{name: "the network fails it behind a queued prompt", process: classifier.ProcessCold, err: failure, behind: true, network: true, level: "info", message: offline},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the judge takes 1.5s of the queue's clock.
			h := newHarness(t)
			if tt.behind {
				olderQueued(t, h)
			} else {
				running(t, h, "running-turn", "the running work")
			}
			before := len(h.verdicts.observed())
			h.judge.verdict = classifier.Verdict{Process: tt.process}
			if tt.err == nil {
				h.judge.verdict.Route, h.judge.verdict.Reason = classifier.RouteQueue, "independent"
			}
			h.judge.err = tt.err
			h.judge.onJudge = func() { h.elapsed.Add(int64(1500 * time.Millisecond)) }
			if tt.network {
				h.network.verdict = netstate.Verdict{Network: true, Evidence: networkapi.EvidenceFaultOpen}
			}

			// Act
			if _, err := h.q.Submit(context.Background(), submission("later", "a follow-up")); err != nil {
				t.Fatalf("Submit: %v", err)
			}
			h.q.waitForClassifications()

			// Assert
			var fields map[string]any
			for _, r := range h.log.Records() {
				if r.Operation == opClassify && r.Message == tt.message && r.Level == tt.level {
					fields = r.Context
				}
			}
			if fields == nil || fields["process"] != tt.process.String() || fields["judge_ms"] != int64(1500) {
				t.Fatalf("records = %+v, want %q at %s naming the %s process and 1500ms", h.log.Records(), tt.message, tt.level, tt.process)
			}
			if tt.err != nil && fields["cause"] != tt.err.Error() {
				t.Fatalf("cause = %v, want the classifier's own", fields["cause"])
			}
			want := []observedVerdict{{process: tt.process, failed: tt.err != nil, took: 1500 * time.Millisecond}}
			if tt.process == classifier.ProcessNone {
				want = nil
			}
			if got := h.verdicts.observed()[before:]; !slices.Equal(got, want) {
				t.Fatalf("timed %+v, want %+v", got, want)
			}
		})
	}
}

// TestAVerdictTheExitCutShortIsNotTimed pins that a daemon's exit is no
// figure of the classifier's.
func TestAVerdictTheExitCutShortIsNotTimed(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.judge.verdict = classifier.Verdict{Process: classifier.ProcessCold}
	h.judge.err = context.Canceled
	ctx, end := context.WithCancelCause(context.Background())
	end(bounce.ErrExiting)

	// Act
	_, _, err := h.q.askJudge(ctx, "the running work", "a follow-up")

	// Assert
	if got := h.verdicts.observed(); err == nil || len(got) != 0 {
		t.Fatalf("askJudge = %v and timed %+v; want its failure, untimed", err, got)
	}
}
