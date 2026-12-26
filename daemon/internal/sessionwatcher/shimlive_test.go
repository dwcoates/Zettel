package sessionwatcher

import (
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// The shim's statement of live work (shimlive.go): a live refusal of a
// stand-down holds the workspace busy until the shim itself states a change.
// These pin each rule, and the 2026-12-01 regression (cee-triage-skill): a
// refusal over a turn this watcher had closed was read free at every later
// edge, and the bounce spun.

// disagreementMessage is the ERROR the two ledgers' split is recorded with.
const disagreementMessage = "the shim and this daemon disagree about the turn in flight; the shim's statement holds"

// liveOverTurn is a refusal naming TURN in flight, and nothing else.
func liveOverTurn(turn string) *conversationv1.SessionLive {
	return &conversationv1.SessionLive{TurnInFlight: &conversationv1.TurnId{Value: turn}, VendorActivity: activityIdle()}
}

// liveOverWork is a refusal naming no turn and live detached work.
func liveOverWork(handles ...string) *conversationv1.SessionLive {
	live := &conversationv1.SessionLive{VendorActivity: activityIdle()}
	for _, handle := range handles {
		live.LiveWork = append(live.LiveWork, workID(handle))
	}
	return live
}

// reannouncedOver is the shim's re-announcement with its vendor idle, naming
// TURN in flight ("" for none) and no live work.
func reannouncedOver(turn string) *conversationv1.SessionStarted {
	started := activityStarted(activityIdle())
	if turn != "" {
		started.TurnInFlight = &conversationv1.TurnId{Value: turn}
	}
	return started
}

// disagreements counts the ERROR records of the two ledgers' split.
func (h *harness) disagreements() int {
	return len(dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: "error", Message: disagreementMessage}))
}

// freeHarness is a watcher whose own reading is free: facts in, nothing in
// flight, the vendor idle, every freeness edge so far drained.
func freeHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, Session{Started: activityStarted(activityIdle())})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.drainFrees()
	return h
}

func TestALiveRefusalHoldsAWatcherThatReadsFreeBusy(t *testing.T) {
	tests := []struct {
		name string
		live *conversationv1.SessionLive
		// wantTurn is the turn the statement names, "" for none.
		wantTurn string
	}{
		{name: "a refusal naming a turn", live: liveOverTurn("turn-9"), wantTurn: "turn-9"},
		{name: "a refusal naming live work alone", live: liveOverWork("w-1")},
		{name: "a refusal naming only a busy vendor", live: &conversationv1.SessionLive{VendorActivity: activityBusy()}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := freeHarness(t)

			// Act
			h.w.OnStandDownRefusedLive(tc.live, h.clock.Now())

			// Assert
			if h.w.Free() {
				t.Fatal("Free() = true while the shim's refusal stands")
			}
			stated, ok := h.w.ShimLive()
			if !ok || ids.Optional(stated.Turn) != tc.wantTurn {
				t.Fatalf("ShimLive = (%+v, %v), want the statement naming %q", stated, ok, tc.wantTurn)
			}
			h.noFree(t)
		})
	}
}

// A KEEP-ALIVE IS ANSWERED IN ABOUT A SECOND, and the refusal it caused is
// handed over only once the prelaunched replacement is retired, so the shim's
// idle can arrive first. Held after it, the refusal would wait for an idle the
// shim does not state twice.
func TestARefusalOverABusyVendorThatHasGoneIdleSince(t *testing.T) {
	busy := &conversationv1.SessionLive{VendorActivity: activityBusy()}
	tests := []struct {
		name string
		live *conversationv1.SessionLive
		// pushed is what the shim's stream stated after it was asked.
		pushed []*conversationv1.SessionVendorActivity
		// askedAfter asks the shim only once the stream stated all of it.
		askedAfter bool
		wantHeld   bool
	}{
		{name: "busy then idle since the ask holds nothing", live: busy,
			pushed: []*conversationv1.SessionVendorActivity{activityBusy(), activityIdle()}},
		{name: "no statement since the ask holds", live: busy, wantHeld: true},
		{name: "still busy holds", live: busy,
			pushed: []*conversationv1.SessionVendorActivity{activityBusy()}, wantHeld: true},
		{name: "an idle from before the ask holds", live: busy, askedAfter: true,
			pushed: []*conversationv1.SessionVendorActivity{activityBusy(), activityIdle()}, wantHeld: true},
		{name: "a refusal naming a turn as well holds", wantHeld: true,
			live:   &conversationv1.SessionLive{TurnInFlight: &conversationv1.TurnId{Value: "turn-9"}, VendorActivity: activityBusy()},
			pushed: []*conversationv1.SessionVendorActivity{activityBusy(), activityIdle()}},
		{name: "a refusal naming live work as well holds", wantHeld: true,
			live:   &conversationv1.SessionLive{LiveWork: []*conversationv1.DetachedWorkId{workID("w-1")}, VendorActivity: activityBusy()},
			pushed: []*conversationv1.SessionVendorActivity{activityBusy(), activityIdle()}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := freeHarness(t)
			asked := h.clock.Now()
			for _, activity := range tc.pushed {
				h.pushActivity(t, activity)
			}
			if tc.askedAfter {
				asked = h.clock.Now().Add(time.Millisecond)
			}

			// Act
			h.w.OnStandDownRefusedLive(tc.live, asked)

			// Assert
			if _, held := h.w.ShimLive(); held != tc.wantHeld || h.w.Free() == tc.wantHeld {
				t.Fatalf("statement standing = %v, Free() = %v; want standing %v", held, h.w.Free(), tc.wantHeld)
			}
		})
	}
}

