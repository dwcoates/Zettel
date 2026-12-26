package promptqueue

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// A FLUSH SENDS EVERY HELD PROMPT TO THE SHIM AT ONCE (owner ruling,
// 2026-10-12): each joins the running turn in order, nothing interrupted.

// flush runs FlushHeld on the harness workspace, failing the test on an error.
func flush(t *testing.T, h *harness) {
	t.Helper()
	if err := h.q.FlushHeld(context.Background(), theWorkspace); err != nil {
		t.Fatalf("FlushHeld: %v", err)
	}
}

// putHeld records HELD for the harness workspace, behind what is already held.
func putHeld(t *testing.T, h *harness, held promptstate.HeldPrompt) {
	t.Helper()
	held.Workspace = theWorkspace
	if held.Said == nil {
		held.Said = submission(held.Turn, "held").Said
	}
	held.Origin = conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT.String()
	held.QueuedAt = instant
	if err := h.db.PutHeldPrompt(context.Background(), held); err != nil {
		t.Fatalf("PutHeldPrompt(%s): %v", held.Turn, err)
	}
}

// stillHeld reports whether TURN's hold still stands, unretired.
func stillHeld(t *testing.T, h *harness, turn ids.TurnID) bool {
	t.Helper()
	held, ok, err := h.db.HeldPromptByTurn(context.Background(), turn)
	if err != nil || !ok {
		t.Fatalf("hold of %s = (%v, %v), want one recorded", turn, ok, err)
	}
	return held.Tombstone == nil
}

func TestAFlushSendsEveryHeldPromptToJoinTheRunningTurnInOrder(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2", "t3")

	// Act
	flush(t, h)

	// Assert
	if got := h.sender.joins; !slices.Equal(got, []ids.TurnID{"t1", "t2", "t3"}) {
		t.Fatalf("joins = %v, want t1, t2 and t3 in order", got)
	}
}

func TestAFlushInterruptsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")

	// Act
	flush(t, h)

	// Assert
	if killed := h.sender.killed(); len(killed) != 0 {
		t.Fatalf("killed = %v, want nothing interrupted", killed)
	}
}

func TestAFlushRetiresEveryFlushedHoldAsDelivered(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")

	// Act
	flush(t, h)

	// Assert
	if stillHeld(t, h, "t1") || stillHeld(t, h, "t2") {
		t.Fatal("a flushed hold still stands")
	}
}

func TestAFlushWithNoTurnRunningStartsTheFirstAndJoinsTheRestToIt(t *testing.T) {
	// Arrange: nothing runs, and the first delivery stands its turn in flight.
	h := newHarness(t)
	h.watcher.standOnOpening = true
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t1"})
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t2"})
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t3"})

	// Act
	flush(t, h)

	// Assert
	if started, joins := h.sender.started(), h.sender.joins; !slices.Equal(started, []ids.TurnID{"t1"}) || !slices.Equal(joins, []ids.TurnID{"t2", "t3"}) {
		t.Fatalf("started = %v, joins = %v; want t1 started and t2, t3 joining it", started, joins)
	}
}

func TestAFlushStopsAtAPromptThatCannotJoinAndKeepsEverythingBehindItHeld(t *testing.T) {
	// Arrange: t2 is a session act, which runs as a turn of its own.
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t2", Act: &promptstate.HeldAct{Kind: promptstate.ActModel, Value: "opus"}})
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t3"})

	// Act
	flush(t, h)

	// Assert
	if got := h.sender.joins; !slices.Equal(got, []ids.TurnID{"t1"}) {
		t.Fatalf("joins = %v, want only t1", got)
	}
	if !stillHeld(t, h, "t2") || !stillHeld(t, h, "t3") {
		t.Fatal("the act and the prompt behind it were not left held")
	}
	if !logged(h.log.Records(), dlog.LevelInfo, opFlush, "a held prompt cannot be flushed; it and every prompt behind it wait as they would have") {
		t.Fatalf("records = %+v, want the stop recorded", h.log.Records())
	}
}

