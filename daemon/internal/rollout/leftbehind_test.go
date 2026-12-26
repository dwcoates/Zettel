package rollout

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// leaseOf is a lease HOLDER took on WS in a process that has ended.
func leaseOf(ws ids.WorkspaceID, holder sessionstate.LeaseHolder) sessionstate.Lease {
	return sessionstate.Lease{ID: "dead", Workspace: ws, Holder: holder, Policy: sessionstate.PolicyHold}
}

// toldOfLease reports whether the prompt queue was told WS's lease changed.
func toldOfLease(h *harness, ws ids.WorkspaceID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.leaseChanged, ws)
}

func TestTheLastDaemonReleasesTheLeasesDeadDaemonsLeft(t *testing.T) {
	tests := []struct {
		name   string
		holder sessionstate.LeaseHolder
		queued bool
		want   bool
	}{
		{name: "a drain's", holder: sessionstate.HolderDrain, want: true},
		{name: "a park's", holder: sessionstate.HolderHibernate, want: true},
		{name: "a finish's", holder: sessionstate.HolderFinish, want: true},
		{name: "a merge's that no queue entry names", holder: sessionstate.HolderMerge, want: true},
		{name: "a queued merge's, which its resume adopts", holder: sessionstate.HolderMerge, queued: true},
		{name: "a park's in a workspace whose merge is queued", holder: sessionstate.HolderHibernate, queued: true, want: true},
		{name: "a handover's hold, which an adoption may still drain", holder: sessionstate.HolderRestart},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			var published []ids.WorkspaceID
			h := newLeft(t, db, func(d *Deps) {
				d.PublishHost = func(ws ids.WorkspaceID) { published = append(published, ws) }
			})
			ws, _ := h.workspace(t)
			db.foreign = []sessionstate.Lease{leaseOf(ws, tt.holder)}
			if tt.queued {
				db.queues = map[mergestate.RepoKey][]mergestate.MergeQueueEntry{"repo": {{Workspace: ws}}}
			}

			// Act
			h.c.releaseDeadLeases(context.Background(), lastdaemontest.Last(t, string(selfInstance)), nil)

			// Assert
			if got := slices.Contains(db.releasedLeases, "dead"); got != tt.want {
				t.Fatalf("released = %v, want %v", got, tt.want)
			}
			if got := toldOfLease(h, ws); got != tt.want {
				t.Fatalf("prompt queue told = %v, want %v", got, tt.want)
			}
			if got := slices.Contains(published, ws); got != tt.want {
				t.Fatalf("composer told = %v, want %v", got, tt.want)
			}
			if got := loggedError(h.log, opDeadLeases, "released a lease that outlived the process that took it"); got != tt.want {
				t.Fatalf("recorded at ERROR = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestADeadDaemonsLeaseThatCannotBeReleasedIsRecorded(t *testing.T) {
	tests := []struct {
		name, message string
		db            leftDB
	}{
		{name: "the queues cannot be read", db: leftDB{queuesErr: errFake}, message: "could not read the merge queues, so the leases dead daemons left stand until the next boot"},
		{name: "the leases cannot be read", db: leftDB{foreignErr: errFake}, message: "could not read the leases dead daemons may have left; they stand until the next boot"},
		{name: "the release fails", db: leftDB{releaseLeaseErr: errFake}, message: "a lease whose owning process is gone could not be released; its workspace takes no prompt until the next boot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := tt.db
			h := newLeft(t, &db)
			ws, _ := h.workspace(t)
			db.foreign = []sessionstate.Lease{leaseOf(ws, sessionstate.HolderDrain)}

			// Act
			h.c.releaseDeadLeases(context.Background(), lastdaemontest.Last(t, string(selfInstance)), nil)

			// Assert
			if !loggedErrorWith(h.log, opDeadLeases, tt.message, errFake.Error()) {
				t.Fatalf("records = %+v, want %q at ERROR with its cause", records(h.log, opDeadLeases), tt.message)
			}
			if len(db.releasedLeases) != 0 || toldOfLease(h, ws) {
				t.Fatalf("released = %v, want none and the prompt queue told nothing", db.releasedLeases)
			}
		})
	}
}

// A LEASE THIS DAEMON TOOK OR LET GO AFTER IT READ THE LEASES is nothing a dead
// daemon left: the store releases none, and nobody is told of one.
func TestALeaseNoDeadDaemonLeftAnyMoreIsNotReported(t *testing.T) {
	// Arrange
	db := &leftDB{leaseNotLeft: true}
	h := newLeft(t, db)
	ws, _ := h.workspace(t)
	db.foreign = []sessionstate.Lease{leaseOf(ws, sessionstate.HolderDrain)}

	// Act
	h.c.releaseDeadLeases(context.Background(), lastdaemontest.Last(t, string(selfInstance)), nil)

	// Assert
	if toldOfLease(h, ws) || loggedError(h.log, opDeadLeases, "") {
		t.Fatalf("prompt queue told %v, records %+v; want neither", toldOfLease(h, ws), records(h.log, opDeadLeases))
	}
}

func TestNothingADeadDaemonLeftIsTouchedWithoutAProof(t *testing.T) {
	tests := []struct {
		name string
		act  func(h *harness, ws ids.WorkspaceID)
	}{
		{name: "its leases", act: func(h *harness, _ ids.WorkspaceID) {
			h.c.releaseDeadLeases(context.Background(), lastdaemon.Last{}, nil)
		}},
		{name: "every move left part way", act: func(h *harness, _ ids.WorkspaceID) {
			h.c.finishInterruptedMoves(context.Background(), lastdaemon.Last{}, nil)
		}},
		{name: "one workspace's move left part way", act: func(h *harness, ws ids.WorkspaceID) {
			h.c.finishInterruptedMoveOf(context.Background(), lastdaemon.Ended{}, ws, nil)
		}},
		{name: "the rest of the last daemon's work", act: func(h *harness, _ ids.WorkspaceID) {
			h.c.finishAsLast(context.Background(), lastdaemon.Last{}, nil)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			db.foreign = []sessionstate.Lease{leaseOf(ws, sessionstate.HolderDrain)}

			// Act
			tt.act(h, ws)

			// Assert
			if applied, settled := h.moves.ran(); len(applied) != 0 || settled != 0 || len(db.releasedLeases) != 0 || len(h.merges.called()) != 0 {
				t.Fatalf("moves %v, directories settled %d, leases %v, merge calls %v; want nothing touched", applied, settled, db.releasedLeases, h.merges.called())
			}
			if !loggedError(h.log, opAdopt, "refused to touch what another daemon may hold, with no proof that it has ended") {
				t.Fatalf("records = %+v, want the refusal at ERROR", records(h.log, opAdopt))
			}
		})
	}
}

// movedPartWay is a workspace nobody serves and no shim runs in, whose move a
// dead daemon began and left owed in DB.
func movedPartWay(t *testing.T, h *harness, db *leftDB) ids.WorkspaceID {
	t.Helper()
	ws := orphan(t, h)
	releaseServing(t, h, ws)
	lockOf(t, h, ws, sessionlock.StateFree)
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	db.moves = append(db.moves, workspacestate.OwedMove{Workspace: ws, From: workspacestate.MoveTarget{Dir: record.Dir}, To: workspacestate.MoveTarget{Dir: record.Dir + "-renamed"}, Moving: true})
	h.moves.onApplied = func(ended ids.WorkspaceID) {
		db.moves = slices.DeleteFunc(db.moves, func(m workspacestate.OwedMove) bool { return m.Workspace == ended })
	}
	return ws
}

// finishers are the two ways a move left part way is finished: every one by the
// last daemon, and one of a daemon proven ended.
var finishers = map[string]func(t *testing.T, h *harness, ws ids.WorkspaceID){
	"by the last daemon": func(t *testing.T, h *harness, _ ids.WorkspaceID) {
		h.c.finishInterruptedMoves(context.Background(), lastdaemontest.Last(t, string(selfInstance)), nil)
	},
	"by the end of the daemon that served it": func(t *testing.T, h *harness, ws ids.WorkspaceID) {
		h.c.finishInterruptedMoveOf(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), ws, nil)
	},
}

// A MOVE IS NEVER FINISHED UNDER A SHIM, nor where one cannot be ruled out.
func TestAMoveLeftPartWayIsFinishedOnlyWhereNoShimRuns(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness, db *leftDB, ws ids.WorkspaceID)
		want    bool
	}{
		{name: "no shim runs there", arrange: func(*testing.T, *harness, *leftDB, ids.WorkspaceID) {}, want: true},
		{name: "its steps never began", arrange: func(_ *testing.T, _ *harness, db *leftDB, _ ids.WorkspaceID) { db.moves[0].Moving = false }},
		{name: "a shim serves the workspace here", arrange: func(t *testing.T, h *harness, _ *leftDB, ws ids.WorkspaceID) {
			record, err := h.db.Workspace(context.Background(), ws)
			if err != nil {
				t.Fatalf("Workspace: %v", err)
			}
			h.serveLive(t, record)
		}},
		{name: "a shim nothing serves holds the directory", arrange: func(t *testing.T, h *harness, _ *leftDB, ws ids.WorkspaceID) {
			lockOf(t, h, ws, sessionlock.StateHeld)
		}},
		{name: "the directory's lock cannot be read", arrange: func(_ *testing.T, h *harness, db *leftDB, _ ids.WorkspaceID) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.lockErr[db.moves[0].From.Dir] = errFake
		}},
		{name: "nothing can probe the lock", arrange: func(_ *testing.T, h *harness, _ *leftDB, _ ids.WorkspaceID) { h.c.deps.LockProbe = nil }},
		{name: "the directory was moved already", arrange: func(t *testing.T, h *harness, db *leftDB, ws ids.WorkspaceID) {
			lockOf(t, h, ws, sessionlock.StateHeld)
			if err := os.RemoveAll(db.moves[0].From.Dir); err != nil {
				t.Fatalf("RemoveAll: %v", err)
			}
		}, want: true},
	}
	for _, tt := range tests {
		for by, finish := range finishers {
			t.Run(tt.name+", "+by, func(t *testing.T) {
				// Arrange
				db := &leftDB{}
				h := newLeft(t, db)
				ws := movedPartWay(t, h, db)
				tt.arrange(t, h, db, ws)

				// Act
				finish(t, h, ws)

				// Assert
				applied, _ := h.moves.ran()
				if got := slices.Equal(applied, []ids.WorkspaceID{ws}); got != tt.want {
					t.Fatalf("moves finished = %v, want it finished %v", applied, tt.want)
				}
			})
		}
	}
}

