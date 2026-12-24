package sessionwatcher

import (
	"strconv"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionwatcher/watchtest"
	"zettel/daemon/internal/wsm"
)

// ---- a book that answers as shim.v1 says ----

// bookLine is one entry of a watchBook: where it was first written, and the
// write that last touched it.
type bookLine struct {
	at    *conversationv1.HistoryEntryAt
	first int
	write int
}

// watchBook is one agent's history as the shim's record keeps it: an entry
// keeps its place when it is updated, and every write takes the next number. It
// answers an open as WatchAgentRequest and WatchAgentResponse state, so a test
// asks what a daemon is brought, never what it was assumed to be brought.
type watchBook struct {
	lines  []*bookLine
	writes int
}

// put writes AT, or updates the entry already at its pointer.
func (b *watchBook) put(at *conversationv1.HistoryEntryAt) *watchBook {
	b.writes++
	for _, line := range b.lines {
		if line.at.GetAt().GetValue() == at.GetAt().GetValue() {
			line.at, line.write = at, b.writes
			return b
		}
	}
	b.lines = append(b.lines, &bookLine{at: at, first: b.writes, write: b.writes})
	return b
}

// mark is the mark of everything written so far.
func (b *watchBook) mark() string { return "mark-" + strconv.Itoa(b.writes) }

// answer is every frame an open by REQ is sent before anything new is written.
func (b *watchBook) answer(t *testing.T, req *shimv1.WatchAgentRequest) []*shimv1.WatchAgentResponse {
	t.Helper()
	known, through := b.writes, b.mark()
	if ptr := req.GetKnownThrough().GetValue(); ptr != "" {
		for _, line := range b.lines {
			if line.at.GetAt().GetValue() == ptr {
				known = line.first
			}
		}
	}
	since := b.writes
	if stated := req.GetUpdatedSince().GetValue(); stated != "" {
		at, err := strconv.Atoi(stated[len("mark-"):])
		if err != nil {
			t.Fatalf("the open stated the mark %q, which this book never minted", stated)
		}
		since, through = at, stated
	}
	var page []*conversationv1.HistoryEntryAt
	var frames []*shimv1.WatchAgentResponse
	for _, line := range b.lines {
		switch {
		case line.first > known:
			page = append([]*conversationv1.HistoryEntryAt{line.at}, page...)
		case line.write > since:
			frames = append(frames, restatedFrame(line.at))
		}
	}
	if len(frames) > 0 {
		marked(frames[len(frames)-1], b.mark())
	}
	return append([]*shimv1.WatchAgentResponse{marked(pageFrame(page...), through)}, frames...)
}

// drewSettled reports whether the feed was handed the finished form of the call
// ACTIVITY names, live or on a page.
func drewSettled(events []event, activity string) bool {
	for _, e := range events {
		if e.name() != "feed.OnHistoryPage" {
			continue
		}
		for _, at := range e.page.GetEntries() {
			act := at.GetEntry().GetAgentFrame().GetUpdate().GetActivity()
			if act.GetActivityId().GetValue() == activity && act.GetBash().GetSuccess() != nil {
				return true
			}
		}
	}
	return false
}

// TestACallThatFinishedWhileTheShimWasReplacedIsDrawnFinished is the loss the
// write mark exists for. The same daemon watches on, a deploy replaces the shim
// under the session, and a call already drawn returns in between. Its entry is
// AT the pointer the daemon holds, so no catch-up page carries it, and it was
// written before the new tail stood.
func TestACallThatFinishedWhileTheShimWasReplacedIsDrawnFinished(t *testing.T) {
	// Arrange: the call is drawn running, and the shim lets the session go.
	h := newHarness(t, Session{Started: sessionStarted("turn-1")})
	book := &watchBook{}
	h.main.Send(t, marked(pageFrame(), book.mark()))
	book.put(stamped(frameEntryAt("ptr-1", frameUpdate("main-1", activityUpdate(bashActivity("call-1")))), "turn-1"))
	h.main.Send(t, marked(entryOf(book.lines[0].at), book.mark()))
	h.rec.until(t, "footer.OnActivity")
	h.client.StandDown()
	h.w.LetGo()
	h.main.AwaitDrained(t)
	h.rec.drain()

	// Act: it returns while nothing watches, and the next shim takes over.
	book.put(stamped(frameEntryAt("ptr-1", frameUpdate("main-1", activityUpdate(finishedBashActivity("call-1")))), "turn-1"))
	next := watchtest.NewClient()
	if err := h.w.TakeUp(next); err != nil {
		t.Fatalf("TakeUp() = %v, want nil", err)
	}
	open := next.NextAgentOpenFor(t, "")
	for _, frame := range book.answer(t, open.Req) {
		open.Stream.Send(t, frame)
	}
	got := h.sentinel(open.Stream)

	// Assert.
	if !drewSettled(got, "call-1") {
		t.Fatalf("the watch opened with %v and the feed was handed %v; want the finished call drawn", open.Req, names(got))
	}
}