func TestFlushableRefusesEveryPromptThatCannotJoin(t *testing.T) {
	reconnect := promptstate.HoldReconnect
	tests := []struct {
		name string
		held promptstate.HeldPrompt
		want bool
	}{
		{name: "a plain prompt", held: promptstate.HeldPrompt{Turn: "t1"}, want: true},
		{name: "a prompt a daemon hold keeps", held: promptstate.HeldPrompt{Turn: "t1", Hold: &reconnect}, want: false},
		{name: "a session act", held: promptstate.HeldPrompt{Turn: "t1", Act: &promptstate.HeldAct{Kind: promptstate.ActModel, Value: "opus"}}, want: false},
		{name: "a prompt to a subagent", held: promptstate.HeldPrompt{Turn: "t1", Target: bubbleSubmission("t1").Target}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			_, ok := h.q.flushable(theWorkspace, tt.held)

			// Assert
			if ok != tt.want {
				t.Fatalf("flushable = %v, want %v", ok, tt.want)
			}
		})
	}
}

func TestAFlushStopsAtAPromptBeingEdited(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")
	beginEdit(t, h, "t2")

	// Act
	flush(t, h)

	// Assert
	if got := h.sender.joins; !slices.Equal(got, []ids.TurnID{"t1"}) {
		t.Fatalf("joins = %v, want only t1 ahead of the edit", got)
	}
}

func TestAFlushKeptByTheWorkspaceStateSendsNothing(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
	}{
		{name: "a holding lease", arrange: func(h *harness) {
			h.db.schedule = &deploystate.DrainSchedule{SetAt: instant}
			h.lease(sessionstate.HolderDrain, sessionstate.PolicyHold)
		}},
		{name: "a bounce draining the workspace", arrange: func(h *harness) {
			h.q.state(theWorkspace).bounce = &pendingBounce{draining: true}
		}},
		{name: "a session act running", arrange: func(h *harness) {
			h.q.state(theWorkspace).cut = &runningCut{turn: "running-turn", command: conversationv1.SessionCommand_SESSION_COMMAND_COMPACT}
		}},
		{name: "an interjection under way", arrange: func(h *harness) {
			h.q.state(theWorkspace).interrupting = true
		}},
		{name: "a shim call that opens no turn", arrange: func(h *harness) {
			h.q.state(theWorkspace).call = &shimCall{what: "revival"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			queuedBehind(t, h, "t1")
			tt.arrange(h)

			// Act
			flush(t, h)

			// Assert
			if got := h.sender.joins; len(got) != 0 {
				t.Fatalf("joins = %v, want nothing flushed", got)
			}
			if !logged(h.log.Records(), dlog.LevelInfo, opFlush, "the held prompts are not flushed; they wait as they would have") {
				t.Fatalf("records = %+v, want why nothing was flushed", h.log.Records())
			}
		})
	}
}

func TestAFlushOfAnEmptyQueueSendsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)
	running(t, h, "running-turn", "the running work")

	// Act
	flush(t, h)

	// Assert
	if got, started := h.sender.joins, h.sender.started(); len(got) != 0 || len(started) != 0 {
		t.Fatalf("joins = %v, started = %v; want nothing sent", got, started)
	}
}

func TestAFlushThatCannotReadTheHoldsIsAnErrorRecordedWithItsCause(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	h.db.heldErr = errors.New("the store is gone")

	// Act
	err := h.q.FlushHeld(context.Background(), theWorkspace)

	// Assert
	if err == nil || !errors.Is(err, h.db.heldErr) {
		t.Fatalf("FlushHeld = %v, want the read's error", err)
	}
	if len(h.sender.joins) != 0 {
		t.Fatalf("joins = %v, want nothing sent", h.sender.joins)
	}
	found := false
	for _, r := range h.log.Records() {
		found = found || (r.Level == dlog.LevelError && r.Operation == opFlush && r.Context["cause"] == "the store is gone")
	}
	if !found {
		t.Fatalf("records = %+v, want the failed read at error with its cause", h.log.Records())
	}
}

func TestAFlushThatCannotReadTheLeaseIsAnErrorRecordedWithItsCause(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	h.db.leaseErr = errors.New("the lease table is gone")

	// Act
	err := h.q.FlushHeld(context.Background(), theWorkspace)

	// Assert
	if err == nil || !errors.Is(err, h.db.leaseErr) {
		t.Fatalf("FlushHeld = %v, want the lease read's error", err)
	}
	if len(h.sender.joins) != 0 || !stillHeld(t, h, "t1") {
		t.Fatalf("joins = %v, want nothing sent and t1 still held", h.sender.joins)
	}
	found := false
	for _, r := range h.log.Records() {
		found = found || (r.Level == dlog.LevelError && r.Operation == opFlush && r.Context["cause"] == "the lease table is gone")
	}
	if !found {
		t.Fatalf("records = %+v, want the failed lease read at error with its cause", h.log.Records())
	}
}

