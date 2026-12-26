package merge

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	statepkg "zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
)

// noneAway is an awayOf under which this daemon serves every workspace.
func noneAway(mergestate.MergeQueueEntry) (away, bool) { return away{}, false }

// awayFor is an awayOf under which another daemon serves the workspace of WS's
// merge.
func awayFor(ws ids.WorkspaceID) func(mergestate.MergeQueueEntry) (away, bool) {
	return func(entry mergestate.MergeQueueEntry) (away, bool) {
		if entry.Workspace != ws {
			return away{}, false
		}
		return away{ws: ws, daemon: olderDaemon}, true
	}
}

// closedByLanding is the workspace the merges of these tests close once they
// land.
const closedByLanding = ids.WorkspaceID("ws-closed")

// closesOnLanding makes WS a one-shot whose landing closes closedByLanding,
// which it registers.
func closesOnLanding(h *harness, ws ids.WorkspaceID) {
	h.t.Helper()
	h.registerOther(closedByLanding, "closed-one", "b-closed")
	setRecord(h, ws, func(record *workspacestate.Workspace) {
		record.OneShot, record.Effects = true, &mergestate.LandingEffects{CloseAfter: closedByLanding}
	})
}

func TestAwayOf(t *testing.T) {
	takenBy := func(ws ids.WorkspaceID, why suspension) func(h *harness) {
		return func(h *harness) {
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			h.o.takenAway[ws] = why
		}
	}
	notServed := func(workspaces ...ids.WorkspaceID) func(h *harness) {
		return func(h *harness) {
			for _, ws := range workspaces {
				h.standing.serve(ws, false)
			}
		}
	}
	plain := queuedEntry(theWorkspace)
	closer := queuedEntry(theWorkspace)
	closer.CloseAfter = closedByLanding
	closedAlready := closer
	closedAlready.CloseAfterFinished = true
	tests := []struct {
		name    string
		entry   mergestate.MergeQueueEntry
		arrange func(h *harness)
		want    away
		waits   bool
		untaken bool
	}{
		{name: "both served here", entry: closer, arrange: notServed()},
		{name: "its own served here with its merges still to be taken", entry: plain, arrange: notServed(), untaken: true,
			want: away{ws: theWorkspace, suspendedBy: untakenHere}, waits: true},
		{name: "its own served elsewhere with its merges still to be taken", entry: plain, arrange: notServed(theWorkspace), untaken: true,
			want: away{ws: theWorkspace, daemon: olderDaemon}, waits: true},
		{name: "its own served elsewhere", entry: plain, arrange: notServed(theWorkspace),
			want: away{ws: theWorkspace, daemon: olderDaemon}, waits: true},
		{name: "the one it closes served elsewhere", entry: closer, arrange: notServed(closedByLanding),
			want: away{ws: closedByLanding, daemon: olderDaemon}, waits: true},
		{name: "both served elsewhere names its own", entry: closer, arrange: notServed(theWorkspace, closedByLanding),
			want: away{ws: theWorkspace, daemon: olderDaemon}, waits: true},
		{name: "the one it closes finished already", entry: closedAlready, arrange: notServed(closedByLanding)},
		{name: "a workspace it does not touch served elsewhere", entry: plain, arrange: notServed(closedByLanding)},
		{name: "its own's transfer took it", entry: plain, arrange: takenBy(theWorkspace, suspendTransfer),
			want: away{ws: theWorkspace, daemon: movingAway}, waits: true},
		{name: "the transfer of the one it closes took it", entry: closer, arrange: takenBy(closedByLanding, suspendTransfer),
			want: away{ws: closedByLanding, daemon: movingAway}, waits: true},
		{name: "its own held by a restart here", entry: plain, arrange: takenBy(theWorkspace, suspendRestart),
			want: away{ws: theWorkspace, suspendedBy: suspendRestart.by}, waits: true},
		{name: "the one it closes held by a restart here", entry: closer, arrange: takenBy(closedByLanding, suspendRestart)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if !tt.untaken {
				holdMerges(h, theWorkspace)
			}
			tt.arrange(h)

			// Act
			got, waits := h.o.awayOf(tt.entry)

			// Assert
			if got != tt.want || waits != tt.waits {
				t.Fatalf("awayOf = %+v, %v; want %+v, %v", got, waits, tt.want, tt.waits)
			}
		})
	}
}