// entryOf serves one entry live.
func entryOf(at *conversationv1.HistoryEntryAt) *shimv1.WatchAgentResponse {
	return &shimv1.WatchAgentResponse{Frame: &shimv1.WatchAgentResponse_Entry{Entry: at}}
}

// ---- what a restated entry is to each view ----

// restatedHarness is a watcher with TURN in flight ("" for none), its main watch
// opened and quiet.
func restatedHarness(t *testing.T, turn string) *harness {
	t.Helper()
	h := newHarness(t, Session{Started: sessionStarted(turn)})
	h.w.SetMainAgent(agentID("main-1"))
	h.quiet()
	return h
}

func TestARestatedEntryNeverMovesTheWatchesPointer(t *testing.T) {
	// Arrange.
	h := restatedHarness(t, "turn-1")
	h.route(h.main, entryFrameAt(frameUpdate("main-1", activityUpdate(bashActivity("call-2"))), "ptr-2"))
	before := h.w.Pointers().Main.Pointer.GetValue()

	// Act: the frame is the last of its replay, so it states a mark.
	h.main.Send(t, marked(restatedFrame(frameEntryAt("ptr-1", frameUpdate("main-1", activityUpdate(finishedBashActivity("call-1"))))), "mark-9"))
	h.client.StandDown()
	h.w.LetGo()
	h.main.AwaitDrained(t)

	// Assert.
	held := h.w.Pointers().Main
	if held.Pointer.GetValue() != before || held.Mark.GetValue() != "mark-9" {
		t.Fatalf("held = (%q, %q), want the pointer kept at %q and the frame's mark taken", held.Pointer.GetValue(), held.Mark.GetValue(), before)
	}
}

// TestARestatedCallReachesTheViewsOfItsOwnTurnAlone covers the one fact that
// decides whether a restated unit of work is anything a view is drawing now.
func TestARestatedCallReachesTheViewsOfItsOwnTurnAlone(t *testing.T) {
	tests := []struct {
		name   string
		open   string
		stamp  string
		wantUp bool
	}{
		{name: "its turn is the one in flight", open: "turn-1", stamp: "turn-1", wantUp: true},
		{name: "its turn ended and a later one runs", open: "turn-2", stamp: "turn-1"},
		{name: "its turn ended and none runs", stamp: "turn-1"},
		{name: "no producer named its turn", open: "turn-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := restatedHarness(t, tt.open)
			at := frameEntryAt("ptr-1", frameUpdate("main-1", activityUpdate(finishedBashActivity("call-1"))))
			if tt.stamp != "" {
				at = stamped(at, tt.stamp)
			}

			// Act.
			got := h.route(h.main, restatedFrame(at))

			// Assert: the feed draws it either way.
			if !drewSettled(got, "call-1") {
				t.Fatalf("the feed was handed %v, want the finished call", names(got))
			}
			for _, view := range []string{"footer.OnActivity", "sidebar.OnActivity", "topbar.OnActivity"} {
				if _, told := find(got, view); told != tt.wantUp {
					t.Fatalf("%s told = %v, want %v (routed to %v)", view, told, tt.wantUp, names(got))
				}
			}
		})
	}
}

// TestARestatedTerminalEndsOnlyTheTurnItNames is the rule a missed terminal must
// never break: it is a page's terminal, never the live one that unstamped is
// charged to the turn in flight.
func TestARestatedTerminalEndsOnlyTheTurnItNames(t *testing.T) {
	tests := []struct {
		name      string
		stamp     string
		wantEnded bool
	}{
		{name: "it names the turn in flight", stamp: "turn-2", wantEnded: true},
		{name: "it names an earlier turn", stamp: "turn-1"},
		{name: "it names no turn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := restatedHarness(t, "turn-2")
			at := frameEntryAt("ptr-1", frameSuccess("main-1", completed()))
			if tt.stamp != "" {
				at = stamped(at, tt.stamp)
			}

			// Act.
			got := h.route(h.main, restatedFrame(at))

			// Assert.
			page, drawn := find(got, "feed.OnHistoryPage")
			if !drawn || page.detail != "1" {
				t.Fatalf("the feed was handed %v, want the terminal as a page of one entry", names(got))
			}
			if _, live := find(got, "feed.OnAgentTerminal"); live {
				t.Fatalf("the feed was handed the terminal as a live one: %v", names(got))
			}
			if _, ended := find(got, "lifecycle.OnTurnEnded"); ended != tt.wantEnded {
				t.Fatalf("turn ended = %v, want %v (routed to %v)", ended, tt.wantEnded, names(got))
			}
			if inFlight := h.w.TurnInFlight() != nil; inFlight == tt.wantEnded {
				t.Fatalf("turn in flight = %v, want %v", inFlight, !tt.wantEnded)
			}
		})
	}
}