func TestAFlushSupersedesAVerdictStillBeingJudgedAboutAFlushedPrompt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	before := h.q.contentEpoch(theWorkspace, "t1")

	// Act
	flush(t, h)

	// Assert
	if after := h.q.contentEpoch(theWorkspace, "t1"); after == before {
		t.Fatalf("epoch = %d, want it moved past %d so a verdict in flight is discarded", after, before)
	}
}

func TestAFlushedJoinTheShimRefusesLeavesItAndEverythingBehindItHeld(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")
	h.sender.joinErr = errors.New("internal")

	// Act
	flush(t, h)

	// Assert
	if !stillHeld(t, h, "t1") || !stillHeld(t, h, "t2") {
		t.Fatal("a prompt the shim refused, or one behind it, was retired")
	}
	if c := verdictOf(t, h, "t1"); c.Arm != promptstate.ArmHoldForTurnEnd {
		t.Fatalf("verdict = %+v, want t1 waiting for the turn's end", c)
	}
}

func TestAFlushStopsAtAPromptRefusedForADeadVendorQuery(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")
	h.sender.joinErr = errShimQueryDead

	// Act
	flush(t, h)

	// Assert
	if !heldUnder(h, "t1", promptstate.HoldReconnect) {
		t.Fatalf("t1's hold = %+v, want it under the reconnect hold", h.db.hold("t1"))
	}
	if t2 := h.db.hold("t2"); t2.Tombstone != nil || t2.Hold != nil {
		t.Fatalf("t2's hold = %+v, want it held as it was", t2)
	}
}

func TestAFlushJoinsBesideAJudgedJoinAlreadyWaiting(t *testing.T) {
	// Arrange: t1 was judged to join; t2 waits unjudged behind it.
	h := newHarness(t)
	sentToJoin(t, h)
	putHeld(t, h, promptstate.HeldPrompt{Turn: "t2"})

	// Act
	flush(t, h)

	// Assert
	if got := h.sender.joins; !slices.Equal(got, []ids.TurnID{"t1", "t2"}) {
		t.Fatalf("joins = %v, want t2 sent beside t1", got)
	}
}

func TestAFlushDuringAStartTurnJoinsTheTurnItOpensOnceItSettles(t *testing.T) {
	// Arrange: the flush runs while the StartTurn opening t0 is in flight.
	h := newHarness(t)
	h.watcher.standOnOpening = true
	h.sender.startHook = func() {
		h.sender.startHook = nil
		putHeld(t, h, promptstate.HeldPrompt{Turn: "t1"})
		putHeld(t, h, promptstate.HeldPrompt{Turn: "t2"})
		flush(t, h)
	}

	// Act
	if _, err := h.q.Submit(context.Background(), submission("t0", "the first")); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// Assert
	if got := h.sender.joins; !slices.Equal(got, []ids.TurnID{"t1", "t2"}) {
		t.Fatalf("joins = %v, want t1 and t2 sent once the start settled", got)
	}
}

func TestTheOldestOfSeveralJoinsRunsWhenTheTurnTheyJoinedEndsAndTheRestJoinIt(t *testing.T) {
	// Arrange: the turn ends without folding any of them in.
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2", "t3")
	flush(t, h)
	h.watcher.running("t1")

	// Act
	h.q.OnTurnEnded(theWorkspace, "running-turn", promptstate.CloseCompleted)

	// Assert
	h.q.mu.Lock()
	joins := slices.Clone(h.q.states[theWorkspace].joins)
	h.q.mu.Unlock()
	want := []joiningPrompt{{turn: "t2", into: "t1"}, {turn: "t3", into: "t1"}}
	if len(joins) != len(want) {
		t.Fatalf("joins = %+v, want t2 and t3 joining t1", joins)
	}
	for i := range want {
		if joins[i].turn != want[i].turn || joins[i].into != want[i].into {
			t.Fatalf("joins = %+v, want t2 and t3 joining t1", joins)
		}
	}
}