// TestAMergeIsAdmittedOnlyOnceItsAdoptionHasTakenIt drives the pump into the
// moment between a workspace's serving moving here and its merges being taken
// here. An admission there was read by the take as a dead process's, which
// deleted the live run's lease.
func TestAMergeIsAdmittedOnlyOnceItsAdoptionHasTakenIt(t *testing.T) {
	// Arrange: a merge in line this daemon serves the workspace of, and has
	// not taken.
	ctx := context.Background()
	h := newHarness(t)
	entry := queuedEntry(theWorkspace)
	entry.Repo, entry.Ledger = h.repoKey(), "ledger-carried"
	h.db.mu.Lock()
	h.db.queues[h.repoKey()] = []mergestate.MergeQueueEntry{entry}
	h.db.mu.Unlock()

	// Act
	_, _, early, earlyErr := h.o.admitFront(ctx, h.repoKey())
	_, leasedEarly, leaseErr := h.db.Lease(ctx, theWorkspace)
	adoptErr := h.o.AdoptWorkspace(ctx, theWorkspace)
	front, _, admitted, admitErr := h.o.admitFront(ctx, h.repoKey())
	lease, leased, heldErr := h.db.Lease(ctx, theWorkspace)

	// Assert
	if err := errors.Join(earlyErr, leaseErr, adoptErr, admitErr, heldErr); err != nil {
		t.Fatal(err)
	}
	if early || leasedEarly {
		t.Fatalf("before the take: admitted %v, leased %v; want the merge passed over with no lease", early, leasedEarly)
	}
	if !loggedLike(h, logLike{level: "info", op: opAdmit, text: "its workspace's merges are suspended here",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "suspended_by": untakenHere}}) {
		t.Fatalf("records = %+v, want the merge recorded as passed over until it is taken", h.logs.Records())
	}
	if !admitted || front != theWorkspace || !leased || lease.ID != "ledger-carried" {
		t.Fatalf("after the take: front %q admitted %v, lease %+v held %v; want the merge admitted under its ledger", front, admitted, lease, leased)
	}
}

// waitingForItsClose is a chain's world whose front merge closes a workspace an
// older daemon serves, passed over once.
func waitingForItsClose(t *testing.T) *chain {
	t.Helper()
	c := newChain(t)
	closesOnLanding(c.h, theWorkspace)
	enqueue(t, c.h)
	c.h.standing.serve(closedByLanding, false)
	if err := c.h.admit(context.Background()); err != nil {
		t.Fatalf("the pump ended on: %v", err)
	}
	if got := c.runner.ran(c.dirs[theWorkspace]); got != 0 {
		t.Fatalf("the gate ran %d times while another daemon served the workspace the landing closes, want none", got)
	}
	return c
}

func TestAMergeThatClosesAWorkspaceServedElsewhereIsPassedOverAndKeepsItsPlace(t *testing.T) {
	// Arrange
	c := waitingForItsClose(t)
	c.queue(t, "ws-b", "b1")

	// Act
	if err := c.h.admit(context.Background()); err != nil {
		t.Fatalf("the pump ended on: %v", err)
	}

	// Assert
	if got := c.runner.ran(c.dirs["ws-b"]); got == 0 {
		t.Fatal("the merge behind the passed-over one never ran its gate")
	}
	if state, inLine := c.h.entryState(); !inLine || state != mergestate.MergeQueued {
		t.Fatalf("the passed-over merge stands at %v (in line %v), want it waiting at its place", state, inLine)
	}
	if !loggedLike(c.h, logLike{level: "info", op: "daemon.merge.admit", text: "does not serve the workspace its landing closes yet",
		context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "waits_for": string(closedByLanding), "serving_daemon": olderDaemon}}) {
		t.Fatalf("no record of what the merge waits for: %+v", c.h.logs.Records())
	}
}