// TestARestatedCutEndsOnlyWhatAWatcherKnowsItMissed covers both watchers a
// restated cut reaches. The summary dropped at a clear is the costly mistake.
func TestARestatedCutEndsOnlyWhatAWatcherKnowsItMissed(t *testing.T) {
	tests := []struct {
		name         string
		opening      Opening
		servedBefore bool
		wantEdge     bool
		wantRestated bool
	}{
		{name: "never served by a watcher that saw everything", opening: WorkspaceOpened(), wantEdge: true},
		{name: "already served by this watcher", opening: WorkspaceOpened(), servedBefore: true, wantRestated: true},
		{
			name:         "unseen by a watcher that resumed from another's pointer",
			opening:      ResumeFrom(Pointers{Main: Held{Pointer: &conversationv1.HistoryPointer{Value: "ptr-9"}}}),
			wantRestated: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, Session{Started: sessionStarted(""), Opening: tt.opening})
			h.quiet()
			if tt.servedBefore {
				h.route(h.main, liveCutAt("ptr-cut", compactedCut()))
			}

			// Act.
			got := h.route(h.main, restatedFrame(cutEntryAt("ptr-cut", compactedCut())))

			// Assert.
			if page, drawn := find(got, "feed.OnHistoryPage"); !drawn || page.detail != "1" {
				t.Fatalf("the feed was handed %v, want the cut as a page of one entry", names(got))
			}
			if _, edge := find(got, "footer.OnContextCut"); edge != tt.wantEdge {
				t.Fatalf("the footer took it as an edge = %v, want %v (%v)", edge, tt.wantEdge, names(got))
			}
			if _, restated := find(got, "footer.OnContextCutRestated"); restated != tt.wantRestated {
				t.Fatalf("the footer took its identity alone = %v, want %v (%v)", restated, tt.wantRestated, names(got))
			}
		})
	}
}

func TestARestatedPromptIsDrawnAndOpensNoTurn(t *testing.T) {
	// Arrange: a turn the vendor started on its own, whose live prompt would
	// open it here.
	h := restatedHarness(t, "")
	at := promptEntry("ptr-1", "turn-v", "main-1")
	at.GetEntry().GetUserPrompt().Origin = conversationv1.PromptOrigin_PROMPT_ORIGIN_VENDOR_STARTED

	// Act.
	got := h.route(h.main, restatedFrame(at))

	// Assert.
	if _, drawn := find(got, "feed.OnPrompt"); !drawn {
		t.Fatalf("routed to %v, want the prompt drawn", names(got))
	}
	if turn := h.w.TurnInFlight(); turn != nil {
		t.Fatalf("turn in flight = %v, want none: the turn may be long over", *turn)
	}
}

func TestARestatedFoldedPromptEndsItsJoiningTurn(t *testing.T) {
	// Arrange.
	h, _ := joiningHarness(t)
	at := promptEntry("ptr-turn-2", "turn-2", "main-1")
	at.GetEntry().GetUserPrompt().FoldedInto = &conversationv1.TurnId{Value: "turn-1"}

	// Act.
	got := h.route(h.main, restatedFrame(at))

	// Assert.
	ended := requireEvent(t, got, "lifecycle.OnTurnEnded")
	if ended.turn == nil || *ended.turn != ids.TurnID("turn-2") || ended.close != wsm.CloseFolded {
		t.Fatalf("turn ended = (%v, %v), want turn-2 folded", ended.turn, ended.close)
	}
}

func TestARestatedPeerMessageIsDrawn(t *testing.T) {
	// Arrange.
	h := restatedHarness(t, "")

	// Act.
	got := h.route(h.main, restatedFrame(peerEntryAt("ptr-1", "peer-1", "main-1")))

	// Assert.
	if _, drawn := find(got, "feed.OnPeerMessage"); !drawn {
		t.Fatalf("routed to %v, want the peer message drawn", names(got))
	}
}