func TestAJoinFoldedIntoTheOldestJoinIsResubmittedWhenThatTurnFails(t *testing.T) {
	// Arrange: t2 ran in t1's prompt batch, and t1 then failed.
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")
	flush(t, h)
	h.watcher.running("t1")
	h.q.OnTurnEnded(theWorkspace, "running-turn", promptstate.CloseCompleted)
	h.q.OnTurnFolded(theWorkspace, "t2", "t1")
	h.watcher.idle()

	// Act
	h.q.OnTurnEnded(theWorkspace, "t1", promptstate.CloseFailed)

	// Assert
	if got := resubmitted(h); len(got) != 1 {
		t.Fatalf("resubmitted = %v, want t2 resubmitted as its own turn", got)
	}
}

// stoodThenFolded flushes t1, t2 and t3 to join the running turn, which ends
// standing t1; t2 folds into t1, and then t1's row states it was folded into
// t3, which the watcher stands in flight.
func stoodThenFolded(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2", "t3")
	flush(t, h)
	h.watcher.running("t1")
	h.q.OnTurnEnded(theWorkspace, "running-turn", promptstate.CloseCompleted)
	h.q.OnTurnFolded(theWorkspace, "t2", "t1")
	h.watcher.running("t3")
	h.q.OnTurnFolded(theWorkspace, "t1", "t3")
	return h
}

// stoodThenFoldedIntoTheEnded has t1 stand as its own turn once the turn it was
// sent to join ended as HOW, with t2 held behind it, and then t1's row states it
// was folded into that ended turn: nothing is left in flight.
func stoodThenFoldedIntoTheEnded(t *testing.T, how promptstate.TurnClose) *harness {
	t.Helper()
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	flush(t, h)
	behind := submission("t2", "an unrelated question")
	if err := h.db.PutHeldPrompt(context.Background(), promptstate.HeldPrompt{
		Workspace: theWorkspace, Turn: "t2", Said: behind.Said, Origin: behind.Origin.String(), QueuedAt: instant,
	}); err != nil {
		t.Fatalf("PutHeldPrompt: %v", err)
	}
	h.watcher.running("t1")
	h.q.OnTurnEnded(theWorkspace, "running-turn", how)
	h.watcher.idle()
	h.q.OnTurnFolded(theWorkspace, "t1", "running-turn")
	return h
}

// TestAStoodJoinFoldedIntoTheEndedTurnEndsTheSessionsTurn covers the fold that
// reaches the queue after the turn that took the prompt in ended: the turn it
// stood as never ran and no other runs, so the session is free.
func TestAStoodJoinFoldedIntoTheEndedTurnEndsTheSessionsTurn(t *testing.T) {
	tests := []struct {
		name string
		how  promptstate.TurnClose
		// wantResubmitted is whether t1's words go to the session again.
		wantResubmitted bool
	}{
		{name: "it answered the prompt", how: promptstate.CloseCompleted},
		{name: "it failed, so nothing answered the prompt", how: promptstate.CloseFailed, wantResubmitted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange, Act
			h := stoodThenFoldedIntoTheEnded(t, tt.how)

			// Assert
			if how, ok := h.db.closedTurn("t1"); !ok || how != promptstate.CloseFolded {
				t.Fatalf("close = (%s, %v), want t1 folded", how, ok)
			}
			if started := h.sender.started(); len(started) == 0 || started[0] != "t2" {
				t.Fatalf("started = %v, want the prompt held behind it delivered", started)
			}
			moved := logged(h.log.Records(), dlog.LevelInfo, opJoin, "resubmitted a prompt folded into a turn that failed, so it is answered as its own turn")
			if moved != tt.wantResubmitted {
				t.Fatalf("t1 resubmitted = %v, want %v", moved, tt.wantResubmitted)
			}
			if logged(h.log.Records(), dlog.LevelError, opJoin, "a turn closed as folded that was not the prompt joining the running turn") {
				t.Fatalf("records = %+v, want the fold taken as the stood prompt's", h.log.Records())
			}
			for _, end := range h.banners.raised() {
				if end.How == promptstate.CloseFolded {
					t.Fatalf("banners = %+v, want none for a turn that never ran", h.banners.raised())
				}
			}
		})
	}
}