func TestAMergeWaitingForTheWorkspaceItClosesIsTakenUpAgain(t *testing.T) {
	tests := []struct {
		name string
		// act is what ends the wait, as the rollout tells the queue of it.
		act func(h *harness) error
	}{
		{name: "once that workspace is adopted here", act: func(h *harness) error {
			h.standing.serve(closedByLanding, true)
			return h.o.AdoptWorkspace(context.Background(), closedByLanding)
		}},
		{name: "once that workspace finished on the other daemon and was let go", act: func(h *harness) error {
			setRecord(h, closedByLanding, func(record *workspacestate.Workspace) { record.Finished = true })
			return h.o.ReviewQueues(context.Background(), nothingHanded)
		}},
		{name: "once that workspace finished and is adopted here", act: func(h *harness) error {
			setRecord(h, closedByLanding, func(record *workspacestate.Workspace) { record.Finished = true })
			return h.o.AdoptWorkspace(context.Background(), closedByLanding)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c := waitingForItsClose(t)
			var kicked []mergestate.RepoKey
			c.h.o.onKick = func(repo mergestate.RepoKey) { kicked = append(kicked, repo) }

			// Act
			err := tt.act(c.h)

			// Assert
			if err != nil {
				t.Fatalf("the queue was told: %v", err)
			}
			if !slices.Contains(kicked, c.h.repoKey()) {
				t.Fatalf("kicked %v, want the queue of the merge that waited offered again", kicked)
			}
			if err := c.h.admit(context.Background()); err != nil {
				t.Fatalf("the pump ended on: %v", err)
			}
			if got := c.runner.ran(c.dirs[theWorkspace]); got == 0 {
				t.Fatal("the merge that waited never ran its gate")
			}
		})
	}
}

func TestAMergeWaitingForAWorkspaceIsOfferedAgainThoughThatOnesMergesCouldNotBeTaken(t *testing.T) {
	// Arrange: the workspace waited for has a merge of its own, whose
	// creation job will not decode.
	c := waitingForItsClose(t)
	c.h.db.mu.Lock()
	c.h.db.queues[c.h.repoKey()] = append(c.h.db.queues[c.h.repoKey()], queuedEntry(closedByLanding))
	c.h.db.jobDecodeErrs = map[ids.WorkspaceID]error{closedByLanding: &statepkg.DecodeError{Table: "creation_jobs", Row: string(closedByLanding), Field: "layout", Err: errors.New("garbled")}}
	c.h.db.mu.Unlock()
	c.h.standing.serve(closedByLanding, true)
	var kicked []mergestate.RepoKey
	c.h.o.onKick = func(repo mergestate.RepoKey) { kicked = append(kicked, repo) }

	// Act
	err := c.h.o.AdoptWorkspace(context.Background(), closedByLanding)

	// Assert
	var decodeErr *statepkg.DecodeError
	if !errors.As(err, &decodeErr) {
		t.Fatalf("AdoptWorkspace = %v, want its own merge's failure answered", err)
	}
	if !slices.Contains(kicked, c.h.repoKey()) {
		t.Fatalf("kicked %v, want the queue of the merge that waited offered again", kicked)
	}
}

func TestAdoptingAWorkspaceNoMergeClosesOffersNoOtherQueue(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.registerOther(otherWorkspace, "ws-two", "other-branch")
	enqueue(t, h)
	var kicked []mergestate.RepoKey
	h.o.onKick = func(repo mergestate.RepoKey) { kicked = append(kicked, repo) }

	// Act
	err := h.o.AdoptWorkspace(context.Background(), otherWorkspace)

	// Assert
	if err != nil || len(kicked) != 0 {
		t.Fatalf("AdoptWorkspace = %v, kicked %v; want no queue offered", err, kicked)
	}
}

