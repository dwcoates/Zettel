package merge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/state/mergestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

const mediatorOne = ids.WorkspaceID("mediator-batch-1")

// batchFeed addresses the bubble of the batch mediatorOne repairs.
var batchFeed = headFeedID(mediatorOne, batchLedger(mediatorOne)).GetValue()

// headsOf answers the merge heads drawn on WS's feed, oldest first.
func (f *fakeFeed) headsOf(ws ids.WorkspaceID) []*frontendv1.FeedMerge {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*frontendv1.FeedMerge
	for _, r := range f.rows {
		if merge := r.Row.GetActivity().GetMerge(); r.WS == ws && merge != nil {
			out = append(out, merge)
		}
	}
	return out
}

// tabLabelsOf answers the labels of the top-level tabs drawn in WS's bubbles, each
// once, in the order they first appeared.
func (f *fakeFeed) tabLabelsOf(ws ids.WorkspaceID) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rows {
		if tab := r.Row.GetMergeTab(); r.WS == ws && tab != nil && r.Row.GetParent() == nil && !slices.Contains(out, tab.GetLabel().GetText()) {
			out = append(out, tab.GetLabel().GetText())
		}
	}
	return out
}

// repairing holds the queue of a batch of alpha and beta in the turn, of beta's own
// workspace, that resolves beta's conflict with alpha. RELEASE ends the turn, and
// answers how beta's pass ended.
func repairing(t *testing.T) (b *batched, release func() error) {
	t.Helper()
	b = batching(t, "alpha", "beta")
	b.git.conflict("beta1", "alpha1", "x.go")
	return b, heldInRepair(t, b)
}

// fixing is repairing for the mediator's turn that fixes the batch's failing tests.
func fixing(t *testing.T) (b *batched, release func() error) {
	t.Helper()
	b = batching(t, "alpha", "beta")
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	return b, heldInRepair(t, b)
}

// heldInRepair runs B's batch of alpha and beta into its first repair's turn.
func heldInRepair(t *testing.T, b *batched) (release func() error) {
	t.Helper()
	b.chooses(t, "alpha beta")
	b.round()
	b.promote(t)
	gate, started := make(chan struct{}), make(chan ids.TurnID, 4)
	b.h.mu.Lock()
	b.h.awaitGate, b.h.awaitStarted = gate, started
	b.h.mu.Unlock()
	done := admitAsync(b.h, context.Background())
	receiveWithin(t, started, "the turn repairing beta")
	return func() error {
		close(gate)
		return receiveWithin(t, done, "beta ending its pass")
	}
}

func TestABatchsMergesDrawInItsMediatorsBubble(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	drawn := b.h.feed.tabLabelsOf(mediatorOne)
	for _, want := range []string{"rebasing alpha", "committing alpha", "rebasing beta", "testing"} {
		if !slices.Contains(drawn, want) {
			t.Errorf("the batch's bubble drew the tabs %v, want %q among them", drawn, want)
		}
	}
	for _, ws := range []ids.WorkspaceID{"ws-alpha", "ws-beta"} {
		if own := b.h.feed.tabLabelsOf(ws); !slices.Equal(own, []string{"waiting"}) {
			t.Errorf("%s drew the tabs %v in its own bubble, want its queue alone", ws, own)
		}
	}
}

func TestABatchsTestOutputIsStoredUnderTheRowThatDrawsIt(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.repairs = "beta"
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	drawn := map[string]bool{}
	b.h.feed.mu.Lock()
	for _, r := range b.h.feed.rows {
		if r.WS == mediatorOne {
			drawn[r.Row.GetId().GetValue()] = true
		}
	}
	b.h.feed.mu.Unlock()
	b.h.db.mu.Lock()
	defer b.h.db.mu.Unlock()
	if len(b.h.db.runOutputsOf) == 0 {
		t.Fatal("no test output was stored")
	}
	for row, ws := range b.h.db.runOutputsOf {
		if ws != mediatorOne || !drawn[row] {
			t.Errorf("the output of row %s is stored under %s (drawn in the batch's bubble: %v), want it with the row the mediator's feed draws", row, ws, drawn[row])
		}
	}
}