// TestEveryJoinFoldedIntoTheEndedTurnFollowsThatTurnsEnd covers two joins folded
// into a turn whose end was told before either fold: each prompt's fate is that
// turn's, never the fate of the join standing in flight as its fold is told.
func TestEveryJoinFoldedIntoTheEndedTurnFollowsThatTurnsEnd(t *testing.T) {
	bothFold := func(h *harness) {
		h.watcher.running("t2")
		h.q.OnTurnFolded(theWorkspace, "t1", "running-turn")
		h.watcher.idle()
		h.q.OnTurnFolded(theWorkspace, "t2", "running-turn")
	}
	theSecondFirst := func(h *harness) {
		h.q.OnTurnFolded(theWorkspace, "t2", "running-turn")
		h.watcher.idle()
		h.q.OnTurnFolded(theWorkspace, "t1", "running-turn")
	}
	theSecondRuns := func(how promptstate.TurnClose) func(h *harness) {
		return func(h *harness) {
			h.watcher.running("t2")
			h.q.OnTurnFolded(theWorkspace, "t1", "running-turn")
			h.watcher.idle()
			h.q.OnTurnEnded(theWorkspace, "t2", how)
		}
	}
	tests := []struct {
		name string
		// how the turn both were sent to join ended, before either fold is told.
		how  promptstate.TurnClose
		then func(h *harness)
		// want are the prompts resubmitted, in order.
		want []ids.TurnID
	}{
		{name: "it failed, and both are resubmitted", how: promptstate.CloseFailed, then: bothFold, want: []ids.TurnID{"t1", "t2"}},
		{name: "it failed, and the waiting one's fold is told first", how: promptstate.CloseFailed, then: theSecondFirst, want: []ids.TurnID{"t2", "t1"}},
		{name: "it answered both", how: promptstate.CloseCompleted, then: bothFold},
		{name: "it failed, and the other join ran and completed", how: promptstate.CloseFailed, then: theSecondRuns(promptstate.CloseCompleted), want: []ids.TurnID{"t1"}},
		{name: "it answered the first, and the other join ran and failed", how: promptstate.CloseCompleted, then: theSecondRuns(promptstate.CloseFailed)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			queuedBehind(t, h, "t1", "t2")
			flush(t, h)
			h.watcher.running("t1")
			h.q.OnTurnEnded(theWorkspace, "running-turn", tt.how)

			// Act
			tt.then(h)

			// Assert
			var got []ids.TurnID
			for _, moved := range h.db.recordedSuccessions() {
				got = append(got, moved.Turn)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("resubmitted = %v, want %v", got, tt.want)
			}
			h.q.mu.Lock()
			defer h.q.mu.Unlock()
			if state := h.q.states[theWorkspace]; len(state.folded) != 0 || len(state.joins) != 0 {
				t.Fatalf("folded = %+v, joins = %+v; want nothing left waiting on a turn that is over", state.folded, state.joins)
			}
		})
	}
}

// TestAStoodJoinFoldedIntoAJoinThatEndedFirstEndsTheSessionsTurn covers the
// vendor running the later of two joins: that one's end is told while the first
// still stands in flight, and the row folding the first into it comes after.
func TestAStoodJoinFoldedIntoAJoinThatEndedFirstEndsTheSessionsTurn(t *testing.T) {
	tests := []struct {
		name string
		how  promptstate.TurnClose
		want []ids.TurnID
	}{
		{name: "it answered the prompt", how: promptstate.CloseCompleted},
		{name: "it failed, so the prompt is resubmitted", how: promptstate.CloseFailed, want: []ids.TurnID{"t1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			queuedBehind(t, h, "t1", "t2")
			flush(t, h)
			h.watcher.running("t1")
			h.q.OnTurnEnded(theWorkspace, "running-turn", promptstate.CloseCompleted)
			h.q.OnTurnEnded(theWorkspace, "t2", tt.how)
			h.watcher.idle()
			cleared := len(h.footer.startedTurns())

			// Act
			h.q.OnTurnFolded(theWorkspace, "t1", "t2")

			// Assert
			var got []ids.TurnID
			for _, moved := range h.db.recordedSuccessions() {
				got = append(got, moved.Turn)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("resubmitted = %v, want %v", got, tt.want)
			}
			if turns := h.footer.startedTurns(); len(turns) <= cleared || turns[cleared] != nil {
				t.Fatalf("footer turns = %+v, want the turn that never ran taken down", turns)
			}
			if logged(h.log.Records(), dlog.LevelError, opJoin, foldedNotMine) {
				t.Fatalf("records = %+v, want the fold met as the stood join's", h.log.Records())
			}
		})
	}
}

