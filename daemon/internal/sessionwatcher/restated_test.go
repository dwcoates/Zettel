package sessionwatcher

import (
	"slices"
	"strconv"
	"testing"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionwatcher/watchtest"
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
// ACTIVITY names, restated or on a page.
func drewSettled(events []event, activity string) bool {
	settled := func(at *conversationv1.HistoryEntryAt) bool {
		act := at.GetEntry().GetAgentFrame().GetUpdate().GetActivity()
		return act.GetActivityId().GetValue() == activity && act.GetBash().GetSuccess() != nil
	}
	return slices.ContainsFunc(events, func(e event) bool {
		return settled(e.entry) || slices.ContainsFunc(e.page.GetEntries(), settled)
	})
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
	h.letGo()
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
	h.letGo()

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
			for _, view := range []string{"footer.OnActivityRestated", "sidebar.OnActivityRestated", "topbar.OnActivity"} {
				if _, told := find(got, view); told != tt.wantUp {
					t.Fatalf("%s told = %v, want %v (routed to %v)", view, told, tt.wantUp, names(got))
				}
			}
			for _, live := range []string{"footer.OnActivity", "sidebar.OnActivity"} {
				if _, told := find(got, live); told {
					t.Fatalf("%s took it for a live one, which answers a standing retry: %v", live, names(got))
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
			if _, drawn := find(got, "feed.OnEntryRestated"); !drawn {
				t.Fatalf("the feed was handed %v, want the terminal as a restated entry", names(got))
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

// placedAt states where AT sits in its conversation.
func placedAt(at *conversationv1.HistoryEntryAt, atMs int64, ordinal uint32) *conversationv1.HistoryEntryAt {
	at.Place = &conversationv1.HistoryEntryAt_RecordedPlace{
		RecordedPlace: &conversationv1.ConversationPlace{AtMs: atMs, Ordinal: ordinal},
	}
	return at
}

// newestPage is a reader's newest page holding ENTRIES, newest first.
func newestPage(h *harness, entries ...*conversationv1.HistoryEntryAt) {
	h.w.NoteHistoryLoaded(nil, pageFrame(entries...).GetPage(), true)
}

// callAt is one call at a place.
func callAt(pointer string, atMs int64, ordinal uint32) *conversationv1.HistoryEntryAt {
	return placedAt(frameEntryAt(pointer, frameUpdate("main-1", activityUpdate(bashActivity("call-"+pointer)))), atMs, ordinal)
}

// reopened replaces the watcher's shim and answers the next main watch.
func reopened(t *testing.T, h *harness) *watchtest.Stream[*shimv1.WatchAgentResponse] {
	t.Helper()
	h.letGo()
	next := watchtest.NewClient()
	if err := h.w.TakeUp(next); err != nil {
		t.Fatalf("TakeUp() = %v, want nil", err)
	}
	return next.NextAgentOpenFor(t, "").Stream
}

// TestARestatedCutIsAnEdgeOnlyWhenMadeInThisWatchersTime covers which cuts
// the views missed. The summary dropped at a clear is the costly mistake, so a
// cut whose place says nothing is never taken for one.
func TestARestatedCutIsAnEdgeOnlyWhenMadeInThisWatchersTime(t *testing.T) {
	type watch = watchtest.Stream[*shimv1.WatchAgentResponse]
	// opened is a watch opened again after TOLD was done to the one before it.
	opened := func(told func(h *harness)) func(t *testing.T) (*harness, *watch) {
		return func(t *testing.T) (*harness, *watch) {
			h := newHarness(t, Session{Started: sessionStarted("")})
			told(h)
			return h, reopened(t, h)
		}
	}
	// loaded is one whose reader's newest page went up to 100.5.
	loaded := opened(func(h *harness) { newestPage(h, callAt("ptr-held", 100, 5)) })
	cut := func() *conversationv1.HistoryEntryAt { return cutEntryAt("ptr-cut", clearedCut()) }
	tests := []struct {
		name     string
		arrange  func(t *testing.T) (*harness, *watch)
		cut      *conversationv1.HistoryEntryAt
		wantEdge bool
	}{
		{name: "later than where it stood", arrange: loaded, cut: placedAt(cut(), 200, 0), wantEdge: true},
		{name: "later within the last entry's instant", arrange: loaded, cut: placedAt(cut(), 100, 6), wantEdge: true},
		{name: "the last entry's own place", arrange: loaded, cut: placedAt(cut(), 100, 5)},
		{name: "earlier than the last entry", arrange: loaded, cut: placedAt(cut(), 50, 9)},
		{name: "no place stated for the cut", arrange: loaded, cut: cut()},
		{
			// The history is read from the store, not through the shim, so a
			// reader can be shown a cut while no watch stands to serve it.
			name: "drawn by a later page a reader loaded",
			arrange: opened(func(h *harness) {
				newestPage(h, callAt("ptr-held", 100, 5))
				newestPage(h, placedAt(cut(), 200, 0), callAt("ptr-held", 100, 5))
			}),
			cut:      placedAt(cut(), 200, 0),
			wantEdge: true,
		},
		{
			name: "a reader's OLDER page, which says nothing of where it stood",
			arrange: opened(func(h *harness) {
				h.route(h.main, entryOf(callAt("ptr-old", 100, 0)))
				h.w.NoteHistoryLoaded(nil, pageFrame(callAt("ptr-older", 50, 0)).GetPage(), false)
			}),
			cut: placedAt(cut(), 200, 0),
		},
		{
			// The reader's load draws the cut and routes no edge, so this
			// watcher has no record of it.
			name:    "drawn by the page a reader loaded over a watch served nothing",
			arrange: opened(func(h *harness) { newestPage(h, callAt("ptr-held", 100, 5), placedAt(cut(), 50, 0)) }),
			cut:     placedAt(cut(), 50, 0),
		},
		{
			// The old row's update is the first the watch is served, so its
			// pointer is that old row's.
			name: "drawn by the page a reader loaded over a watch that holds an old row's pointer",
			arrange: opened(func(h *harness) {
				h.route(h.main, entryOf(callAt("ptr-old", 100, 0)))
				newestPage(h, placedAt(cut(), 200, 0), callAt("ptr-old", 100, 0))
			}),
			cut: placedAt(cut(), 200, 0),
		},
		{
			name:     "in a book a reader found empty",
			arrange:  opened(func(h *harness) { newestPage(h); h.route(h.main, entryOf(callAt("ptr-live", 100, 0))) }),
			cut:      placedAt(cut(), 200, 0),
			wantEdge: true,
		},
		{
			name:    "a watch told of nothing but one row, which may be an old one",
			arrange: opened(func(h *harness) { h.route(h.main, entryOf(callAt("ptr-old", 100, 0))) }),
			cut:     placedAt(cut(), 200, 0),
		},
		{
			name: "a watcher that was handed a pointer and no place",
			arrange: func(t *testing.T) (*harness, *watch) {
				h := newHarness(t, Session{Started: sessionStarted(""), Opening: ResumeFrom(Pointers{Main: heldAt("ptr-9", "mark-9")})})
				return h, h.main
			},
			cut: placedAt(cut(), 200, 0),
		},
		{
			// Rows written late for an old part of the conversation are all the
			// page holds, so it says nothing of how far the conversation went.
			name: "later than the catch-up page of a watcher that was handed a pointer",
			arrange: func(t *testing.T) (*harness, *watch) {
				h := newHarness(t, Session{Started: sessionStarted(""), Opening: ResumeFrom(Pointers{Main: heldAt("ptr-9", "mark-9")})})
				h.route(h.main, pageFrame(callAt("ptr-late", 100, 5)))
				return h, reopened(t, h)
			},
			cut: placedAt(cut(), 200, 0),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the open's own page moves what is held, and must not move
			// what the cut is judged against.
			h, stream := tt.arrange(t)
			h.route(stream, pageFrame(callAt("ptr-later", 300, 0)))

			// Act.
			got := h.route(stream, restatedFrame(tt.cut))

			// Assert.
			if _, drawn := find(got, "feed.OnEntryRestated"); !drawn {
				t.Fatalf("the feed was handed %v, want the cut as a restated entry", names(got))
			}
			if _, edge := find(got, "footer.OnContextCut"); edge != tt.wantEdge {
				t.Fatalf("the footer took it as an edge = %v, want %v (%v)", edge, tt.wantEdge, names(got))
			}
			if _, restated := find(got, "footer.OnContextCutRestated"); restated == tt.wantEdge {
				t.Fatalf("the footer took its identity alone = %v, want %v (%v)", restated, !tt.wantEdge, names(got))
			}
		})
	}
}

// TestAHarnessIsHandedOverWithItsStartOpensInstalled covers what every test
// that reads a watch's own stream stands on: the start's opens are joined, not
// only seen made.
func TestAHarnessIsHandedOverWithItsStartOpensInstalled(t *testing.T) {
	// Arrange.
	h := startHarness(t, Session{Started: sessionStarted("")}, nil)
	join, joined := h.client.Settle, false
	h.client.Settle = func() { join(); joined = true }

	// Act.
	h.takeStartOpens()

	// Assert.
	if !joined {
		t.Fatal("the start's opens were taken without joining them, want them installed first")
	}
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	if h.w.main.stream == nil {
		t.Fatal("the main agent's watch has no stream, want the start's own installed")
	}
}

// TestAReadersFirstPageSaysNothingWhileACatchUpIsOwed covers a workspace first
// looked at while its watch is down: the cut its page draws was served to no
// watch, and the next catch-up brings it.
func TestAReadersFirstPageSaysNothingWhileACatchUpIsOwed(t *testing.T) {
	cut := func() *conversationv1.HistoryEntryAt {
		return placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0)
	}
	sub := &conversationv1.AgentId{Value: "sub-1"}
	noStream := func(_ *harness, watch *agentWatch) { watch.stream = nil }
	tests := []struct {
		name  string
		agent *conversationv1.AgentId
		// down takes the watch's stream down.
		down func(h *harness, watch *agentWatch)
	}{
		{name: "the main agent's watch has no stream", down: noStream},
		{name: "a subagent's watch has no stream", agent: sub, down: noStream},
		{name: "its stream ended, and the fleet is not open again", down: func(h *harness, _ *agentWatch) { h.w.degraded = true }},
		{name: "the session is on its way out", down: func(h *harness, _ *agentWatch) { h.w.sessionEnded = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, Session{Started: sessionStarted("")})
			key := watchKey(tt.agent)
			h.w.mu.Lock()
			defer h.w.mu.Unlock()
			h.w.known[key] = heldAt("ptr-9", "mark-9")
			watch := h.w.main
			if tt.agent != nil {
				watch = &agentWatch{id: tt.agent, stream: h.w.main.stream}
				h.w.agents[key] = watch
				defer delete(h.w.agents, key)
			}
			standing := watch.stream
			tt.down(h, watch)

			// Act.
			h.w.noteNewestPageLocked(key, []*conversationv1.HistoryEntryAt{cut()})

			// Assert.
			if at, known := h.w.beganAt[key]; known {
				t.Fatalf("the conversation is said to have stood at %v, want nothing said while no stream stands", at)
			}

			// Act: the watch stands again.
			watch.stream, h.w.degraded, h.w.sessionEnded = standing, false, false
			h.w.noteNewestPageLocked(key, []*conversationv1.HistoryEntryAt{cut()})

			// Assert.
			if got := h.w.beganAt[key].GetAtMs(); got != 200 {
				t.Fatalf("the conversation is said to have stood at %d, want 200 from a page loaded over a standing stream", got)
			}
		})
	}
}

// TestACutMissedWhileTheWatchWasDownIsAnEdgeThoughAReaderDrewItFirst is the
// whole path of the same loss, from the re-open's page.
func TestACutMissedWhileTheWatchWasDownIsAnEdgeThoughAReaderDrewItFirst(t *testing.T) {
	type watch = watchtest.Stream[*shimv1.WatchAgentResponse]
	cut := func() *conversationv1.HistoryEntryAt {
		return placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0)
	}
	tests := []struct {
		name string
		// down takes the watch down, has a reader load its first page, and
		// answers the watch opened again.
		down func(t *testing.T, h *harness) *watch
	}{
		{name: "its shim was replaced", down: func(t *testing.T, h *harness) *watch {
			h.letGo()
			newestPage(h, cut())
			next := watchtest.NewClient()
			if err := h.w.TakeUp(next); err != nil {
				t.Fatalf("TakeUp() = %v, want nil", err)
			}
			return next.NextAgentOpenFor(t, "").Stream
		}},
		{name: "the store could not serve it", down: func(t *testing.T, h *harness) *watch {
			h.main.Fail(storeOutageMidRun())
			h.awaitReopen()
			newestPage(h, cut())
			h.clock.Advance(reopenPace)
			h.client.NextSessionOpen(t)
			return h.client.NextAgentOpenFor(t, "").Stream
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a watcher that holds a pointer and was told of no place.
			h := newHarness(t, Session{Started: sessionStarted(""), Opening: ResumeFrom(Pointers{Main: heldAt("ptr-9", "mark-9")})})
			h.route(h.main, pageFrame())
			stream := tt.down(t, h)

			// Act.
			got := h.route(stream, pageFrame(cut()))

			// Assert.
			requireEvent(t, got, "footer.OnContextCut")
		})
	}
}

// TestARestatedCutThisWatcherServedIsAReplay covers a cut later than what was
// held at the open which the watch has since been served.
func TestARestatedCutThisWatcherServedIsAReplay(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("")})
	newestPage(h, callAt("ptr-held", 100, 0))
	stream := reopened(t, h)
	at := placedAt(cutEntryAt("ptr-cut", compactedCut()), 200, 0)
	h.route(stream, pageFrame(at))

	// Act.
	got := h.route(stream, restatedFrame(at))

	// Assert.
	if _, edge := find(got, "footer.OnContextCut"); edge {
		t.Fatalf("a cut the page brought ended the views' act a second time: %v", names(got))
	}
	requireEvent(t, got, "footer.OnContextCutRestated")
}