func TestARefusalTheVendorsIdleOvertookIsRecorded(t *testing.T) {
	// Arrange
	h := freeHarness(t)
	asked := h.clock.Now()
	h.pushActivity(t, activityBusy())
	h.pushActivity(t, activityIdle())

	// Act
	h.w.OnStandDownRefusedLive(&conversationv1.SessionLive{VendorActivity: activityBusy()}, asked)

	// Assert
	r := h.recordContext(t, "info", "daemon.sessionwatcher.shim_live")
	if r["shim_vendor_busy"] != true || r["asked"] == nil || r["vendor_idled_at"] == nil {
		t.Fatalf("context = %+v, want the refusal beside both instants", r)
	}
}

func TestALiveRefusalIsRecordedAtInfoWithBothReadings(t *testing.T) {
	// Arrange
	h := freeHarness(t)

	// Act
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())

	// Assert
	r := h.recordContext(t, "info", "daemon.sessionwatcher.shim_live")
	if r["shim_turn_in_flight"] != "turn-9" || r["turn_in_flight"] != "" || r["vendor_busy"] != false {
		t.Fatalf("context = %+v, want the shim's turn beside the watcher's empty reading", r)
	}
}

func TestTheNamedTurnsEndClearsTheStatementAndIsAFreenessEdge(t *testing.T) {
	tests := []struct {
		name string
		// closeFirst ends turn-1 on the watcher before the refusal names it:
		// the 2026-12-01 shape, the shim's terminal arriving after.
		closeFirst bool
	}{
		{name: "a turn the watcher still holds"},
		{name: "a turn the watcher already closed", closeFirst: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, Session{Started: sessionStarted("turn-1")})
			h.w.SetMainAgent(agentID("main-1"))
			h.quiet()
			if tc.closeFirst {
				h.route(h.main, stampedFrameAt(frameSuccess("main-1", completed()), "ptr-end-1", "turn-1"))
			}
			h.w.OnStandDownRefusedLive(liveOverTurn("turn-1"), h.clock.Now())
			h.drainFrees()

			// Act
			h.route(h.main, stampedFrameAt(frameSuccess("main-1", completed()), "ptr-end-2", "turn-1"))

			// Assert
			if _, ok := h.w.ShimLive(); ok || !h.w.Free() {
				t.Fatalf("statement standing = %v, Free() = %v; want it cleared and the workspace free", ok, h.w.Free())
			}
			h.freeToldNow(t)
		})
	}
}

func TestAnotherTurnsEndKeepsTheStatement(t *testing.T) {
	// Arrange
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())

	// Act
	h.route(h.main, stampedFrameAt(frameSuccess("main-1", completed()), "ptr-end-1", "turn-1"))

	// Assert
	if _, ok := h.w.ShimLive(); !ok || h.w.Free() {
		t.Fatalf("statement standing = %v, Free() = %v; want it kept over turn-1's end", ok, h.w.Free())
	}
}

func TestAReannouncementAfterARefusal(t *testing.T) {
	tests := []struct {
		name     string
		turn     string
		wantHeld bool
	}{
		{name: "naming the same turn keeps the statement", turn: "turn-9", wantHeld: true},
		{name: "with nothing in flight and an idle vendor clears it", turn: "", wantHeld: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := freeHarness(t)
			h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())

			// Act
			h.reannounce(t, reannouncedOver(tc.turn))

			// Assert
			if _, held := h.w.ShimLive(); held != tc.wantHeld || h.w.Free() == tc.wantHeld {
				t.Fatalf("statement standing = %v, Free() = %v; want standing %v", held, h.w.Free(), tc.wantHeld)
			}
		})
	}
}