// startsAndMoves are the holds of a workspace's starts, their ends and the moves
// run, in order.
func startsAndMoves(h *harness) []string {
	return slices.DeleteFunc(h.order.Taken(), func(step string) bool {
		return step != "hold_starts" && step != "move" && step != "release_starts"
	})
}

// THE WORKSPACE'S STARTS ARE HELD ACROSS THE PROBE AND THE MOVE: a session
// started between them would run in the directory being moved.
func TestAMoveLeftPartWayIsFinishedWithTheWorkspacesStartsHeld(t *testing.T) {
	for by, finish := range finishers {
		t.Run(by, func(t *testing.T) {
			// Arrange: the directory's lock is taken as free only once the starts
			// are held.
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			lockOf(t, h, ws, sessionlock.StateHeld)
			h.fleet.onHoldStarts = func(held ids.WorkspaceID) { lockOf(t, h, held, sessionlock.StateFree) }

			// Act
			finish(t, h, ws)

			// Assert
			if applied, _ := h.moves.ran(); !slices.Equal(applied, []ids.WorkspaceID{ws}) {
				t.Fatalf("moves finished = %v, want it finished on a probe made under the hold", applied)
			}
			if got := startsAndMoves(h); !slices.Equal(got, []string{"hold_starts", "move", "release_starts"}) {
				t.Fatalf("order = %v, want the move inside the hold", got)
			}
		})
	}
}