// TestACutOnACatchUpPageIsAnEdgeUnlessItIsHistory covers a pointer
// taken from an old row's update: the catch-up from it brings every row since,
// a cut the reader's page had drawn among them.
func TestACutOnACatchUpPageIsAnEdgeUnlessItIsHistory(t *testing.T) {
	tests := []struct {
		name     string
		told     func(h *harness)
		cut      *conversationv1.HistoryEntryAt
		wantEdge bool
	}{
		{
			name: "the reader's page drew it",
			told: func(h *harness) { newestPage(h, callAt("ptr-last", 300, 0)) },
			cut:  placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0),
		},
		{
			name:     "it was made since",
			told:     func(h *harness) { newestPage(h, callAt("ptr-last", 100, 0)) },
			cut:      placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0),
			wantEdge: true,
		},
		{
			name: "it was made since, and a later page a reader loaded drew it",
			told: func(h *harness) {
				newestPage(h, callAt("ptr-last", 100, 0))
				newestPage(h, placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0), callAt("ptr-last", 100, 0))
			},
			cut:      placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0),
			wantEdge: true,
		},
		{
			name:     "where the conversation stood is unknown",
			told:     func(*harness) {},
			cut:      placedAt(cutEntryAt("ptr-cut", clearedCut()), 200, 0),
			wantEdge: true,
		},
		{
			name:     "the cut states no place",
			told:     func(h *harness) { newestPage(h, callAt("ptr-last", 300, 0)) },
			cut:      cutEntryAt("ptr-cut", clearedCut()),
			wantEdge: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, Session{Started: sessionStarted("")})
			h.route(h.main, entryOf(callAt("ptr-old", 50, 0)))
			tt.told(h)
			stream := reopened(t, h)

			// Act.
			got := h.route(stream, pageFrame(tt.cut))

			// Assert.
			if _, edge := find(got, "footer.OnContextCut"); edge != tt.wantEdge {
				t.Fatalf("the footer took it as an edge = %v, want %v (%v)", edge, tt.wantEdge, names(got))
			}
			if _, told := find(got, "footer.OnContextCutRestated"); told == tt.wantEdge {
				t.Fatalf("the footer took its identity alone = %v, want %v (%v)", told, !tt.wantEdge, names(got))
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
	if _, drawn := find(got, "feed.OnEntryRestated"); !drawn {
		t.Fatalf("routed to %v, want the prompt drawn", names(got))
	}
	if _, live := find(got, "feed.OnPrompt"); live {
		t.Fatalf("the feed was handed the prompt as a live one, which opens its turn: %v", names(got))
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
	if ended.turn == nil || *ended.turn != ids.TurnID("turn-2") || ended.close != promptstate.CloseFolded {
		t.Fatalf("turn ended = (%v, %v), want turn-2 folded", ended.turn, ended.close)
	}
}

// TestARestatedFoldEndsAJoinThatStoodInFlight covers a gap wider than a page:
// the page ends the turn that was joined, which stands the join in flight, and
// the older row that says the join never ran comes after it.
func TestARestatedFoldEndsAJoinThatStoodInFlight(t *testing.T) {
	// Arrange.
	h, _ := joiningHarness(t)
	h.route(h.main, pageFrame(turn1Ended()))

	// Act.
	got := h.route(h.main, restatedFrame(foldedOnPage("turn-2", "turn-1")))

	// Assert.
	if folded := foldedTurns(got); !slices.Equal(folded, []ids.TurnID{"turn-2"}) {
		t.Fatalf("turns ended folded = %v, want turn-2", folded)
	}
	if into := requireEvent(t, got, "lifecycle.OnTurnEnded").into; into != "turn-1" {
		t.Fatalf("the end names %q as the turn that took the prompt, want turn-1, which the row names", into)
	}
	if turn := h.w.TurnInFlight(); turn != nil {
		t.Fatalf("turn in flight = %v, want none: a folded turn never runs", *turn)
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
			if _, drawn := find(got, "feed.OnEntryRestated"); drawn == tt.wantTold {
				t.Fatalf("drawn as restated = %v, want an open ask drawn and a settled one routed (%v)", drawn, names(got))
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

// TestARestatedFactOfAnActLongOverIsDrawnAndToldToNoOtherView covers the arms
// that would act on what is happening now: a notification, a retry, a revised
// answer and a detachment.
func TestARestatedFactOfAnActLongOverIsDrawnAndToldToNoOtherView(t *testing.T) {
	tests := []struct {
		name  string
		frame *conversationv1.AgentFrame
	}{
		{name: "a push notification", frame: frameUpdate("main-1", activityUpdate(pushActivity("act-1", "the build is green")))},
		{name: "a request the vendor failed", frame: frameUpdate("main-1", apiErrorUpdate("overloaded"))},
		{name: "a revised response", frame: frameUpdate("main-1", &conversationv1.AgentUpdate{
			Update: &conversationv1.AgentUpdate_ResponseRevision{ResponseRevision: &conversationv1.AgentResponseRevision{}},
		})},
		{name: "work that left its turn", frame: frameDetached("main-1", createdWork("w-1", monitorWork()))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a later turn runs.
			h := restatedHarness(t, "turn-2")

			// Act.
			got := h.route(h.main, restatedFrame(stamped(frameEntryAt("ptr-1", tt.frame), "turn-1")))

			// Assert.
			assertNames(t, got, []string{"feed.OnEntryRestated"})
			if live := h.w.LiveWork(); !live.Empty() {
				t.Fatalf("live work = %+v, want none: the session's facts state what runs", live)
			}
		})
	}
}

// TestARestatedEntryOnASubagentsWatchIsThatWatchsOwn covers a child's stream:
// its entry moves neither watch's pointer, its mark is its own, and its
// terminal ends no turn.
func TestARestatedEntryOnASubagentsWatchIsThatWatchsOwn(t *testing.T) {
	// Arrange.
	h := newHarness(t, Session{Started: sessionStarted("turn-1", createdWork("w-1", subagentWork("sub-1")))})
	h.w.SetMainAgent(agentID("main-1"))
	sub := h.client.NextAgentOpenFor(t, "sub-1")
	h.quiet()
	mainBefore := h.w.Pointers().Main

	// Act.
	sub.Stream.Send(t, marked(restatedFrame(stamped(frameEntryAt("ptr-1", frameSuccess("sub-1", completed())), "turn-1")), "mark-sub"))
	h.routed(sub.Stream)
	got := h.quietAll()

	// Assert.
	if _, drawn := find(got, "feed.OnEntryRestated"); !drawn {
		t.Fatalf("routed to %v, want the terminal drawn", names(got))
	}
	if h.w.TurnInFlight() == nil {
		t.Fatal("a subagent's restated terminal ended the main agent's turn")
	}
	held := h.w.Pointers()
	if child := held.Agents["sub-1"]; child.Pointer != nil || child.Mark.GetValue() != "mark-sub" {
		t.Fatalf("the subagent's watch holds %+v, want its mark alone", child)
	}
	if held.Main.Mark.GetValue() != mainBefore.Mark.GetValue() {
		t.Fatalf("the main watch's mark = %q, want it untouched", held.Main.Mark.GetValue())
	}
}
