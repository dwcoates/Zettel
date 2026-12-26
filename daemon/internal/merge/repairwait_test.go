package merge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
)

// aLead is the workspace that repairs another's merge.
const aLead ids.WorkspaceID = "ws-fixer"

// errLeft is what a wait answers once its workspace left the daemon.
var errLeft = fmt.Errorf("the workspace was handed to another daemon: %w", sessionapi.ErrWatcherClosed)

// watchedStanding is a fakeStanding that tells asked of every reading of whether
// this daemon serves aLead. A wait reads it once it holds the edge of the next
// change, so a test that heard the reading knows the wait will see what it does.
type watchedStanding struct {
	*fakeStanding
	asked chan struct{}
}

func watchStanding(h *harness) *watchedStanding {
	w := &watchedStanding{fakeStanding: h.standing, asked: make(chan struct{}, 64)}
	h.o.deps.Standing = w
	return w
}

func (w *watchedStanding) ServesWorkspace(ws ids.WorkspaceID) bool {
	serves := w.fakeStanding.ServesWorkspace(ws)
	if ws == aLead {
		w.asked <- struct{}{}
	}
	return serves
}

// follow runs followFixer for theWorkspace's merge on its own goroutine,
// answering its end.
func follow(ctx context.Context, h *harness, fixer ids.WorkspaceID, wait func(bool) (promptstate.TurnClose, error)) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := h.o.followFixer(ctx, theWorkspace, fixer, dlog.Context{}, wait)
		done <- err
	}()
	return done
}