func TestAReannouncementClearingTheStatementIsAFreenessEdge(t *testing.T) {
	// Arrange
	h := freeHarness(t)
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())

	// Act
	h.reannounce(t, reannouncedOver(""))

	// Assert
	h.freeToldNow(t)
}

func TestARefusalOverLiveWorkAloneClearsWhenTheShimStatesItIdle(t *testing.T) {
	tests := []struct {
		name     string
		vendor   *conversationv1.SessionVendorActivity
		wantHeld bool
	}{
		{name: "an empty level with the vendor idle clears it", vendor: activityIdle(), wantHeld: false},
		{name: "an empty level with the vendor busy keeps it", vendor: activityBusy(), wantHeld: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := freeHarness(t)
			h.pushLevel(t, "w-1")
			h.w.OnStandDownRefusedLive(liveOverWork("w-1"), h.clock.Now())
			h.pushActivity(t, tc.vendor)

			// Act
			h.pushLevel(t)

			// Assert
			if _, held := h.w.ShimLive(); held != tc.wantHeld {
				t.Fatalf("statement standing = %v, want %v", held, tc.wantHeld)
			}
		})
	}
}

func TestARefusalOverLiveWorkAloneClearingIsAFreenessEdge(t *testing.T) {
	// Arrange
	h := freeHarness(t)
	h.pushLevel(t, "w-1")
	h.w.OnStandDownRefusedLive(liveOverWork("w-1"), h.clock.Now())
	h.drainFrees()

	// Act
	h.pushLevel(t)

	// Assert
	h.freeToldNow(t)
}

func TestAWatchersCloseDropsTheStatement(t *testing.T) {
	// Arrange
	h := freeHarness(t)
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())

	// Act
	if err := h.w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Assert
	if _, held := h.w.ShimLive(); held {
		t.Fatal("a closed watcher still holds the shim's statement")
	}
}

func TestTheDisagreementIsRecordedOncePerTurn(t *testing.T) {
	// Arrange
	h := freeHarness(t)

	// Act: the 2026-12-01 loop's refusals, then one naming another turn.
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-9"), h.clock.Now())
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-10"), h.clock.Now())

	// Assert
	if got := h.disagreements(); got != 2 {
		t.Fatalf("disagreement records = %d, want one per turn (2)", got)
	}
	r := h.recordContext(t, "error", "daemon.sessionwatcher.shim_live_disagreement")
	if r["invariant_violation"] == nil || r["shim_turn_in_flight"] != "turn-9" || r["turn_in_flight"] != "" {
		t.Fatalf("context = %+v, want both readings named", r)
	}
}

func TestARefusalAgreeingWithTheWatchersTurnIsNoDisagreement(t *testing.T) {
	// Arrange
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.quiet()

	// Act
	h.w.OnStandDownRefusedLive(liveOverTurn("turn-1"), h.clock.Now())

	// Assert
	if got := h.disagreements(); got != 0 {
		t.Fatalf("disagreement records = %d, want none", got)
	}
}