func TestEveryBubbleOfALandedBatchOpensTheBatchs(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")

	// Act
	b.settle(t)

	// Assert
	commits := map[string]bool{}
	for _, ws := range []ids.WorkspaceID{"ws-alpha", "ws-beta"} {
		heads := b.h.feed.headsOf(ws)
		last := heads[len(heads)-1]
		shared := last.GetHead().GetSharedBubble()
		if last.GetSuccess() == nil || shared.GetFeed().GetValue() != batchFeed || shared.GetWorkspace().GetId() != string(mediatorOne) || shared.GetWorkspace().GetDir() != "/w/batch-1" {
			t.Errorf("the last head of %s is %v, want it landed and opening the batch's bubble", ws, last)
		}
		commits[last.GetSuccess().GetCommit()] = true
	}
	if len(commits) != 2 {
		t.Errorf("the merges landed as %v, want each head to keep its own commit", commits)
	}
	heads := b.h.feed.headsOf(mediatorOne)
	last := heads[len(heads)-1]
	beta := b.h.feed.headsOf("ws-beta")
	if last.GetSuccess().GetCommit() != beta[len(beta)-1].GetSuccess().GetCommit() || last.GetHead().GetBranchLine().GetSource().GetText() != "batch-1" || last.GetHead().GetSharedBubble() != nil {
		t.Errorf("the batch's own last head is %v, want it landed as its last merge did, under the batch's name", last)
	}
}