func TestTheChainStartsNoMergeThatTouchesAWorkspaceServedElsewhere(t *testing.T) {
	tests := []struct {
		name string
		away ids.WorkspaceID
	}{
		{name: "its own", away: "ws-b"},
		{name: "the one its landing closes", away: closedByLanding},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: ws-a heads its chain; ws-b waits in line behind it.
			waiting := queuedEntry("ws-b")
			waiting.EnqueuedAt = time.UnixMilli(1)
			waiting.Source = mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch}
			h := resumeWorld(t, []mergestate.MergeQueueEntry{admittedEntry("ws-a"), waiting})
			h.registerOther("ws-b", "b", "b-b")
			closesOnLanding(h, "ws-b")
			standChain(t, h, []ids.WorkspaceID{"ws-a"}, "")
			h.standing.serve(tt.away, false)

			// Act
			started := h.o.extendOnce(context.Background(), h.repoKey())

			// Assert
			h.o.mu.Lock()
			members := len(h.o.chains[h.repoKey()])
			h.o.mu.Unlock()
			if started || members != 1 {
				t.Fatalf("extendOnce = %v with a chain of %d, want ws-b not started", started, members)
			}
			entry, err := h.o.entryOf(context.Background(), h.repoKey(), "ws-b")
			if err != nil || entry.State != mergestate.MergeQueued {
				t.Fatalf("ws-b = %+v, %v; want it still waiting", entry, err)
			}
			if !loggedLike(h, logLike{level: "info", op: "daemon.merge.admit", text: "a merge in line is passed over",
				context: map[string]string{dlog.KeyWorkspaceID: "ws-b", "waits_for": string(tt.away), "serving_daemon": olderDaemon}}) {
				t.Fatalf("no record of what ws-b waits for: %+v", h.logs.Records())
			}
		})
	}
}

func TestAChainStopForgetsNoMergeTheAdmissionPassedOver(t *testing.T) {
	// Arrange: the admission passed over two merges, and the chain's own read
	// stops at the first.
	h := newHarness(t)
	why := func(ws ids.WorkspaceID, daemon string) passedOver {
		return passedOver{entry: queuedEntry(ws), passWhy: passWhy{reason: passServedElsewhere, away: away{ws: ws, daemon: daemon}}}
	}
	h.o.notePassedOver(h.repoKey(), []passedOver{why("ws-a", "elder"), why("ws-b", "elder")})

	// Act
	h.o.noteChainStop(h.repoKey(), []passedOver{why("ws-a", "newer")})

	// Assert
	h.o.mu.Lock()
	got := maps.Clone(h.o.passedOverOf[h.repoKey()])
	h.o.mu.Unlock()
	want := map[ids.WorkspaceID]passWhy{"ws-a": why("ws-a", "newer").passWhy, "ws-b": why("ws-b", "elder").passWhy}
	if !maps.Equal(got, want) {
		t.Fatalf("passed over = %+v, want %+v", got, want)
	}
}