// THE SAME DISAGREEMENT ON THE SECOND CHANNEL: the shim re-announced the
// turn it refused over after each refusal, and the watcher, already holding
// facts, ignored it.
func TestAReannouncedTurnTheWatcherDoesNotHoldHoldsItBusy(t *testing.T) {
	tests := []struct {
		name   string
		assert func(t *testing.T, h *harness)
	}{
		{name: "it is not free", assert: func(t *testing.T, h *harness) {
			if h.w.Free() {
				t.Fatal("Free() = true over a re-announced turn the watcher does not hold")
			}
		}},
		{name: "no freeness edge is raised", assert: func(t *testing.T, h *harness) { h.noFree(t) }},
		{name: "the disagreement is recorded once", assert: func(t *testing.T, h *harness) {
			if got := h.disagreements(); got != 1 {
				t.Fatalf("disagreement records = %d, want 1", got)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := freeHarness(t)

			// Act
			h.reannounce(t, reannouncedOver("turn-9"))
			h.reannounce(t, reannouncedOver("turn-9"))

			// Assert
			tc.assert(t, h)
		})
	}
}

// A REFUSAL HANDED OVER LATE is judged against the watcher as it stood at the
// ask, never against what the shim stated since (2026-12-23, webapp-suite: a
// refusal naming no turn, handed over 10s after the shim adopted one, was
// recorded as the two disagreeing).
func TestARefusalOlderThanTheTurnInFlightIsNoDisagreement(t *testing.T) {
	// Arrange
	h := freeHarness(t)
	h.w.StandDownAsked()
	h.route(h.main, entryVendorPrompt("turn-v", "main-1"))

	// Act
	h.w.OnStandDownRefusedLive(liveOverWork("w-1"))

	// Assert
	if got := h.disagreements(); got != 0 {
		t.Fatalf("disagreement records = %d, want none over a turn adopted after the ask", got)
	}
	if _, held := h.w.ShimLive(); !held {
		t.Fatal("the refusal's live work is not held")
	}
	if r := h.recordContext(t, "debug", "daemon.sessionwatcher.shim_live_overtaken"); r["turn_in_flight"] != "turn-v" || r["turn_at_ask"] != "" {
		t.Fatalf("context = %+v, want the turn beside the ask's empty reading", r)
	}
}

func TestARefusalNamingNoTurnOverOneHeldAtTheAskIsADisagreement(t *testing.T) {
	// Arrange
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	h.quiet()
	h.w.StandDownAsked()

	// Act
	h.w.OnStandDownRefusedLive(liveOverWork("w-1"))

	// Assert
	if got := h.disagreements(); got != 1 {
		t.Fatalf("disagreement records = %d, want the split recorded", got)
	}
}

// A REFUSAL WHOSE WORK ENDED BEFORE IT WAS HANDED OVER holds nothing: the
// statement that would have cleared it already came, so it would hold the
// workspace busy for good.
func TestARefusalOutlivedSinceTheAskHoldsNothing(t *testing.T) {
	tests := []struct {
		name string
		// before is what the shim states ahead of the ask, since after it.
		before, since func(t *testing.T, h *harness)
		live          *conversationv1.SessionLive
		wantHeld      bool
	}{
		{name: "the turn it names ended since", live: liveOverTurn("turn-v"), wantHeld: false,
			before: func(t *testing.T, h *harness) { h.route(h.main, entryVendorPrompt("turn-v", "main-1")) },
			since: func(t *testing.T, h *harness) {
				h.route(h.main, stampedFrameAt(frameSuccess("main-1", completed()), "ptr-end", "turn-v"))
			}},
		{name: "the live work it names ended since", live: liveOverWork("w-1"), wantHeld: false,
			before: func(t *testing.T, h *harness) { h.pushLevel(t, "w-1") },
			since:  func(t *testing.T, h *harness) { h.pushLevel(t) }},
		{name: "live work still stands", live: liveOverWork("w-1", "w-2"), wantHeld: true,
			before: func(t *testing.T, h *harness) { h.pushLevel(t, "w-1", "w-2") },
			since:  func(t *testing.T, h *harness) { h.pushLevel(t, "w-1") }},
		{name: "the shim stated nothing since", live: liveOverWork("w-1"), wantHeld: true,
			before: func(*testing.T, *harness) {},
			since:  func(*testing.T, *harness) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := freeHarness(t)
			tc.before(t, h)
			h.w.StandDownAsked()
			tc.since(t, h)

			// Act
			h.w.OnStandDownRefusedLive(tc.live)

			// Assert
			if _, held := h.w.ShimLive(); held != tc.wantHeld || h.w.Free() == tc.wantHeld {
				t.Fatalf("statement standing = %v, Free() = %v; want standing %v", held, h.w.Free(), tc.wantHeld)
			}
			if got := h.disagreements(); got != 0 {
				t.Fatalf("disagreement records = %d, want none", got)
			}
		})
	}
}

func TestAnOutlivedRefusalIsRecordedAtInfo(t *testing.T) {
	// Arrange
	h := freeHarness(t)
	h.pushLevel(t, "w-1")
	h.w.StandDownAsked()
	h.pushLevel(t)

	// Act
	h.w.OnStandDownRefusedLive(liveOverWork("w-1"))

	// Assert
	if r := h.recordContext(t, "info", "daemon.sessionwatcher.shim_live_outlived"); r["shim_live_work"] != 1 || r["shim_source"] != shimLiveRefusal {
		t.Fatalf("context = %+v, want the refusal it dropped", r)
	}
}

func TestARefusalAnswersOneAsk(t *testing.T) {
	// Arrange: turn-v stood up after the first ask, whose refusal is in.
	h := freeHarness(t)
	h.w.StandDownAsked()
	h.route(h.main, entryVendorPrompt("turn-v", "main-1"))
	h.w.OnStandDownRefusedLive(liveOverWork("w-1"))
	h.w.StandDownAsked()

	// Act
	h.w.OnStandDownRefusedLive(liveOverWork("w-1"))

	// Assert
	if got := h.disagreements(); got != 1 {
		t.Fatalf("disagreement records = %d, want one: the watcher held turn-v at the second ask", got)
	}
}