func TestAMoveEndedBeforeItsStartsWereHeldIsNotRunAgain(t *testing.T) {
	// Arrange: a bounce of this daemon's own ends the move first.
	db := &leftDB{}
	h := newLeft(t, db)
	ws := movedPartWay(t, h, db)
	h.fleet.onHoldStarts = func(ids.WorkspaceID) { db.moves = nil }

	// Act
	h.c.finishInterruptedMoveOf(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), ws, nil)

	// Assert
	if applied, _ := h.moves.ran(); len(applied) != 0 {
		t.Fatalf("moves finished = %v, want none", applied)
	}
	if got := startsAndMoves(h); !slices.Equal(got, []string{"hold_starts", "release_starts"}) {
		t.Fatalf("order = %v, want the starts let go", got)
	}
}

// heldByAStart makes a start hold every workspace until END is called, which the
// test's end does too.
func heldByAStart(t *testing.T, h *harness) (end func()) {
	t.Helper()
	ends := make(chan struct{})
	h.fleet.startEnds = ends
	end = sync.OnceFunc(func() { close(ends) })
	t.Cleanup(end)
	return end
}

// directoriesSettled receives once for each time the directories left alone are
// settled, which a second try does last.
func directoriesSettled(h *harness) <-chan struct{} {
	settled := make(chan struct{}, 16)
	h.moves.onSettled = func() { settled <- struct{}{} }
	return settled
}