func TestTheChainStopsQuietlyAtAMergeWaitingAheadOfItsHead(t *testing.T) {
	tests := []struct {
		name string
		// admitted reports that the admission recorded the merge as passed over;
		// a chain resumed after a restart has no such record.
		admitted bool
		// arrives reports that the workspace waited for is served here again
		// while the head still runs.
		arrives bool
	}{
		{name: "the workspace is still served elsewhere", admitted: true},
		{name: "the workspace arrived while the head runs", admitted: true, arrives: true},
		{name: "a restart forgot what the admission passed over"},
		{name: "a restart forgot it and the workspace arrived", arrives: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: ws-away waits ahead of the running head ws-a, and ws-b
			// behind it.
			first, last := queuedEntry("ws-away"), queuedEntry("ws-b")
			for i, entry := range []*mergestate.MergeQueueEntry{&first, &last} {
				entry.EnqueuedAt = time.UnixMilli(int64(i + 1))
				entry.Source = mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch}
			}
			h := resumeWorld(t, []mergestate.MergeQueueEntry{first, admittedEntry("ws-a"), last})
			h.registerOther("ws-away", "away", "b-away")
			h.registerOther("ws-b", "b", "b-b")
			closesOnLanding(h, "ws-away")
			standChain(t, h, []ids.WorkspaceID{"ws-a"}, "")
			h.standing.serve(closedByLanding, false)
			if tt.admitted {
				entries, err := h.db.MergeQueue(context.Background(), h.repoKey())
				if err != nil {
					t.Fatal(err)
				}
				_, _, passed := nextInLine(entries, h.o.awayOf)
				// A merge the chain's own read never reaches.
				behind := passedOver{entry: queuedEntry("ws-behind"), passWhy: passWhy{reason: passServedElsewhere, away: away{ws: "ws-behind", daemon: olderDaemon}}}
				h.o.notePassedOver(h.repoKey(), append(passed, behind))
			}
			h.o.extendOnce(context.Background(), h.repoKey())
			h.standing.serve(closedByLanding, tt.arrives)

			// Act
			started := h.o.extendOnce(context.Background(), h.repoKey())

			// Assert
			h.o.mu.Lock()
			members := len(h.o.chains[h.repoKey()])
			_, remembered := h.o.passedOverOf[h.repoKey()]["ws-behind"]
			h.o.mu.Unlock()
			if started || members != 1 {
				t.Fatalf("extendOnce = %v with a chain of %d, want nothing started past ws-away", started, members)
			}
			if remembered != tt.admitted {
				t.Fatalf("the merge the admission passed over behind the chain's stop is remembered = %v, want %v", remembered, tt.admitted)
			}
			if loggedLike(h, logLike{level: "error", op: "daemon.merge.chain"}) {
				t.Fatalf("a merge passed over was recorded as a defect of the chain: %+v", h.logs.Records())
			}
			if !loggedLike(h, logLike{level: "info", op: "daemon.merge.admit", text: "a merge in line is passed over",
				context: map[string]string{dlog.KeyWorkspaceID: "ws-away", "waits_for": string(closedByLanding), "serving_daemon": olderDaemon}}) {
				t.Fatalf("no record of what ws-away waits for: %+v", h.logs.Records())
			}
		})
	}
}

// keptOpenMessage is the record of a landing that leaves the workspace it
// closes to the daemon serving it.
const keptOpenMessage = "the workspace a one-shot closes once it lands is served by another daemon, or moving to one; it is kept open with its worktree"

func TestALandingLeavesOpenTheWorkspaceItClosesWhenThatOneMovedMeanwhile(t *testing.T) {
	tests := []struct {
		name string
		// move takes the workspace away while the merge is in its test gate.
		move   func(h *harness) error
		daemon string
	}{
		{name: "another daemon serves it", daemon: olderDaemon,
			move: func(h *harness) error { h.standing.serve(otherWorkspace, false); return nil }},
		{name: "its transfer took it and has not ended", daemon: movingAway,
			move: func(h *harness) error { return h.o.SuspendForTransfer(context.Background(), otherWorkspace) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			dir := h.registerOther(otherWorkspace, "ws-two", "other-branch")
			var moveErr error
			h.runner.before = func() { moveErr = tt.move(h) }

			// Act
			landOneShot(t, h, &mergestate.LandingEffects{CloseAfter: otherWorkspace}, nil)

			// Assert
			if moveErr != nil {
				t.Fatalf("the workspace's move: %v", moveErr)
			}
			if h.db.closed[otherWorkspace] || !h.db.mergedAt[otherWorkspace].IsZero() || slices.Contains(h.git.removedWorktrees, dir) {
				t.Fatalf("closed %v, merged at %v, removed worktrees %v; want the moved workspace open with its worktree",
					h.db.closed[otherWorkspace], h.db.mergedAt[otherWorkspace], h.git.removedWorktrees)
			}
			if !h.db.closed[theWorkspace] || h.footer.last().State != StateMerged {
				t.Fatal("the landing did not stand: its own workspace was not closed as merged")
			}
			if !loggedLike(h, logLike{level: "info", op: "daemon.merge.teardown", text: keptOpenMessage,
				context: map[string]string{dlog.KeyWorkspaceID: string(theWorkspace), "close_after": string(otherWorkspace), "serving_daemon": tt.daemon}}) {
				t.Fatalf("no record of the workspace kept open: %+v", h.logs.Records())
			}
		})
	}
}