func TestFollowFixerWaitsAgainOnlyForAFixerThatLeft(t *testing.T) {
	broken := errors.New("the turn could not be read")
	tests := []struct {
		name  string
		fixer ids.WorkspaceID
		// first is what the first wait does before it answers firstErr.
		first    func(t *testing.T, h *harness, fixer ids.WorkspaceID)
		firstErr error
		want     []bool
		wantErr  error
	}{
		{name: "a wait that ends is the answer", fixer: aLead, want: []bool{false}},
		{name: "a fixer that never left fails the wait", fixer: aLead, firstErr: broken, want: []bool{false}, wantErr: broken},
		{name: "a watcher closed under a fixer that never left fails the wait", fixer: aLead, firstErr: errLeft, want: []bool{false}, wantErr: errLeft},
		{name: "a fixer that left and came back is followed again", fixer: aLead, firstErr: errLeft, want: []bool{false, true},
			first: func(t *testing.T, h *harness, fixer ids.WorkspaceID) {
				if err := h.o.SuspendForTransfer(context.Background(), fixer); err != nil {
					t.Errorf("SuspendForTransfer: %v", err)
				}
				if err := h.o.AdoptWorkspace(context.Background(), fixer); err != nil {
					t.Errorf("AdoptWorkspace: %v", err)
				}
			}},
		{name: "another workspace's leaving excuses no failure", fixer: aLead, firstErr: errLeft, want: []bool{false}, wantErr: errLeft,
			first: func(t *testing.T, h *harness, _ ids.WorkspaceID) {
				if err := h.o.SuspendForTransfer(context.Background(), "ws-other"); err != nil {
					t.Errorf("SuspendForTransfer: %v", err)
				}
			}},
		{name: "a merge repaired in its own workspace waits once", fixer: theWorkspace, firstErr: errLeft, want: []bool{false}, wantErr: errLeft,
			first: func(t *testing.T, h *harness, fixer ids.WorkspaceID) {
				if err := h.o.SuspendForTransfer(context.Background(), fixer); err != nil {
					t.Errorf("SuspendForTransfer: %v", err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			var waits []bool
			wait := func(again bool) (promptstate.TurnClose, error) {
				waits = append(waits, again)
				if len(waits) > 1 {
					return promptstate.CloseCompleted, nil
				}
				if tt.first != nil {
					tt.first(t, h, tt.fixer)
				}
				return promptstate.CloseCompleted, tt.firstErr
			}

			// Act
			err := receiveWithin(t, follow(context.Background(), h, tt.fixer, wait), "the repair's end")

			// Assert
			if !errors.Is(err, tt.wantErr) || !slices.Equal(waits, tt.want) {
				t.Fatalf("followFixer = %v after waits %v, want %v after %v", err, waits, tt.wantErr, tt.want)
			}
		})
	}
}

func TestFollowFixerWaitsForAFixerThisDaemonDoesNotDrive(t *testing.T) {
	tests := []struct {
		name string
		// away takes the fixer from this daemon, and back returns it.
		away, back func(t *testing.T, h *harness)
	}{
		{name: "one adopted by a handover",
			away: func(_ *testing.T, h *harness) { h.standing.serve(aLead, false) },
			back: func(t *testing.T, h *harness) {
				h.standing.serve(aLead, true)
				if err := h.o.AdoptWorkspace(context.Background(), aLead); err != nil {
					t.Fatalf("AdoptWorkspace: %v", err)
				}
			}},
		{name: "one a takeover made this daemon's",
			away: func(_ *testing.T, h *harness) { h.standing.serve(aLead, false) },
			back: func(_ *testing.T, h *harness) {
				h.standing.serve(aLead, true)
				h.o.ServingWidened(context.Background())
			}},
		{name: "one back though its merges could not be read",
			away: func(t *testing.T, h *harness) {
				if err := h.o.SuspendForTransfer(context.Background(), aLead); err != nil {
					t.Fatalf("SuspendForTransfer: %v", err)
				}
			},
			back: func(t *testing.T, h *harness) {
				h.db.mu.Lock()
				h.db.allQueuesErr = errors.New("the queues cannot be read")
				h.db.mu.Unlock()
				if err := h.o.AdoptWorkspace(context.Background(), aLead); err == nil {
					t.Fatal("AdoptWorkspace read merge queues that cannot be read")
				}
			}},
		{name: "one whose restart is under way",
			away: func(t *testing.T, h *harness) {
				if err := h.o.SuspendForRestart(context.Background(), aLead); err != nil {
					t.Fatalf("SuspendForRestart: %v", err)
				}
			},
			back: func(t *testing.T, h *harness) {
				if err := h.o.ResumeAfterRestart(context.Background(), aLead); err != nil {
					t.Fatalf("ResumeAfterRestart: %v", err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.away(t, h)
			standing := watchStanding(h)
			back := make(chan struct{})
			early := false
			done := follow(context.Background(), h, aLead, func(bool) (promptstate.TurnClose, error) {
				select {
				case <-back:
				default:
					early = true
				}
				return promptstate.CloseCompleted, nil
			})

			receiveWithin(t, standing.asked, "the wait finding the workspace away")

			// Act
			close(back)
			tt.back(t, h)

			// Assert
			if err := receiveWithin(t, done, "the repair's end once its workspace is here"); err != nil || early {
				t.Fatalf("followFixer = %v, waited before the workspace was here = %v; want its turn followed once it is", err, early)
			}
		})
	}
}

func TestFollowFixerEndsWithItsMergeWhileTheFixerIsAway(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.standing.serve(aLead, false)
	standing := watchStanding(h)
	ctx, cancel := context.WithCancelCause(context.Background())
	waited := false
	done := follow(ctx, h, aLead, func(bool) (promptstate.TurnClose, error) {
		waited = true
		return promptstate.CloseCompleted, nil
	})

	receiveWithin(t, standing.asked, "the wait finding the workspace away")

	// Act
	cancel(errHandedOver)

	// Assert
	if err := receiveWithin(t, done, "the wait ending with its merge"); !errors.Is(err, errHandedOver) || waited {
		t.Fatalf("followFixer = %v, waited on the turn = %v; want the merge's own cause and no wait", err, waited)
	}
}

// TestAHandoverThatMovesTheLeadLeavesTheMergeItRepairsOutOfLine pins that the
// lead's leaving ends no repair: its turn goes on under the next daemon, so
// the merge stays out of line, holding its slot, and nothing is recorded as
// a failure (2026-12-25 20:28:33, feed-tests-to-units).
func TestAHandoverThatMovesTheLeadLeavesTheMergeItRepairsOutOfLine(t *testing.T) {
	// Arrange: the merge out of line, its repair under way in the lead's session.
	c := stepAsideScenario(t)
	h := c.h
	h.o.mu.Lock()
	doc := h.o.remediating[theWorkspace].doc
	h.o.mu.Unlock()
	doc.Fixer = string(aLead)
	h.db.mu.Lock()
	h.db.turns[aLead] = []promptstate.Turn{{ID: ids.TurnID(doc.Turn), Workspace: aLead}}
	h.db.mu.Unlock()
	standing := watchStanding(h)
	left := make(chan struct{})
	h.o.deps.AwaitTurnEnd = func(context.Context, ids.WorkspaceID, ids.TurnID) (promptstate.TurnClose, error) {
		if err := h.o.SuspendForTransfer(context.Background(), aLead); err != nil {
			t.Errorf("SuspendForTransfer: %v", err)
		}
		close(left)
		return 0, errLeft
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})

	// Act
	go func() {
		defer close(ended)
		h.o.waitThenReturn(ctx, theWorkspace, h.repoKey(), doc)
	}()
	receiveWithin(t, left, "the lead leaving")
	receiveWithin(t, standing.asked, "the wait's first look for the lead")
	receiveWithin(t, standing.asked, "the wait telling the lead's leaving from a failure")
	receiveWithin(t, standing.asked, "the wait standing by for the lead's return")
	cancel()
	receiveWithin(t, ended, "the wait ending with its merge's own move")

	// Assert
	queue, err := h.db.MergeQueue(context.Background(), h.repoKey())
	if err != nil {
		t.Fatalf("MergeQueue: %v", err)
	}
	if !slices.ContainsFunc(queue, func(e mergestate.MergeQueueEntry) bool {
		return e.Workspace == theWorkspace && e.State == mergestate.MergeRemediating
	}) {
		t.Fatalf("queue = %+v, want the merge still out of line under its repair", queue)
	}
	if loggedLike(h, logLike{level: "error", op: opRemediate, text: "could not deliver or follow the repairing turn"}) {
		t.Fatal("the lead's leaving was recorded as a failed repair")
	}
}

// TestARepairInPlaceIsFollowedAgainOnceTheLeadIsBack pins both waits a merge at
// the head makes on the lead: the one that submits its brief, and the one
// that takes a recorded turn up again.
func TestARepairInPlaceIsFollowedAgainOnceTheLeadIsBack(t *testing.T) {
	tests := []struct {
		name string
		wait func(r *run) (promptstate.TurnClose, error)
	}{
		{name: "a brief submitted at the head", wait: func(r *run) (promptstate.TurnClose, error) {
			return r.handOffInPlace(context.Background(), AsideForTests, "turn-repair", "fix it", func(d *progressDoc) { d.Turn = "turn-repair" })
		}},
		{name: "a recorded repair taken up again", wait: func(r *run) (promptstate.TurnClose, error) {
			return r.reattachRepair(context.Background(), &progressDoc{Fixer: string(aLead), Turn: "turn-repair"}, "fix it", AsideForTests)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a batch of several with no mediator, whose lead repairs it.
			b := batching(t, "a", "b")
			b.repairs, b.leadRepairs = "a", true
			h := b.h
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Batch = &mergestate.QueueBatch{}
				for _, name := range []string{"a", "b"} {
					entry, _ := b.entryOf(t, ids.WorkspaceID("ws-"+name))
					m.Batch.Members = append(m.Batch.Members, mergestate.BatchMember{Workspace: entry.Workspace, Name: name, Branch: name, EnqueuedAt: entry.EnqueuedAt})
				}
			})
			// A WAITING MEMBER'S RUN, which writes no progress record.
			r := h.o.newBackgroundRun(context.Background(), func(error) {}, h.repoKey(), "ws-a", 0)
			waits := 0
			h.o.deps.AwaitTurnEnd = func(_ context.Context, ws ids.WorkspaceID, turn ids.TurnID) (promptstate.TurnClose, error) {
				waits++
				if ws != aLead || turn != "turn-repair" {
					t.Errorf("waited on (%q, %q), want the lead's repairing turn", ws, turn)
				}
				if waits > 1 {
					return promptstate.CloseCompleted, nil
				}
				h.db.mu.Lock()
				h.db.turns[aLead] = []promptstate.Turn{{ID: turn, Workspace: aLead}}
				h.db.mu.Unlock()
				if err := h.o.SuspendForTransfer(context.Background(), aLead); err != nil {
					t.Errorf("SuspendForTransfer: %v", err)
				}
				if err := h.o.AdoptWorkspace(context.Background(), aLead); err != nil {
					t.Errorf("AdoptWorkspace: %v", err)
				}
				return 0, errLeft
			}

			// Act
			closed, err := tt.wait(r)

			// Assert
			if err != nil || closed != promptstate.CloseCompleted || waits != 2 {
				t.Fatalf("the repair ended (%v, %v) after %d waits, want its turn's end on the second", closed, err, waits)
			}
		})
	}
}