const moveTriedAgain = "a session is being started, replaced or removed where a move was left part way; the move is tried again once that ends"

// THE FIRST TRY NEVER WAITS ON A START, which its shim's attach can hold without
// bound, AND THE SECOND COMES AS THAT START ENDS, whatever else the takeover
// still waits for.
func TestAMoveAStartHeldOffIsFinishedOnceTheStartEnds(t *testing.T) {
	for by, finish := range finishers {
		t.Run(by, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			endStart := heldByAStart(t, h)
			settled := directoriesSettled(h)

			// Act
			finish(t, h, ws)

			// Assert
			if applied, _ := h.moves.ran(); len(applied) != 0 {
				t.Fatalf("moves finished = %v during the start, want none", applied)
			}
			if !hasRecord(h, opOwedMove, dlog.LevelInfo, moveTriedAgain) {
				t.Fatalf("records = %+v, want the second try announced", records(h.log, opOwedMove))
			}

			// Act
			endStart()
			<-settled

			// Assert
			if applied, _ := h.moves.ran(); !slices.Equal(applied, []ids.WorkspaceID{ws}) {
				t.Fatalf("moves finished = %v, want the one move, once", applied)
			}
			if got := startsAndMoves(h); !slices.Equal(got, []string{"hold_starts", "move", "release_starts"}) {
				t.Fatalf("order = %v, want the move inside the hold", got)
			}
		})
	}
}

// THE TAKEOVER GOES ON BESIDE THE START: it settles, and the last daemon's work
// is done, while the move still waits.
func TestATakeoverSettlesWhileAMoveWaitsForAStart(t *testing.T) {
	// Arrange
	db := &leftDB{}
	h := newLeft(t, db)
	ws := movedPartWay(t, h, db)
	endStart := heldByAStart(t, h)
	settled := directoriesSettled(h)

	// Act
	takeOver(h)
	<-h.servingSettled
	<-settled

	// Assert
	if applied, _ := h.moves.ran(); len(applied) != 0 {
		t.Fatalf("moves finished = %v during the start, want none", applied)
	}

	// Act
	endStart()
	<-settled

	// Assert
	if applied, _ := h.moves.ran(); !slices.Equal(applied, []ids.WorkspaceID{ws}) {
		t.Fatalf("moves finished = %v, want the one move, once", applied)
	}
}