func TestATransferIsRefusedWhileALandingClosesItsWorkspace(t *testing.T) {
	// Arrange: a landing claimed the workspace and is still removing it.
	h := newHarness(t)
	h.registerOther(otherWorkspace, "ws-two", "other-branch")
	h.o.drainBound, h.o.gitBound = time.Millisecond, time.Nanosecond
	r, _ := causedRun(t, h)
	r.enterTerminal(terminalOwedLanded)
	defer r.leaveTerminal()
	if !r.claimClosing(h.logs.Global(), otherWorkspace) {
		t.Fatal("the landing could not claim a workspace served here")
	}

	// Act
	err := h.o.SuspendForTransfer(context.Background(), otherWorkspace)

	// Assert
	if err == nil || !strings.Contains(err.Error(), string(otherWorkspace)) {
		t.Fatalf("SuspendForTransfer = %v, want it refused, naming the workspace", err)
	}
	if !loggedLike(h, logLike{level: "error", op: "daemon.merge.transfer", text: "a landing that closes the workspace did not finish before the transfer's bound",
		context: map[string]string{dlog.KeyWorkspaceID: string(otherWorkspace), "closed_by": string(theWorkspace)}}) {
		t.Fatalf("no ERROR record of the refusal: %+v", h.logs.Records())
	}
}

func TestATransferWaitsNoLongerForALandingOnceTheDaemonExits(t *testing.T) {
	// Arrange: a landing is removing the workspace, and the bound is far off.
	h := newHarness(t)
	h.registerOther(otherWorkspace, "ws-two", "other-branch")
	h.o.drainBound, h.o.gitBound = time.Hour, time.Hour
	r, _ := causedRun(t, h)
	r.enterTerminal(terminalOwedLanded)
	defer r.leaveTerminal()
	if !r.claimClosing(h.logs.Global(), otherWorkspace) {
		t.Fatal("the landing could not claim a workspace served here")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := h.o.SuspendForTransfer(ctx, otherWorkspace)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SuspendForTransfer = %v, want the wait ended with the transfer's context", err)
	}
}

func TestATransferGoesOnOnceTheLandingThatClosesItsWorkspaceEnded(t *testing.T) {
	tests := []struct {
		name    string
		closing ids.WorkspaceID
		waited  bool
	}{
		{name: "a landing that claimed it", closing: otherWorkspace, waited: true},
		{name: "a landing that closes another", closing: closedByLanding},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a landing whose terminal has ended.
			h := newHarness(t)
			ended := make(chan struct{})
			close(ended)
			h.o.mu.Lock()
			h.o.terminals = map[ids.WorkspaceID]*terminal{theWorkspace: {ws: theWorkspace, done: ended, closing: []ids.WorkspaceID{tt.closing}}}
			h.o.mu.Unlock()

			// Act
			err := h.o.awaitClosingLandings(context.Background(), otherWorkspace, suspendTransfer.op, h.o.ownEndsBy())

			// Assert
			if err != nil {
				t.Fatalf("awaitClosingLandings = %v, want the transfer to go on", err)
			}
			if waited := loggedLike(h, logLike{level: "info", op: "daemon.merge.transfer", text: "a landing that closes the workspace finished before the workspace moved"}); waited != tt.waited {
				t.Fatalf("a wait was recorded: %v, want %v", waited, tt.waited)
			}
		})
	}
}

