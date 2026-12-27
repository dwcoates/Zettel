package sessionwatcher

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/sessionwatcher/watchtest"
)

// heldAt is a watch's pointer and mark, each empty for one not held.
func heldAt(pointer, mark string) Held {
	held := Held{}
	if pointer != "" {
		held.Pointer = &conversationv1.HistoryPointer{Value: pointer}
	}
	if mark != "" {
		held.Mark = &conversationv1.HistoryWriteMark{Value: mark}
	}
	return held
}

// routed returns once every frame sent on STREAM so far has been routed. The
// watch's reader takes a frame only when it is done with the one before, so the
// last frame's routing is over once another is taken, and this one tells the
// watcher nothing.
func (h *harness) routed(stream *watchtest.Stream[*shimv1.WatchAgentResponse]) {
	h.t.Helper()
	stream.Send(h.t, caughtUpFrame())
}

// letGo has the shim hand its session on, once every frame sent on the main
// watch has been routed: a frame its reader holds as the watches close is
// dropped, as one the next open brings again.
func (h *harness) letGo() {
	h.t.Helper()
	h.routed(h.main)
	h.client.StandDown()
	h.w.LetGo()
}

// takeUpAfter routes FRAMES on a fresh watcher's main watch, replaces its shim,
// and answers the harness with the next shim's main open.
func takeUpAfter(t *testing.T, frames ...*shimv1.WatchAgentResponse) (*harness, watchtest.AgentOpen) {
	t.Helper()
	h := newHarness(t, Session{Started: sessionStarted("")})
	for _, frame := range frames {
		h.main.Send(t, frame)
	}
	h.letGo()
	next := watchtest.NewClient()
	if err := h.w.TakeUp(next); err != nil {
		t.Fatalf("TakeUp() = %v, want nil", err)
	}
	return h, next.NextAgentOpenFor(t, "")
}

// TestAReopenStatesThePointerAndTheMarkTogether covers what each run of frames
// leaves the next open to state, and the record of the one that must do without.
func TestAReopenStatesThePointerAndTheMarkTogether(t *testing.T) {
	entry := func(pointer string) *shimv1.WatchAgentResponse {
		return entryFrameAt(frameUpdate("main-1", activityUpdate(bashActivity(pointer))), pointer)
	}
	tests := []struct {
		name        string
		frames      []*shimv1.WatchAgentResponse
		wantPointer string
		wantMark    string
		wantRecord  bool
	}{
		{
			name:        "an entry and its mark",
			frames:      []*shimv1.WatchAgentResponse{marked(pageFrame(), "mark-1"), marked(entry("ptr-1"), "mark-2")},
			wantPointer: "ptr-1", wantMark: "mark-2",
		},
		{
			name:        "the page's mark, when the entry after it stated none",
			frames:      []*shimv1.WatchAgentResponse{marked(pageFrame(), "mark-1"), entry("ptr-1")},
			wantPointer: "ptr-1", wantMark: "mark-1",
		},
		{
			name:        "a retired entry's mark, which moves no pointer",
			frames:      []*shimv1.WatchAgentResponse{marked(entry("ptr-1"), "mark-1"), marked(retiredFrame(peerEntryAt("ptr-0", "peer-0", "main-1")), "mark-2")},
			wantPointer: "ptr-1", wantMark: "mark-2",
		},
		{
			name:        "the mark of a write whose entry is withheld",
			frames:      []*shimv1.WatchAgentResponse{marked(entry("ptr-1"), "mark-1"), marked(caughtUpFrame(), "mark-2")},
			wantPointer: "ptr-1", wantMark: "mark-2",
		},
		{
			name:        "not the mark of a frame this daemon does not know",
			frames:      []*shimv1.WatchAgentResponse{marked(entry("ptr-1"), "mark-1"), marked(&shimv1.WatchAgentResponse{}, "mark-2")},
			wantPointer: "ptr-1", wantMark: "mark-1",
		},
		{
			name:        "a shim older than marks: the pointer alone, recorded",
			frames:      []*shimv1.WatchAgentResponse{pageFrame(), entry("ptr-1")},
			wantPointer: "ptr-1", wantRecord: true,
		},
		{
			name:   "a mark and no entry: nothing to go on from, so the tail",
			frames: []*shimv1.WatchAgentResponse{marked(pageFrame(), "mark-1")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange in the table. Act.
			h, open := takeUpAfter(t, tt.frames...)

			// Assert.
			if got := open.Req.GetKnownThrough().GetValue(); got != tt.wantPointer {
				t.Fatalf("known_through = %q, want %q", got, tt.wantPointer)
			}
			if got := open.Req.GetUpdatedSince().GetValue(); got != tt.wantMark {
				t.Fatalf("updated_since = %q, want %q", got, tt.wantMark)
			}
			if !open.Req.GetPlacesFragments() {
				t.Fatal("the open does not say that the feed places fragments")
			}
			if got := h.hasRecord("info", "daemon.sessionwatcher.reopened_without_mark"); got != tt.wantRecord {
				t.Fatalf("recorded as opened without a mark = %v, want %v", got, tt.wantRecord)
			}
		})
	}
}