// THE SECOND TRY IS ONE TRY: what it finds is what the first would have found.
func TestAMoveAStartHeldOffStaysOwedUnderAShimThatRunsByThen(t *testing.T) {
	// Arrange
	db := &leftDB{}
	h := newLeft(t, db)
	ws := movedPartWay(t, h, db)
	endStart := heldByAStart(t, h)
	settled := directoriesSettled(h)
	h.c.finishInterruptedMoveOf(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), ws, nil)
	lockOf(t, h, ws, sessionlock.StateHeld)

	// Act
	endStart()
	<-settled

	// Assert
	if applied, _ := h.moves.ran(); len(applied) != 0 {
		t.Fatalf("moves finished = %v, want none under a shim", applied)
	}
	if !hasRecord(h, opOwedMove, dlog.LevelInfo, "a shim may run where a move was left part way; the move stays owed") {
		t.Fatalf("records = %+v, want the move said to stay owed", records(h.log, opOwedMove))
	}
}

// THE WAIT ENDS WITH THE DAEMON: its end ends every start, and nothing is moved
// after it.
func TestAMoveAStartHeldOffStaysOwedOnceTheDaemonEnds(t *testing.T) {
	// Arrange
	db := &leftDB{}
	h := newLeft(t, db)
	ws := movedPartWay(t, h, db)
	endStart := heldByAStart(t, h)
	h.c.finishInterruptedMoveOf(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), ws, nil)

	// Act
	h.endLifetime()
	endStart()
	awaitRecord(t, h, opOwedMove, "the daemon stood down before the workspace of a move left part way was let go; the move stays owed")

	// Assert
	if applied, _ := h.moves.ran(); len(applied) != 0 {
		t.Fatalf("moves finished = %v, want none after the daemon's end", applied)
	}
	if got := startsAndMoves(h); !slices.Equal(got, []string{"hold_starts", "release_starts"}) {
		t.Fatalf("order = %v, want the starts let go", got)
	}
}

const moveWaitsForHandover = "this daemon is handing over itself, so a move left part way waits for that handover to end"

// THE MOVE IS THE NEWEST DAEMON'S TO FINISH, and a handover's transfers take the
// starts this wait must not hold.
func TestAMoveAStartHeldOffWaitsForThisDaemonsOwnHandover(t *testing.T) {
	tests := []struct {
		name string
		end  func(h *harness, slot *handoverSlot)
		// message is the last record of the wait.
		message string
		want    []string
	}{
		{name: "abandoned", end: func(h *harness, slot *handoverSlot) { h.c.abandonHandover(context.Background(), slot, nil, errFake) },
			message: "finished a move that was left part way",
			want:    []string{"hold_starts", "release_starts", "hold_starts", "move"}},
		{name: "ended with the daemon", end: func(h *harness, _ *handoverSlot) { h.endLifetime() },
			message: "the daemon's lifetime ended before a move left part way was tried again; it stays owed",
			want:    []string{"hold_starts", "release_starts"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the handover begins while the start still holds the move off.
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			endStart := heldByAStart(t, h)
			h.c.finishInterruptedMoveOf(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), ws, nil)
			slot := sealedFor(t, h)

			// Act
			endStart()
			awaitRecord(t, h, opAdopt, moveWaitsForHandover)

			// Assert
			if got := startsAndMoves(h); !slices.Equal(got, []string{"hold_starts", "release_starts"}) {
				t.Fatalf("order = %v during the handover, want the starts let go and nothing moved", got)
			}

			// Act
			tt.end(h, slot)
			awaitRecord(t, h, opOwedMove, tt.message)

			// Assert: the last release may still be under way.
			if got := startsAndMoves(h); len(got) < len(tt.want) || !slices.Equal(got[:len(tt.want)], tt.want) {
				t.Fatalf("order = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAMoveLeftPartWayReadCutShortByTheDaemonsEndIsNoError(t *testing.T) {
	tests := []struct {
		name, message string
		read          func(h *harness, ctx context.Context, ws ids.WorkspaceID)
	}{
		{name: "every move", read: func(h *harness, ctx context.Context, _ ids.WorkspaceID) {
			h.c.finishInterruptedMoves(ctx, lastdaemontest.Last(t, string(selfInstance)), nil)
		}, message: "the daemon stood down before the moves a dead daemon may have left part way were listed; they stay owed"},
		{name: "one workspace's", read: func(h *harness, ctx context.Context, ws ids.WorkspaceID) {
			h.c.finishInterruptedMoveOf(ctx, lastdaemontest.Ended(t, string(elderInstance)), ws, nil)
		}, message: "the daemon stood down before it read whether a dead daemon left the workspace's move part way; it stays owed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			db.movesErr = context.Canceled
			ctx, end := context.WithCancel(context.Background())
			end()

			// Act
			tt.read(h, ctx, ws)

			// Assert
			if loggedError(h.log, opOwedMove, "") || !hasRecord(h, opOwedMove, dlog.LevelInfo, tt.message) {
				t.Fatalf("records = %+v, want %q and no ERROR", records(h.log, opOwedMove), tt.message)
			}
		})
	}
}

func TestAMoveLeftPartWayThatCannotBeFinishedIsRecorded(t *testing.T) {
	last, ended := finishers["by the last daemon"], finishers["by the end of the daemon that served it"]
	tests := []struct {
		name, message, level string
		finish               func(t *testing.T, h *harness, ws ids.WorkspaceID)
		movesErr, applyErr   error
	}{
		{name: "the moves cannot be listed", finish: last, movesErr: errFake, level: dlog.LevelError, message: "could not list the moves a dead daemon may have left part way; they stay owed"},
		{name: "the workspace's move cannot be read", finish: ended, movesErr: errFake, level: dlog.LevelError, message: "could not read whether a dead daemon left the workspace's move part way; it stays owed"},
		{name: "the move fails, which the verbs record at ERROR", finish: last, applyErr: errFake, level: dlog.LevelDebug, message: "a move left part way could not be finished; it stays owed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			db.movesErr, h.moves.applyErr = tt.movesErr, tt.applyErr

			// Act
			tt.finish(t, h, ws)

			// Assert
			rec, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Operation: opOwedMove, Level: tt.level, Message: tt.message})
			if cause, _ := rec.Context["cause"].(string); !found || !strings.Contains(cause, errFake.Error()) {
				t.Fatalf("records = %+v, want %q at %s with its cause", records(h.log, opOwedMove), tt.message, tt.level)
			}
			if applied, _ := h.moves.ran(); tt.movesErr != nil && len(applied) != 0 {
				t.Fatalf("moves finished = %v, want none from a read that failed", applied)
			}
		})
	}
}

