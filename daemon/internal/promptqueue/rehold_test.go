package promptqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
)

// triedUnderBlock holds t1 under a usage limit, then sends t2 with nothing
// running, which tries t1 now: t1 is the turn in flight, t2 held behind it.
func triedUnderBlock(t *testing.T, h *harness) {
	t.Helper()
	heldUnderBlock(t, h, "usage_limit", "t1")
	submitAll(t, h, "t2")
	if got := h.sender.started(); !slices.Equal(got, []ids.TurnID{"t1"}) {
		t.Fatalf("started = %v, want [t1] tried now", got)
	}
}

// endTried ends the tried turn t1 as HOW, the session idle again.
func endTried(h *harness, how promptstate.TurnClose) {
	h.watcher.idle()
	h.q.OnTurnEnded(theWorkspace, "t1", how)
}

// standingInOrder is the workspace's standing holds in queue order.
func standingInOrder(t *testing.T, h *harness) []promptstate.HeldPrompt {
	t.Helper()
	held, err := h.db.HeldPrompts(context.Background(), theWorkspace)
	if err != nil {
		t.Fatalf("HeldPrompts: %v", err)
	}
	slices.SortStableFunc(held, func(a, b promptstate.HeldPrompt) int { return a.QueuedAt.Compare(b.QueuedAt) })
	return held
}

func TestATriedPromptTheVendorBlocksIsReHeldInItsPlace(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	held := standingInOrder(t, h)
	if len(held) != 2 || saidText(held[0].Said) != "prompt t1" || !heldOnReconnect(held[0]) || held[1].Turn != "t2" {
		t.Fatalf("standing = %+v, want t1's prompt held after reconnect ahead of t2", held)
	}
}

func TestAReHeldPromptCarriesANewTurn(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	held := standingInOrder(t, h)
	if len(held) == 0 || saidText(held[0].Said) != "prompt t1" {
		t.Fatalf("standing = %+v, want t1's prompt re-held at the head", held)
	}
	if held[0].Turn == "t1" || held[0].Turn == "" {
		t.Fatalf("re-held turn = %q, want a newly minted turn: t1 was started once", held[0].Turn)
	}
}

func TestATriedPromptTheVendorBlocksIsCutFromTheVendorConversation(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	if got := h.sender.rolledBack(); !slices.Equal(got, []ids.TurnID{"t1"}) {
		t.Fatalf("rolled back = %v, want [t1] cut so it is never said twice", got)
	}
}

func TestATriedPromptTheVendorBlocksLeavesNoFailedExchangeInTheFeed(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	if got := h.feed.rolledBackTurns(); !slices.Equal(got, []ids.TurnID{"t1"}) {
		t.Fatalf("feed rolled back = %v, want [t1] removed from the feed", got)
	}
}

func TestTheBlockedTurnEndDeliversNothing(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	if got := h.sender.started(); !slices.Equal(got, []ids.TurnID{"t1"}) {
		t.Fatalf("started = %v, want only the one try while the block stands", got)
	}
}

func TestAReHeldPromptIsRedeliveredUnderItsNewTurnWhenTheVendorServes(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)
	endTried(h, promptstate.CloseFailed)
	again := standingInOrder(t, h)[0].Turn

	// Act
	vendorServes(h)

	// Assert
	if got := h.sender.started(); !slices.Equal(got, []ids.TurnID{"t1", again}) {
		t.Fatalf("started = %v, want [t1 %s]: the re-held prompt goes first, under its new turn", got, again)
	}
}

func TestAPromptTheVendorNeverRecordedIsReHeldWithNothingCut(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)
	h.sender.rollBackErr = fmt.Errorf("%w: refused", ErrPromptNotRecorded)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	if held := standingInOrder(t, h); len(held) != 2 || saidText(held[0].Said) != "prompt t1" {
		t.Fatalf("standing = %+v, want t1's prompt re-held ahead of t2", held)
	}
}

func TestATriedTurnThatIsNotReHeldStaysAsItWas(t *testing.T) {
	tests := []struct {
		name        string
		how         promptstate.TurnClose
		block       string
		rollBackErr error
		wantCut     bool
	}{
		{name: "the turn completed", how: promptstate.CloseCompleted, block: "usage_limit"},
		{name: "the turn was killed", how: promptstate.CloseKilled, block: "usage_limit"},
		{name: "the turn failed with no vendor block", how: promptstate.CloseFailed, block: ""},
		{name: "the cut was refused: it stays in the vendor conversation", how: promptstate.CloseFailed, block: "usage_limit",
			rollBackErr: errors.New("RollBackSession refused: unseen_prompt"), wantCut: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newVendorBlockHarness(t)
			triedUnderBlock(t, h)
			h.footer.standVendorBlock(tc.block)
			h.sender.rollBackErr = tc.rollBackErr

			// Act
			endTried(h, tc.how)

			// Assert
			cut := len(h.sender.rolledBack()) > 0
			for _, held := range standingInOrder(t, h) {
				if saidText(held.Said) == "prompt t1" {
					t.Fatalf("t1's prompt was re-held as %+v, want it left as the turn it was", held)
				}
			}
			if cut != tc.wantCut || len(h.feed.rolledBackTurns()) != 0 {
				t.Fatalf("cut = %v, feed rolled back = %v, want cut %v and nothing removed from the feed", cut, h.feed.rolledBackTurns(), tc.wantCut)
			}
		})
	}
}

func TestATriedTurnEndingWhileAnotherRunsIsNotReHeld(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)
	h.watcher.running("t9")

	// Act
	h.q.OnTurnEnded(theWorkspace, "t1", promptstate.CloseFailed)

	// Assert
	if got := h.sender.rolledBack(); len(got) != 0 {
		t.Fatalf("rolled back = %v, want no cut while another turn runs", got)
	}
}

