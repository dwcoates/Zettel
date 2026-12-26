package sessionwatcher

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/ids"
)

// frameFailed is the main agent's failed terminal, with the retry Zettel
// promises it when PROMISED (conversation.v1.AgentFailure.retry_promised).
func frameFailed(agent string, promised bool) *conversationv1.AgentFrame {
	failure := &conversationv1.AgentFailure{
		Failure: &conversationv1.AgentFailure_ApiRequestFailed{ApiRequestFailed: &conversationv1.ApiRequestFailed{}},
	}
	if promised {
		failure.RetryPromised = &conversationv1.AgentFailureRetryPromised{Attempt: 1}
	}
	return &conversationv1.AgentFrame{
		AgentId: agentID(agent),
		Result:  &conversationv1.AgentFrame_Failure{Failure: failure},
	}
}

// retryAbandoned is the session's statement that FAILED's promised retry was
// never made.
func retryAbandoned(failed string) *conversationv1.SessionUpdate {
	return &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_VendorErrorRetry{
		VendorErrorRetry: &conversationv1.SessionVendorErrorRetry{
			Stated: &conversationv1.SessionVendorErrorRetry_Abandoned{Abandoned: &conversationv1.SessionVendorErrorRetryAbandoned{
				FailedTurn: &conversationv1.TurnId{Value: failed},
				Cause:      "the shim stood down while the retry waited",
			}},
		},
	}}
}

// retryStep is one fact a retry-chain case routes, in order.
type retryStep struct {
	// main is a main-watch response to route; nil routes SESSION instead.
	main    *shimv1.WatchAgentResponse
	session *conversationv1.SessionUpdate
}

// routeSteps routes STEPS through H's watcher, in order.
func routeSteps(h *harness, steps []retryStep) {
	for _, step := range steps {
		if step.main != nil {
			h.route(h.main, step.main)
			continue
		}
		h.routeNow(func(w *watcher) { w.routeSessionUpdateLocked(step.session) })
	}
}

// settledAnswer is what one AwaitTurnSettled answered.
type settledAnswer struct {
	how promptstate.TurnClose
	err error
}

// awaitSettled starts a wait on the work TURN was opened for, and answers the
// channel its one answer arrives on.
func awaitSettled(h *harness, turn ids.TurnID) <-chan settledAnswer {
	answered := make(chan settledAnswer, 1)
	go func() {
		how, err := h.w.AwaitTurnSettled(context.Background(), turn)
		answered <- settledAnswer{how, err}
	}()
	return answered
}