// WHAT A DEAD DAEMON LEFT IS PUT RIGHT ONCE THIS ONE IS THE LAST, and not while
// an older one still runs.
func TestTheLastDaemonPutsRightWhatDeadDaemonsLeft(t *testing.T) {
	tests := []struct {
		name  string
		elder bool
	}{
		{name: "at a takeover beside no elder"},
		{name: "once the last elder has ended", elder: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db, ended := &leftDB{}, make(chan struct{})
			var opts []func(*Deps)
			if tt.elder {
				opts = append(opts, withElder(t, ended))
			}
			h := newLeft(t, db, opts...)
			ws := movedPartWay(t, h, db)
			db.foreign = []sessionstate.Lease{leaseOf(ws, sessionstate.HolderDrain)}

			// Act
			takeOver(h)

			// Assert: an elder that runs may still hold any of it.
			if tt.elder {
				if applied, settled := h.moves.ran(); len(applied) != 0 || settled != 0 || slices.Contains(h.merges.called(), "displaced proven=true") {
					t.Fatalf("moves %v, directories settled %d, merge calls %v beside a running elder; want none", applied, settled, h.merges.called())
				}
			}

			// Act
			<-h.servingSettled
			close(ended)
			<-h.c.eldersGoneSignal()

			// Assert
			applied, settled := h.moves.ran()
			if !slices.Equal(applied, []ids.WorkspaceID{ws}) || settled != 1 {
				t.Fatalf("moves finished = %v, directories settled %d; want the one move and one settle", applied, settled)
			}
			if !slices.Equal(db.releasedLeases, []ids.LeaseID{"dead"}) {
				t.Fatalf("released = %v, want the dead lease", db.releasedLeases)
			}
			calls := h.merges.called()
			displaced := slices.Index(calls, "displaced proven=true")
			if displaced < 0 {
				t.Fatalf("merge calls = %v, want the displaced turns recovered on the proof", calls)
			}
			if tt.elder && !slices.Contains(calls[displaced:], "review") {
				t.Fatalf("merge calls = %v, want the queues reviewed after the displaced turns", calls)
			}
		})
	}
}