// TestATransfersWaitsShareOneDeadline: a transfer waits for its workspace's own
// merge and then for a landing that closes the workspace. The two end side by
// side, so the second wait is given only what the first one left.
func TestATransfersWaitsShareOneDeadline(t *testing.T) {
	tests := []struct {
		name    string
		ended   bool
		wantErr bool
	}{
		{name: "a landing that ended during the first wait", ended: true},
		{name: "a landing still going once the first wait spent the deadline", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a fresh wait would last hours, and the transfer's
			// deadline has passed.
			h := newHarness(t)
			h.o.drainBound, h.o.gitBound = time.Hour, time.Hour
			done := make(chan struct{})
			if tt.ended {
				close(done)
			}
			h.o.mu.Lock()
			h.o.terminals = map[ids.WorkspaceID]*terminal{theWorkspace: {ws: theWorkspace, done: done, closing: []ids.WorkspaceID{otherWorkspace}}}
			h.o.mu.Unlock()

			// Act
			err := h.o.awaitClosingLandings(context.Background(), otherWorkspace, suspendTransfer.op, deadline{bound: time.Hour, at: time.Now().Add(-time.Second)})

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("awaitClosingLandings = %v, want refused %v", err, tt.wantErr)
			}
		})
	}
}

func TestALandingThatClaimsNothingHoldsNoTransfer(t *testing.T) {
	// Arrange: the landing found the workspace served elsewhere.
	h := newHarness(t)
	h.standing.serve(otherWorkspace, false)
	r, _ := causedRun(t, h)
	r.enterTerminal(terminalOwedLanded)
	defer r.leaveTerminal()

	// Act
	claimed := r.claimClosing(h.logs.Global(), otherWorkspace)

	// Assert
	h.o.mu.Lock()
	closing := h.o.terminals[theWorkspace].closing
	h.o.mu.Unlock()
	if claimed || len(closing) != 0 {
		t.Fatalf("claimed %v, the terminal's claim %q; want none left standing", claimed, closing)
	}
}

func TestClaimingAWorkspaceToCloseOutsideATerminalPanics(t *testing.T) {
	// Arrange
	h := newHarness(t)
	r, _ := causedRun(t, h)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a claim no transfer could wait for was taken")
		}
	}()

	// Act
	r.claimClosing(h.logs.Global(), otherWorkspace)
}

func TestARemediationsCloseIsClaimedAsALandingsIs(t *testing.T) {
	const fixer = ids.WorkspaceID("ws-fixer")
	tests := []struct {
		name    string
		arrange func(h *harness)
		claimed bool
		// wantErr is what a refusal says, "" for none.
		wantErr string
		record  string
	}{
		{name: "served here", arrange: func(*harness) {}, claimed: true},
		{name: "served by another daemon", arrange: func(h *harness) { h.standing.serve(fixer, false) },
			record: "the landed remediation's workspace is served by another daemon, or moving to one"},
		{name: "moving to another daemon", arrange: func(h *harness) { h.o.takenAway[fixer] = suspendTransfer },
			record: "the landed remediation's workspace is served by another daemon, or moving to one"},
		{name: "a merge of it is ending", wantErr: "a merge of it is ending", arrange: func(h *harness) {
			h.o.terminals = map[ids.WorkspaceID]*terminal{fixer: {ws: fixer, done: make(chan struct{})}}
		}},
		{name: "the daemon is stopping", wantErr: "the daemon is stopping", arrange: func(h *harness) { h.o.draining = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.o.mu.Lock()
			tt.arrange(h)
			h.o.mu.Unlock()

			// Act
			release, claimed, err := h.o.claimRemediationClose(fixer, dlog.Context{})

			// Assert
			if claimed != tt.claimed || (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("claimRemediationClose = %v, %v; want claimed %v, refused %q", claimed, err, tt.claimed, tt.wantErr)
			}
			if tt.record != "" && !loggedLike(h, logLike{level: "info", op: opRemediationFinish, text: tt.record}) {
				t.Fatalf("records = %+v, want %q", h.logs.Records(), tt.record)
			}
			if !claimed {
				return
			}
			waiting := h.o.awaitClosingLandings(context.Background(), fixer, suspendTransfer.op, deadline{at: time.Now().Add(-time.Second)})
			release()
			after := h.o.awaitClosingLandings(context.Background(), fixer, suspendTransfer.op, deadline{at: time.Now().Add(-time.Second)})
			if waiting == nil || after != nil {
				t.Fatalf("a transfer met %v during the close and %v after it, want it held only during", waiting, after)
			}
		})
	}
}