// TestAwaitTurnSettledFollowsTheRetryChain covers what the work of turn-1
// ends with, by how the turns of its session end.
func TestAwaitTurnSettledFollowsTheRetryChain(t *testing.T) {
	tests := []struct {
		name  string
		steps []retryStep
		want  promptstate.TurnClose
	}{
		{
			name:  "a turn that completed is its own end",
			steps: []retryStep{{main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-1")}},
			want:  promptstate.CloseCompleted,
		},
		{
			name:  "a failure Zettel does not retry is its own end",
			steps: []retryStep{{main: entryFrameAt(frameFailed("main-1", false), "ptr-2")}},
			want:  promptstate.CloseFailed,
		},
		{
			name: "a retried failure ends with its retry's completion",
			steps: []retryStep{
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-3")},
				{main: entryVendorPrompt("turn-2", "main-1")},
				{main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-4")},
			},
			want: promptstate.CloseCompleted,
		},
		{
			name: "a retried failure ends with its retry's interrupt",
			steps: []retryStep{
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-5")},
				{main: entryVendorPrompt("turn-2", "main-1")},
				{main: entryFrameAt(frameSuccess("main-1", interrupted()), "ptr-6")},
			},
			want: promptstate.CloseKilled,
		},
		{
			name: "a retry that fails retried again is followed to the next retry",
			steps: []retryStep{
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-7")},
				{main: entryVendorPrompt("turn-2", "main-1")},
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-8")},
				{main: entryVendorPrompt("turn-3", "main-1")},
				{main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-9")},
			},
			want: promptstate.CloseCompleted,
		},
		{
			name: "a retry chain abandoned ends with the failure",
			steps: []retryStep{
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-10")},
				{session: retryAbandoned("turn-1")},
			},
			want: promptstate.CloseFailed,
		},
		{
			name: "an abandonment routed before the terminal still ends the chain",
			steps: []retryStep{
				{session: retryAbandoned("turn-1")},
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-11")},
			},
			want: promptstate.CloseFailed,
		},
		{
			name: "an abandonment after the chain moved changes nothing",
			steps: []retryStep{
				{main: entryFrameAt(frameFailed("main-1", true), "ptr-12")},
				{main: entryVendorPrompt("turn-2", "main-1")},
				{main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-13")},
				{session: retryAbandoned("turn-1")},
			},
			want: promptstate.CloseCompleted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, Session{Started: sessionStarted("turn-1")})
			h.w.SetMainAgent(agentID("main-1"))
			h.quiet()

			// Act.
			routeSteps(h, tt.steps)
			how, err := h.w.AwaitTurnSettled(context.Background(), ids.TurnID("turn-1"))

			// Assert.
			if err != nil {
				t.Fatalf("AwaitTurnSettled = %v, want the work's end", err)
			}
			if how != tt.want {
				t.Fatalf("AwaitTurnSettled close = %v, want %v", how, tt.want)
			}
		})
	}
}

// TestAwaitTurnSettledIsReleasedByTheRetry covers a wait standing before the
// chain moves: the promised failure answers nothing, and the retry's end
// releases it.
func TestAwaitTurnSettledIsReleasedByTheRetry(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.route(h.main, entryFrameAt(frameFailed("main-1", true), "ptr-14"))
	answered := awaitSettled(h, "turn-1")

	// Act.
	h.route(h.main, entryVendorPrompt("turn-2", "main-1"))
	h.route(h.main, entryFrameAt(frameSuccess("main-1", completed()), "ptr-15"))

	// Assert.
	got := <-answered
	if got.err != nil || got.how != promptstate.CloseCompleted {
		t.Fatalf("AwaitTurnSettled = (%v, %v), want the retry's CloseCompleted", got.how, got.err)
	}
	if !h.hasRecord("info", "daemon.sessionwatcher.retry_chain_opened") {
		t.Fatal("the promised failure has no retry_chain_opened record")
	}
	if !h.hasRecord("info", "daemon.sessionwatcher.retry_chain_moved") {
		t.Fatal("the retry's end has no retry_chain_moved record")
	}
}

// TestAwaitTurnSettledIsAnsweredAfterARefusedPrompt covers a prompt the vendor
// refuses while a wait stands on a promised failure: the refused prompt moves
// nothing, and what the shim then does with its still-standing retry answers
// the wait.
func TestAwaitTurnSettledIsAnsweredAfterARefusedPrompt(t *testing.T) {
	tests := []struct {
		name  string
		steps []retryStep
		want  promptstate.TurnClose
	}{
		{
			name: "by the retry's end",
			steps: []retryStep{
				{main: entryVendorPrompt("turn-3", "main-1")},
				{main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-refused-1")},
			},
			want: promptstate.CloseCompleted,
		},
		{
			name:  "by the retry's abandonment",
			steps: []retryStep{{session: retryAbandoned("turn-1")}},
			want:  promptstate.CloseFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, Session{Started: sessionStarted("turn-1")})
			h.w.SetMainAgent(agentID("main-1"))
			h.quiet()
			h.route(h.main, entryFrameAt(frameFailed("main-1", true), "ptr-refused-0"))
			answered := awaitSettled(h, "turn-1")
			h.w.OnTurnOpening("ws-1", "turn-2")
			h.w.OnTurnOpenFailed("ws-1", "turn-2")

			// Act.
			routeSteps(h, tt.steps)

			// Assert.
			if got := <-answered; got.err != nil || got.how != tt.want {
				t.Fatalf("AwaitTurnSettled = (%v, %v), want %v", got.how, got.err, tt.want)
			}
		})
	}
}

// TestAwaitTurnSettledAnswersACloseUnderAnOpenChain covers the watcher torn
// down while the chain awaits its retry: the wait answers loudly.
func TestAwaitTurnSettledAnswersACloseUnderAnOpenChain(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.route(h.main, entryFrameAt(frameFailed("main-1", true), "ptr-16"))

	// Act.
	if err := h.w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, err := h.w.AwaitTurnSettled(context.Background(), ids.TurnID("turn-1"))

	// Assert.
	if !errors.Is(err, ErrWatcherClosed) {
		t.Fatalf("AwaitTurnSettled after Close = %v, want ErrWatcherClosed", err)
	}
}

// TestAwaitTurnSettledAnswersItsContextUnderAnOpenChain covers the abandoned
// wait while the chain awaits its retry.
func TestAwaitTurnSettledAnswersItsContextUnderAnOpenChain(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.route(h.main, entryFrameAt(frameFailed("main-1", true), "ptr-17"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	_, err := h.w.AwaitTurnSettled(ctx, ids.TurnID("turn-1"))

	// Assert.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("AwaitTurnSettled with an ended context = %v, want context.Canceled", err)
	}
}

// TestAFoldedPromptDoesNotMoveTheRetryChain covers a prompt that never ran a
// turn of its own: it continues nothing, so the chain still awaits.
func TestAFoldedPromptDoesNotMoveTheRetryChain(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.route(h.main, entryFrameAt(frameFailed("main-1", true), "ptr-18"))

	// Act.
	h.routeNow(func(w *watcher) { w.turnEndedLocked(ids.TurnID("turn-folded"), promptstate.CloseFolded, false) })

	// Assert.
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	if link := h.w.retryChains["turn-1"]; link == nil || link.next != nil || link.abandoned {
		t.Fatalf("turn-1's chain = %+v, want it still awaiting its retry", link)
	}
}

// TestTurnMayRunFollowsTheTurnAndItsRetry covers when a turn runs in the
// session or may, by what the session stated so far.
func TestTurnMayRunFollowsTheTurnAndItsRetry(t *testing.T) {
	failed := retryStep{main: entryFrameAt(frameFailed("main-1", true), "ptr-20")}
	attempting := retryStep{session: retryStated(&conversationv1.SessionVendorErrorRetryAttempting{Attempt: 1})}
	tests := []struct {
		name string
		// turn is the turn in flight at the start, "" for none.
		turn  string
		steps []retryStep
		want  bool
	}{
		{name: "an idle session", want: false},
		{name: "a turn in flight", turn: "turn-1", want: true},
		{name: "a turn that completed", turn: "turn-1", steps: []retryStep{{main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-21")}}, want: false},
		{name: "a failure with no retry promised", turn: "turn-1", steps: []retryStep{{main: entryFrameAt(frameFailed("main-1", false), "ptr-22")}}, want: false},
		{name: "a failure whose retry is still to come", turn: "turn-1", steps: []retryStep{failed}, want: true},
		{name: "a retry being made whose turn has not opened", turn: "turn-1", steps: []retryStep{failed, attempting}, want: true},
		{name: "a retry that completed", turn: "turn-1", steps: []retryStep{failed, attempting,
			{main: entryVendorPrompt("turn-2", "main-1")}, {main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-23")}}, want: false},
		{name: "a retry given up", turn: "turn-1", steps: []retryStep{failed, {session: retryAbandoned("turn-1")}}, want: false},
		{name: "a retry scheduled before this watch began", steps: []retryStep{
			{session: retryStated(&conversationv1.SessionVendorErrorRetryScheduled{Attempt: 1})}}, want: true},
		{name: "a retry owed since before this watch began", steps: []retryStep{
			{session: retryStated(&conversationv1.SessionVendorErrorRetryOwed{Attempt: 1})}}, want: true},
		{name: "a retry being made since before this watch began", steps: []retryStep{attempting}, want: true},
		{name: "a retry being made since before this watch began whose turn completed", steps: []retryStep{attempting,
			{main: entryVendorPrompt("turn-2", "main-1")}, {main: entryFrameAt(frameSuccess("main-1", completed()), "ptr-24")}}, want: false},
		{name: "a retry made since before this watch began and over", steps: []retryStep{attempting,
			{session: retryStated(nil)}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, Session{Started: sessionStarted(tt.turn)})
			h.w.SetMainAgent(agentID("main-1"))
			h.quiet()

			// Act.
			for _, step := range tt.steps {
				if step.main != nil {
					h.route(h.main, step.main)
					continue
				}
				h.routeNow(func(w *watcher) { w.routeSessionUpdateLocked(step.session) })
			}

			// Assert.
			if got := h.w.TurnMayRun(); got != tt.want {
				t.Fatalf("TurnMayRun = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTurnMayRunBeforeTheSessionFactsAreIn(t *testing.T) {
	// Arrange.
	h := newHarnessAttachingPurely(t)

	// Act / Assert.
	if !h.w.TurnMayRun() {
		t.Fatal("TurnMayRun on a pure attach with no facts = false, want true")
	}
}

func TestTurnMayRunCountsOnlyTheTurnOfTheShimsStatement(t *testing.T) {
	tests := []struct {
		name string
		live *conversationv1.SessionLive
		want bool
	}{
		{name: "a turn this watcher does not hold", live: liveOverTurn("turn-9"), want: true},
		{name: "live detached work alone", live: liveOverWork("w-1"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := freeHarness(t)

			// Act.
			h.w.OnStandDownRefusedLive(tt.live)

			// Assert.
			if got := h.w.TurnMayRun(); got != tt.want {
				t.Fatalf("TurnMayRun = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestARetryChainIsForgottenWithItsTurn covers the chain memory's bound: a
// promised failure's link leaves with its turn's remembered close.
func TestARetryChainIsForgottenWithItsTurn(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.route(h.main, entryFrameAt(frameFailed("main-1", true), "ptr-19"))

	// Act.
	h.routeNow(func(w *watcher) {
		for i := 0; i < closedTurnMemory; i++ {
			w.turnEndedLocked(ids.TurnID("later-"+string(rune('a'+i))), promptstate.CloseCompleted, false)
		}
	})

	// Assert.
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	if _, kept := h.w.retryChains["turn-1"]; kept {
		t.Fatal("turn-1's chain outlived its remembered close")
	}
}