// directoryStartsAndMoves is startsAndMoves with the directory's holds and their
// ends.
func directoryStartsAndMoves(h *harness) []string {
	return slices.DeleteFunc(h.order.Taken(), func(step string) bool {
		return !slices.Contains([]string{"hold_directory", "hold_starts", "move", "release_starts", "release_directory"}, step)
	})
}

// THE DIRECTORY IS HELD BEFORE THE STARTS, on the first try and on the second: a
// landing and a purge hold it while they wait for the starts.
func TestAMoveLeftPartWayHoldsTheDirectoryBeforeTheStarts(t *testing.T) {
	want := []string{"hold_directory", "hold_starts", "move", "release_starts", "release_directory"}
	for by, finish := range finishers {
		t.Run("the first try, "+by, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)

			// Act
			finish(t, h, ws)

			// Assert
			if got := directoryStartsAndMoves(h); !slices.Equal(got, want) {
				t.Fatalf("order = %v, want %v", got, want)
			}
		})
		t.Run("the second try, "+by, func(t *testing.T) {
			// Arrange: another step holds the directory at the first.
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			ends := make(chan struct{})
			end := sync.OnceFunc(func() { close(ends) })
			t.Cleanup(end)
			h.moves.dirEnds = ends
			settled := directoriesSettled(h)

			// Act
			finish(t, h, ws)

			// Assert: the takeover went on, with nothing held.
			if got := directoryStartsAndMoves(h); len(got) != 0 {
				t.Fatalf("order = %v while another step held the directory, want nothing held", got)
			}
			if !hasRecord(h, opOwedMove, dlog.LevelInfo, moveTriedAgain) {
				t.Fatalf("records = %+v, want the second try announced", records(h.log, opOwedMove))
			}

			// Act
			end()
			<-settled

			// Assert
			if got := directoryStartsAndMoves(h); !slices.Equal(got, want) {
				t.Fatalf("order = %v, want %v", got, want)
			}
		})
	}
}

// A FIRST TRY THE STARTS HOLD OFF KEEPS NO DIRECTORY for the wait.
func TestAMoveAStartHeldOffLetsTheDirectoryGo(t *testing.T) {
	// Arrange
	db := &leftDB{}
	h := newLeft(t, db)
	ws := movedPartWay(t, h, db)
	endStart := heldByAStart(t, h)
	settled := directoriesSettled(h)

	// Act
	h.c.finishInterruptedMoveOf(context.Background(), lastdaemontest.Ended(t, string(elderInstance)), ws, nil)
	endStart()
	<-settled

	// Assert: the first try's hold ended, and the second took both.
	got := directoryStartsAndMoves(h)
	if count := len(slices.DeleteFunc(slices.Clone(got), func(step string) bool { return step != "release_directory" })); count != 2 || got[len(got)-1] != "release_directory" {
		t.Fatalf("order = %v, want the directory let go by both tries", got)
	}
}

func TestAMoveLeftPartWayWhoseDirectoryCannotBeHeldStaysOwed(t *testing.T) {
	for by, finish := range finishers {
		t.Run(by, func(t *testing.T) {
			// Arrange
			db := &leftDB{}
			h := newLeft(t, db)
			ws := movedPartWay(t, h, db)
			h.moves.holdErr = errFake

			// Act
			finish(t, h, ws)

			// Assert: the verbs recorded the failure, and nothing is tried again.
			rec, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Operation: opOwedMove, Level: dlog.LevelDebug, Message: "a move left part way could not be finished; it stays owed"})
			if cause, _ := rec.Context["cause"].(string); !found || !strings.Contains(cause, errFake.Error()) {
				t.Fatalf("records = %+v, want the move said to stay owed with its cause", records(h.log, opOwedMove))
			}
			if got := directoryStartsAndMoves(h); len(got) != 0 {
				t.Fatalf("order = %v, want nothing held or moved", got)
			}
		})
	}
}