// TestARestatedAskReachesItsWaitersOnceSettled covers the ask answered while no
// watch stood, which nothing else would take down, and the one still open,
// which must not notify the user again.
func TestARestatedAskReachesItsWaitersOnceSettled(t *testing.T) {
	tests := []struct {
		name     string
		update   *conversationv1.AgentUpdate
		view     string
		wantTold bool
	}{
		{name: "an answered question", update: questionSettledUpdate("q-1"), view: "footer.OnQuestion", wantTold: true},
		{name: "a decided permission", update: permissionSettledUpdate("p-1", allowedOnce()), view: "footer.OnPermission", wantTold: true},
		{name: "a question still open", update: questionUpdate("q-1", "Which", "Which one?"), view: "footer.OnQuestion"},
		{name: "a permission still open", update: permissionUpdate("p-1", "call-1", "Run it?", "Bash"), view: "footer.OnPermission"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := restatedHarness(t, "turn-1")

			// Act.
			got := h.route(h.main, restatedFrame(stamped(frameEntryAt("ptr-1", frameUpdate("main-1", tt.update)), "turn-1")))

			// Assert.
			if _, told := find(got, tt.view); told != tt.wantTold {
				t.Fatalf("%s told = %v, want %v (routed to %v)", tt.view, told, tt.wantTold, names(got))
			}
			if note, notified := find(got, "lifecycle.OnNotification"); notified {
				t.Fatalf("the user was notified of a restated ask: %+v", note.note)
			}
			if _, drawn := find(got, "feed.OnHistoryPage"); drawn == tt.wantTold {
				t.Fatalf("drawn as a page = %v, want an open ask drawn and a settled one routed (%v)", drawn, names(got))
			}
		})
	}
}

// TestARestatedDetachedRunSettlesWhateverItsTurn covers work addressed by its
// handle: it outlives its turn, so its end is judged by the handle alone.
func TestARestatedDetachedRunSettlesWhateverItsTurn(t *testing.T) {
	// Arrange.
	h := detachedSubagentHarness(t)

	// Act: its turn ended long ago.
	got := h.route(h.main, restatedFrame(stamped(frameEntryAt("ptr-spawn", frameUpdate("main-1", activityUpdate(settledSubagentActivity("spawn-1", false)))), "turn-0")))

	// Assert.
	if _, told := find(got, "footer.OnSubagent"); !told {
		t.Fatalf("routed to %v, want the footer told the run settled", names(got))
	}
	if live := h.w.LiveWork(); len(live.Agents) != 0 {
		t.Fatalf("live agents = %v, want the settled run retired", live.Agents)
	}
}

func TestARestatedMonitorsEndRetiresIt(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("", createdWork("mon-1", monitorWork()))})
	h.quiet()

	// Act.
	h.route(h.main, restatedFrame(frameEntryAt("ptr-mon", frameUpdate("main-1", activityUpdate(monitorActivity("mon-1", true))))))

	// Assert.
	if live := h.w.LiveWork(); len(live.Monitors) != 0 {
		t.Fatalf("live monitors = %v, want the ended one retired", live.Monitors)
	}
}

func TestARestatedRunningSpawnOpensItsChildsWatch(t *testing.T) {
	// Arrange.
	h := restatedHarness(t, "turn-1")

	// Act.
	h.route(h.main, restatedFrame(stamped(frameEntryAt("ptr-1", frameUpdate("main-1", activityUpdate(subagentActivity("spawn-1", "sub-1")))), "turn-1")))

	// Assert.
	if open := h.client.NextAgentOpen(t); open.Req.GetTarget().GetValue() != "sub-1" {
		t.Fatalf("opened %q, want the spawned agent's watch", open.Req.GetTarget().GetValue())
	}
}

func TestARestatedEntryWithNoArmIsRecorded(t *testing.T) {
	// Arrange.
	h := restatedHarness(t, "")

	// Act.
	h.route(h.main, restatedFrame(&conversationv1.HistoryEntryAt{
		At: &conversationv1.HistoryPointer{Value: "ptr-1"}, Entry: &conversationv1.HistoryEntry{},
	}))

	// Assert.
	if got := h.recordContext(t, "warn", "daemon.sessionwatcher.entry_unrouted")["pointer"]; got != "ptr-1" {
		t.Fatalf("the record names %v, want ptr-1", got)
	}
}