func TestALiveBatchsBubblesReadTheSame(t *testing.T) {
	// Arrange and act: alpha is brought in, and beta's conflict is being resolved.
	b, release := repairing(t)
	b.h.o.redrawNow(t, scopedKey(b.h))

	// Assert
	var clocks []int64
	for _, ws := range []ids.WorkspaceID{mediatorOne, "ws-alpha", "ws-beta"} {
		heads := b.h.feed.headsOf(ws)
		last := heads[len(heads)-1]
		if last.GetUpdate().GetMerging() == nil {
			t.Errorf("the head of %s is %v, want it merging", ws, last)
		}
		clocks = append(clocks, last.GetHead().GetRuntime().GetStartedAtMs())
	}
	if len(slices.Compact(clocks)) != 1 {
		t.Errorf("the heads count from %v, want one instant", clocks)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

// redrawNow redraws REPO's queue on the caller's goroutine.
func (o *orchestrator) redrawNow(t *testing.T, repo mergestate.RepoKey) {
	t.Helper()
	if _, err := o.republishQueue(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
}

func TestARepairsTurnDrawsInTheBatchsBubble(t *testing.T) {
	// Arrange and act
	b, release := fixing(t)
	b.h.feed.mu.Lock()
	during := b.h.feed.addressed[mediatorOne]
	b.h.feed.mu.Unlock()
	if err := release(); err != nil {
		t.Fatal(err)
	}
	b.settle(t)

	// Assert
	if during == nil || during.Feed.Merge == nil || *during.Feed.Merge != batchLedger(mediatorOne) || during.Parent.Row.ID != rowTestsRunFixing {
		t.Fatalf("the mediator's output was addressed to %+v, want its fixing tab in the batch's bubble", during)
	}
	b.h.feed.mu.Lock()
	defer b.h.feed.mu.Unlock()
	if after := b.h.feed.addressed[mediatorOne]; after != nil {
		t.Fatalf("the mediator's output is still addressed to %+v, want it withdrawn", after)
	}
}

func TestAnInterruptOfABatchsTabStopsItsMediator(t *testing.T) {
	// Arrange
	b, release := fixing(t)
	b.h.interruptRunning = true
	b.h.feed.mu.Lock()
	tab := *b.h.feed.addressed[mediatorOne].Parent
	b.h.feed.mu.Unlock()

	// Act
	running, err := b.h.o.InterruptTab(context.Background(), mediatorOne, tab)

	// Assert
	if err != nil || !running {
		t.Errorf("InterruptTab = %v, %v; want the mediator's turn stopped", running, err)
	}
	b.h.mu.Lock()
	if !slices.Equal(b.h.interrupted, []ids.WorkspaceID{mediatorOne}) {
		t.Errorf("interrupted %v, want the mediator", b.h.interrupted)
	}
	b.h.mu.Unlock()
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestAnInterruptOfAConflictInABatchStopsTheMergesOwnWorkspace(t *testing.T) {
	// Arrange
	b, release := repairing(t)
	b.h.interruptRunning = true
	lease, _ := b.h.o.leaseOf("ws-beta")
	tab := b.h.o.tabHome("ws-beta", lease, resolutionKey(1, 0))

	// Act
	running, err := b.h.o.InterruptTab(context.Background(), mediatorOne, tab)

	// Assert
	if err != nil || !running || tab.WS != mediatorOne {
		t.Errorf("InterruptTab of %+v = %v, %v; want the turn the batch's bubble draws stopped", tab, running, err)
	}
	b.h.mu.Lock()
	if !slices.Equal(b.h.interrupted, []ids.WorkspaceID{"ws-beta"}) {
		t.Errorf("interrupted %v, want beta", b.h.interrupted)
	}
	b.h.mu.Unlock()
	b.h.feed.mu.Lock()
	if addressed := b.h.feed.addressed[mediatorOne]; addressed != nil {
		t.Errorf("the mediator's output is addressed to %+v, want none while beta resolves", addressed)
	}
	b.h.feed.mu.Unlock()
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestAMergeThatLeavesTheQueueHasItsOwnBubbleAgain(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
	})
	b.choose(t, "alpha beta")()
	b.h.o.redrawNow(t, scopedKey(b.h))
	shown := b.h.feed.headsOf("ws-alpha")

	// Act
	err := b.h.o.DropFromBatch(context.Background(), "ws-fixer", "alpha", "it undoes the other")

	// Assert
	if err != nil {
		t.Fatalf("DropFromBatch: %v", err)
	}
	if got := shown[len(shown)-1]; got.GetHead().GetSharedBubble().GetFeed().GetValue() != batchFeed {
		t.Fatalf("the head in the batch is %v, want it opening the batch's bubble", got)
	}
	heads := b.h.feed.headsOf("ws-alpha")
	if last := heads[len(heads)-1]; last.GetError().GetAbandoned() == nil || last.GetHead().GetSharedBubble() != nil {
		t.Fatalf("the dropped merge's last head is %v, want it ended and opening its own bubble", last)
	}
}

func TestAMergeMovesAndSettlesWhatItLeavesUnderTheHeadBooksLock(t *testing.T) {
	// Arrange: beta draws a live conflict in its batch's bubble.
	b, release := repairing(t)
	lease, ok := b.h.o.leaseOf("ws-beta")
	if !ok {
		t.Fatal("beta holds no ledger identity")
	}
	drew, unlocked := false, false
	onNextUpsert(b.h, func() {
		drew = true
		if b.h.o.heads.mu.TryLock() {
			unlocked = true
			b.h.o.heads.mu.Unlock()
		}
	})

	// Act
	b.h.o.drawBubbleIn(context.Background(), scopedKey(b.h), "ws-beta", lease, nil)

	// Assert
	if !drew || unlocked {
		t.Errorf("drew %v, unlocked %v; want what it left settled under the lock", drew, unlocked)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestACutRedrawMovesNoMergeAndLeavesItToTheNext(t *testing.T) {
	// Arrange
	b, release := repairing(t)
	lease, ok := b.h.o.leaseOf("ws-beta")
	if !ok {
		t.Fatal("beta holds no ledger identity")
	}
	cut, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	b.h.o.drawBubbleIn(cut, scopedKey(b.h), "ws-beta", lease, nil)
	afterCut := b.h.o.tabHome("ws-beta", lease, resolutionKey(1, 0)).WS
	b.h.o.drawBubbleIn(context.Background(), scopedKey(b.h), "ws-beta", lease, nil)
	afterNext := b.h.o.tabHome("ws-beta", lease, resolutionKey(1, 0)).WS

	// Assert
	if afterCut != mediatorOne || afterNext != "ws-beta" {
		t.Errorf("beta draws at %s after the cut redraw and at %s after the next, want its batch's bubble and then its own", afterCut, afterNext)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestAMergeThatMovesSettlesWhatItLeaves(t *testing.T) {
	// Arrange: beta draws a live conflict in its batch's bubble.
	b, release := repairing(t)
	lease, ok := b.h.o.leaseOf("ws-beta")
	if !ok {
		t.Fatal("beta holds no ledger identity")
	}

	// Act
	b.h.o.drawBubbleIn(context.Background(), scopedKey(b.h), "ws-beta", lease, nil)

	// Assert
	b.h.feed.mu.Lock()
	last := map[string]*frontendv1.FeedRow{}
	for _, r := range b.h.feed.rows {
		if r.WS == mediatorOne && r.Row.GetMergeTab() != nil {
			last[r.Row.GetId().GetValue()] = r.Row
		}
	}
	b.h.feed.mu.Unlock()
	for id, row := range last {
		if settleRunningStates(row.ProtoReflect(), 1, "still running") {
			t.Errorf("the tab %s (%s) still runs in the bubble beta left", id, row.GetMergeTab().GetLabel())
		}
	}
	if home := b.h.o.tabHome("ws-beta", lease, resolutionKey(1, 0)); home.WS != "ws-beta" {
		t.Errorf("beta draws at %+v, want its own bubble", home)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestARestartPlacesAMergeInItsBatchsBubble(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *batched)
		want    ids.WorkspaceID
	}{
		{name: "a batch that stands", arrange: func(*batched) {}, want: mediatorOne},
		{name: "a batch that cannot be read", arrange: func(b *batched) {
			b.h.db.mu.Lock()
			delete(b.h.db.workspaces, mediatorOne)
			b.h.db.mu.Unlock()
		}, want: "ws-alpha"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
			})
			b.choose(t, "alpha beta")()
			lease, _ := b.h.o.leaseOf("ws-alpha")
			b.h.o.bubbleTabs.forget(lease)
			tt.arrange(b)

			// Act
			b.h.o.placeBubbleOf(context.Background(), scopedKey(b.h), "ws-alpha")

			// Assert
			if home := b.h.o.tabHome("ws-alpha", lease, rebasingKey()); home.WS != tt.want {
				t.Fatalf("alpha draws at %+v, want %s", home, tt.want)
			}
			if _, failed := b.h.recordFor(dlog.LevelError, opBatchBubble); failed != (tt.want != mediatorOne) {
				t.Fatalf("recorded a failure: %v, want one only for the batch that cannot be read", failed)
			}
		})
	}
}

func TestABatchsBubbleEndsOnceItsMediatorIsClosed(t *testing.T) {
	// Arrange: the batch's merges are dropped before it lands.
	b := batching(t, "alpha", "beta")
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
	})
	b.choose(t, "alpha beta")()
	b.h.o.redrawNow(t, scopedKey(b.h))
	for _, name := range []string{"alpha", "beta"} {
		if err := b.h.o.DropFromBatch(context.Background(), "ws-fixer", name, "why"); err != nil {
			t.Fatal(err)
		}
	}
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Mediators = []ids.WorkspaceID{mediatorOne} })
	b.h.o.redrawNow(t, scopedKey(b.h))
	open := b.h.feed.headsOf(mediatorOne)

	// Act
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Mediators = nil })
	b.h.o.redrawNow(t, scopedKey(b.h))

	// Assert
	if last := open[len(open)-1]; last.GetUpdate() == nil {
		t.Fatalf("the bubble of a mediator still open is %v, want it live", last)
	}
	heads := b.h.feed.headsOf(mediatorOne)
	if last := heads[len(heads)-1]; last.GetError().GetAbandoned() == nil {
		t.Fatalf("the bubble of a closed mediator is %v, want it ended", last)
	}
}