func TestAFoldWhoseTurnCannotBeReadIsAnErrorAndStillCloses(t *testing.T) {
	// Arrange
	h := newHarness(t)
	sentToJoin(t, h)
	h.db.turnErr = errors.New("the store is gone")

	// Act
	h.q.OnTurnFolded(theWorkspace, "t1", "running-turn")

	// Assert
	r, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opJoin,
		Message: "could not read whether the turn that took a folded prompt is over; if it failed, the prompt is not resubmitted"})
	if !found || r.Context["folded_into"] != "running-turn" || r.Context["cause"] != "the store is gone" {
		t.Fatalf("record = %+v (found %v), want an ERROR naming the turn and the cause", r, found)
	}
	if how, ok := h.db.closedTurn("t1"); !ok || how != promptstate.CloseFolded {
		t.Fatalf("close = (%s, %v), want folded", how, ok)
	}
}

func TestAStoodJoinFoldedIntoTheEndedTurnLeavesTheFooterNoTurn(t *testing.T) {
	// Arrange: nothing is held behind the join.
	h := newHarness(t)
	queuedBehind(t, h, "t1")
	flush(t, h)
	h.watcher.running("t1")
	h.q.OnTurnEnded(theWorkspace, "running-turn", promptstate.CloseCompleted)
	h.watcher.idle()

	// Act
	h.q.OnTurnFolded(theWorkspace, "t1", "running-turn")

	// Assert
	turns := h.footer.startedTurns()
	if len(turns) == 0 || turns[len(turns)-1] != nil {
		t.Fatalf("footer turns = %+v, want the turn that never ran taken down", turns)
	}
}

func TestAStoodJoinFoldedIntoAnotherLeavesNoJoinWaiting(t *testing.T) {
	// Arrange, Act
	h := stoodThenFolded(t)

	// Assert
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	if joins := h.q.states[theWorkspace].joins; len(joins) != 0 {
		t.Fatalf("joins = %+v, want none: t3 runs, and t1 and t2 were folded into it", joins)
	}
}

func TestAStoodJoinFoldedIntoAnotherGivesTheFooterTheTurnThatRuns(t *testing.T) {
	// Arrange, Act
	h := stoodThenFolded(t)

	// Assert
	turns := h.footer.startedTurns()
	if len(turns) == 0 || turns[len(turns)-1] == nil || turns[len(turns)-1].ID != "t3" {
		t.Fatalf("footer turns = %+v, want t3 last", turns)
	}
}

func TestEveryPromptFoldedIntoTheJoinThatRunsIsResubmittedWhenItFails(t *testing.T) {
	// Arrange
	h := stoodThenFolded(t)
	h.watcher.idle()

	// Act
	h.q.OnTurnEnded(theWorkspace, "t3", promptstate.CloseFailed)

	// Assert
	h.q.mu.Lock()
	kept := len(h.q.states[theWorkspace].folded)
	h.q.mu.Unlock()
	if got := h.db.recordedSuccessions(); len(got) != 2 || kept != 0 {
		t.Fatalf("successions = %+v, kept = %d; want t1 and t2 each resubmitted once", got, kept)
	}
}

func TestRestandLockedChangesNothingForAFoldItDoesNotOwn(t *testing.T) {
	tests := []struct {
		name            string
		folded, running ids.TurnID
	}{
		{name: "the folded turn was not the join stood", folded: "other", running: "t2"},
		{name: "the turn running waits to join nothing", folded: "t1", running: "other"},
		{name: "no turn is named", folded: "", running: "t2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			state := &wsState{stood: joiningPrompt{turn: "t1"}, joins: []joiningPrompt{{turn: "t2", into: "t1"}}}

			// Act
			_, _, ok := state.restandLocked(tt.folded, tt.running)

			// Assert
			if ok || state.stood.turn != "t1" || len(state.joins) != 1 {
				t.Fatalf("ok = %v, stood = %+v, joins = %+v; want nothing changed", ok, state.stood, state.joins)
			}
		})
	}
}

func TestAFlushSendsNothingAheadOfAStandingFinish(t *testing.T) {
	// Arrange
	h := newHarness(t)
	queuedBehind(t, h, "t1", "t2")
	h.finishes.due = true

	// Act
	flush(t, h)

	// Assert
	if joins := h.sender.joins; len(joins) != 0 || !stillHeld(t, h, "t1") || !stillHeld(t, h, "t2") {
		t.Fatalf("joins = %v, want both prompts kept held", joins)
	}
}