func TestTheReHoldIsRecordedAtInfo(t *testing.T) {
	// Arrange
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)

	// Act
	endTried(h, promptstate.CloseFailed)

	// Assert
	if !logged(h.log.Records(), "info", opTurnEnded, "the vendor blocked the tried prompt; it is back on the after-reconnect hold in its place") {
		t.Fatalf("no INFO record of the re-hold")
	}
}

func TestHeldAgainKeepsThePromptsWordsAndPlaceUnderANewTurn(t *testing.T) {
	// Arrange
	queued := instant.Add(-time.Minute)
	held := promptstate.HeldPrompt{Workspace: theWorkspace, Turn: "t1", Said: textSaid("the words"), QueuedAt: queued, Origin: "PROMPT_ORIGIN_USER_SENT"}
	// Act
	again := heldAgain(held, nil, nil)
	// Assert
	if again.Turn == "" || again.Turn == "t1" || !again.QueuedAt.Equal(queued) || saidText(again.Said) != "the words" || again.Origin != held.Origin {
		t.Fatalf("held again = %+v, want t1's words, origin and place under a new turn", again)
	}
}

func TestHeldAgainRecordsTheMoveFromTheTurnItLeft(t *testing.T) {
	// Arrange
	held := promptstate.HeldPrompt{Workspace: theWorkspace, Turn: "t1", Said: textSaid("the words")}
	// Act
	again := heldAgain(held, nil, nil)
	// Assert
	if again.ReheldFrom == nil || *again.ReheldFrom != "t1" {
		t.Fatalf("ReheldFrom = %v, want the turn the prompt left", again.ReheldFrom)
	}
}

func TestHeldAgainStandsUnderTheGivenHoldAndVerdict(t *testing.T) {
	// Arrange
	kind := promptstate.HoldReconnect
	verdict := &promptstate.Classification{Arm: promptstate.ArmHoldForTurnEnd, Reason: "why", At: instant}
	// Act
	again := heldAgain(promptstate.HeldPrompt{Turn: "t1"}, &kind, verdict)
	// Assert
	if again.Hold != &kind || again.Classification != verdict {
		t.Fatalf("held again = %+v, want the given hold and verdict", again)
	}
}

func TestHeldAgainDropsTheOldEntrysRetirementAndSchedule(t *testing.T) {
	// Arrange
	old := promptstate.HeldPrompt{
		Turn:           "t1",
		ScheduleID:     "schedule-1",
		Tombstone:      &promptstate.Tombstone{Kind: tombstoneDelivered, At: instant},
		Classification: &promptstate.Classification{Arm: promptstate.ArmAfterToolCall},
	}
	// Act
	again := heldAgain(old, nil, nil)
	// Assert
	if again.ScheduleID != "" || again.Tombstone != nil || again.Classification != nil || again.Hold != nil {
		t.Fatalf("held again = %+v, want no schedule, retirement, verdict or hold carried over", again)
	}
}

func TestACutTheShimsStandDownCutLeavesTheTriedTurnAndIsRecordedAtInfo(t *testing.T) {
	// Arrange.
	h := newVendorBlockHarness(t)
	triedUnderBlock(t, h)
	h.footer.standVendorBlock("usage_limit")
	h.sender.rollBackErr = fmt.Errorf("%w: shim RollBackSession refused: unspecified", ErrShimStoodDown)

	// Act.
	endTried(h, promptstate.CloseFailed)

	// Assert.
	for _, held := range standingInOrder(t, h) {
		if saidText(held.Said) == "prompt t1" {
			t.Fatalf("t1's prompt was re-held as %+v, want it left as the turn it was", held)
		}
	}
	if !logged(h.log.Records(), "info", opTurnEnded, "the vendor blocked the tried prompt and this daemon stood its shim down under the cut; it stays the failed turn it was, so it is never said twice") {
		t.Fatalf("records = %+v, want the stand-down at info", h.log.Records())
	}
	for _, r := range h.log.Records() {
		if r.Operation == opTurnEnded && (r.Level == "warn" || r.Level == "error") {
			t.Fatalf("record %+v, want no warn or error for the stand-down", r)
		}
	}
}

func TestATriedPromptIsNeverCutWhenThatWouldEndLiveWork(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		message string
		wantCut bool
	}{
		{
			name:    "work live before the cut",
			arrange: func(h *harness) { h.watcher.detached(monitors(1)) },
			message: "the vendor blocked the tried prompt, but cutting it out would end live background work; it stays the failed turn it was",
		},
		{
			name: "work the shim found as it was asked",
			arrange: func(h *harness) {
				h.sender.rollBackErr = fmt.Errorf("%w: one item", ErrWouldEndWork)
			},
			message: "the vendor blocked the tried prompt, and background work started before the cut could be made; it stays the failed turn it was",
			wantCut: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newVendorBlockHarness(t)
			triedUnderBlock(t, h)
			tc.arrange(h)

			// Act.
			endTried(h, promptstate.CloseFailed)

			// Assert.
			if asked := len(h.sender.rolledBack()) > 0; asked != tc.wantCut {
				t.Fatalf("cut asked for = %v, want %v", asked, tc.wantCut)
			}
			for _, held := range standingInOrder(t, h) {
				if saidText(held.Said) == "prompt t1" {
					t.Fatalf("t1's prompt was re-held as %+v, want it left as the turn it was", held)
				}
			}
			if len(h.feed.rolledBackTurns()) != 0 {
				t.Fatalf("feed rolled back = %v, want the failed turn still drawn", h.feed.rolledBackTurns())
			}
			if !logged(h.log.Records(), "info", opTurnEnded, tc.message) {
				t.Fatalf("records = %+v, want why nothing was cut at info", h.log.Records())
			}
		})
	}
}