func TestABatchStandsRefusesNoFailedRead(t *testing.T) {
	// Arrange
	b := batching(t)
	ghost := ids.WorkspaceID("ghost")

	// Act
	_, err := b.h.o.batchStands(context.Background(), batchLedger(ghost), ghost)
	own, ownErr := b.h.o.batchStands(context.Background(), "lease-1", ghost)

	// Assert
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("batchStands of a mediator nobody registered = %v, want the read's failure", err)
	}
	if own || ownErr != nil {
		t.Fatalf("batchStands of a merge's own bubble = %v, %v; want it asked nothing", own, ownErr)
	}
}

func TestABatchsTabsAreKeyedByTheirMerge(t *testing.T) {
	// Arrange
	bubble := &batchBubble{member: "alpha"}

	// Act
	first, second := bubble.key("lease-a", resolutionKey(1, 0)), bubble.key("lease-b", resolutionKey(1, 0))

	// Assert
	if first.sub == second.sub || first.parent.sub == second.parent.sub {
		t.Fatalf("two merges draw %+v and %+v, want rows of their own", first, second)
	}
	if !strings.HasSuffix(first.sub, resolutionKey(1, 0).sub) || first.id != rowConflictResolution {
		t.Fatalf("the key %+v, want the tab's own under its merge", first)
	}
	if feedid.Encode(tabRef("ws", "l", first)) == nil {
		t.Fatal("the key addresses no row")
	}
}