// caughtUpFrame is the frame of a write whose entry the shim withholds.
func caughtUpFrame() *shimv1.WatchAgentResponse {
	return &shimv1.WatchAgentResponse{Frame: &shimv1.WatchAgentResponse_CaughtUp{CaughtUp: &shimv1.WatchAgentCaughtUp{}}}
}

// TestACaughtUpFrameTellsNoView covers the frame that carries a mark and nothing
// else: every view is told nothing, and it is no unknown frame.
func TestACaughtUpFrameTellsNoView(t *testing.T) {
	// Arrange.
	h := restatedHarness(t, "turn-1")

	// Act.
	got := h.route(h.main, marked(caughtUpFrame(), "mark-1"))

	// Assert.
	assertNames(t, got, nil)
	if h.hasRecord("warn", "daemon.sessionwatcher.agent_frame_unrouted") {
		t.Fatal("the frame was recorded as one the watcher does not know")
	}
}

// TestPlaceAfterOrdersPlacesAsTheConversationDoes covers the one comparison a
// restated cut is judged by.
func TestPlaceAfterOrdersPlacesAsTheConversationDoes(t *testing.T) {
	at := func(ms int64, ordinal uint32) *conversationv1.ConversationPlace {
		return &conversationv1.ConversationPlace{AtMs: ms, Ordinal: ordinal}
	}
	tests := []struct {
		name string
		a, b *conversationv1.ConversationPlace
		want bool
	}{
		{name: "a later instant", a: at(2, 0), b: at(1, 9), want: true},
		{name: "an earlier instant", a: at(1, 9), b: at(2, 0)},
		{name: "a later ordinal of one instant", a: at(1, 2), b: at(1, 1), want: true},
		{name: "the same place", a: at(1, 1), b: at(1, 1)},
		{name: "a place against none", a: at(1, 1), want: true},
		{name: "none against a place", b: at(1, 1)},
		{name: "none against none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := placeAfter(tt.a, tt.b); got != tt.want {
				t.Fatalf("placeAfter(%v, %v) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

// TestAShimOlderThanMarksIsRecordedAndTheMarkKept covers a new daemon over an old
// shim: the field it does not know is ignored, its page states no mark, and the
// mark waits for a shim that takes it.
func TestAShimOlderThanMarksIsRecordedAndTheMarkKept(t *testing.T) {
	tests := []struct {
		name       string
		page       *shimv1.WatchAgentResponse
		wantRecord bool
		wantMark   string
	}{
		{name: "an old shim's page", page: pageFrame(), wantRecord: true, wantMark: "mark-1"},
		{name: "a page that took the mark", page: marked(pageFrame(), "mark-1"), wantMark: "mark-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h, open := takeUpAfter(t, marked(entryFrameAt(frameUpdate("main-1", activityUpdate(bashActivity("call-1"))), "ptr-1"), "mark-1"))
			h.rec.drain()

			// Act.
			open.Stream.Send(t, tt.page)
			h.sentinel(open.Stream)

			// Assert.
			if got := h.hasRecord("info", "daemon.sessionwatcher.mark_unanswered"); got != tt.wantRecord {
				t.Fatalf("recorded as unanswered = %v, want %v", got, tt.wantRecord)
			}
			if got := h.w.Pointers().Main.Mark.GetValue(); got != tt.wantMark {
				t.Fatalf("mark held = %q, want %q", got, tt.wantMark)
			}
		})
	}
}

func TestAResumedWatcherStatesTheMarksItWasHandedOnEveryWatch(t *testing.T) {
	// Arrange, Act.
	h := newHarness(t, Session{
		Started: sessionStarted("", createdWork("w-1", subagentWork("sub-1"))),
		Opening: ResumeFrom(Pointers{Main: heldAt("ptr-main", "mark-main"), Agents: map[string]Held{"sub-1": heldAt("ptr-sub", "mark-sub")}}),
	})
	sub := h.client.NextAgentOpen(t)

	// Assert.
	if got := h.mainReq; got.GetKnownThrough().GetValue() != "ptr-main" || got.GetUpdatedSince().GetValue() != "mark-main" {
		t.Fatalf("the main watch opened with %v, want what was handed over", got)
	}
	if got := sub.Req; got.GetKnownThrough().GetValue() != "ptr-sub" || got.GetUpdatedSince().GetValue() != "mark-sub" {
		t.Fatalf("sub-1's watch opened with %v, want what was handed over", got)
	}
}

func TestAMarkHeldWithNoPointerIsStatedOnceAReadersPageGivesOne(t *testing.T) {
	// Arrange: the watch opened on nothing, and a reader then loaded the page.
	h := newHarness(t, Session{Started: sessionStarted("")})
	h.main.Send(t, marked(pageFrame(), "mark-1"))
	h.letGo()

	// Act.
	h.w.NoteHistoryLoaded(nil, &conversationv1.HistoryPage{Entries: []*conversationv1.HistoryEntryAt{promptEntry("ptr-7", "turn-1", "main-1")}}, true)

	// Assert.
	if held := h.w.Pointers().Main; held.Pointer.GetValue() != "ptr-7" || held.Mark.GetValue() != "mark-1" {
		t.Fatalf("held = %+v, want the page's pointer beside the watch's mark", held)
	}
}