func TestABatchOfOneDrawsInItsMergesOwnBubble(t *testing.T) {
	// Arrange
	b := batching(t, "alpha")
	b.chooses(t, "alpha")

	// Act
	b.settle(t)

	// Assert
	if drawn := b.h.feed.tabLabelsOf("ws-alpha"); !slices.Contains(drawn, "testing") {
		t.Errorf("alpha drew the tabs %v in its own bubble, want its tests among them", drawn)
	}
	heads := b.h.feed.headsOf("ws-alpha")
	if last := heads[len(heads)-1]; last.GetSuccess() == nil || last.GetHead().GetSharedBubble() != nil {
		t.Errorf("alpha's last head is %v, want it landed and opening its own bubble", last)
	}
}

func TestABatchOfOneMovesToItsMediatorsBubbleAsAnotherJoins(t *testing.T) {
	// Arrange: beta was rebased, alone, in its own bubble.
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "alpha", "beta")
	b.round()
	b.ahead()
	alone := b.h.feed.tabLabelsOf("ws-beta")

	// Act
	err := b.add("beta", "gamma", "batch-1")
	b.settle(t)

	// Assert
	if err != nil || len(alone) == 0 {
		t.Fatalf("AddToBatch = %v after beta drew %v alone, want it added to a batch that drew something", err, alone)
	}
	if own := b.h.feed.tabLabelsOf("ws-beta"); !slices.Equal(own, alone) {
		t.Errorf("beta drew %v in its own bubble, want only what it drew alone: %v", own, alone)
	}
	drawn := b.h.feed.tabLabelsOf(mediatorOne)
	for _, want := range []string{"rebasing gamma", "testing"} {
		if !slices.Contains(drawn, want) {
			t.Errorf("the batch's bubble drew the tabs %v, want %q among them", drawn, want)
		}
	}
	for _, ws := range []ids.WorkspaceID{"ws-beta", "ws-gamma"} {
		heads := b.h.feed.headsOf(ws)
		if last := heads[len(heads)-1]; last.GetSuccess() == nil || last.GetHead().GetSharedBubble().GetFeed().GetValue() != batchFeed {
			t.Errorf("the last head of %s is %v, want it landed and opening the batch's bubble", ws, last)
		}
	}
}
