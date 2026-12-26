package footer

import (
	"context"
	"testing"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/viewbind"
)

const opReleased = "daemon.footer.released_workspace"

// holds is what the resolver's maps keep for the test workspace.
func (h *harness) holds() []string {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	var held []string
	if _, ok := h.r.states[testWS]; ok {
		held = append(held, "state")
	}
	if _, ok := h.r.topics[testWS]; ok {
		held = append(held, "topic")
	}
	if _, ok := h.r.keepalives[testWS]; ok {
		held = append(held, "keepalive")
	}
	return held
}

// workingWithKeepalive brings the workspace to a turn under way with a keep-alive ahead, so
// every map holds something of it.
func workingWithKeepalive(h *harness) {
	connected(h)
	h.r.OnTurnOpened(testWS, "turn-1")
	h.r.SetNextKeepalive(testWS, instant.Add(testVendorWaitGrace))
}

// TestReleaseWorkspaceDropsWhatTheFooterHolds covers when the state goes: at
// once with nobody watching, and with the last subscriber otherwise.
func TestReleaseWorkspaceDropsWhatTheFooterHolds(t *testing.T) {
	tests := []struct {
		name        string
		subscribers int
		leave       int
		held        int
	}{
		{name: "nobody watches the strip"},
		{name: "a page still watches", subscribers: 1, held: 3},
		{name: "one of two pages has left", subscribers: 2, leave: 1, held: 3},
		{name: "the last page has left", subscribers: 2, leave: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			workingWithKeepalive(h)
			var ends []func()
			for range tt.subscribers {
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				views := h.r.Topic(testWS).Subscribe(ctx)
				ends = append(ends, func() {
					cancel()
					for range views { // the channel closes once the subscriber is gone
					}
				})
			}

			// Act
			h.r.ReleaseWorkspace(testWS)
			for _, end := range ends[:tt.leave] {
				end()
			}

			// Assert
			if held := h.holds(); len(held) != tt.held {
				t.Fatalf("the footer holds %v for the released workspace, want %d kinds of state", held, tt.held)
			}
		})
	}
}

// TestAReleasedStripIsStillDrawnForThePageOnIt covers the page that outlives
// the transfer: a fact of the daemon's own is drawn on it as before.
func TestAReleasedStripIsStillDrawnForThePageOnIt(t *testing.T) {
	// Arrange: no turn runs, since a broken hop is not drawn over one.
	h := newHarness(t)
	connected(h)
	views := h.r.Topic(testWS).Subscribe(t.Context())
	before := <-views
	h.r.ReleaseWorkspace(testWS)

	// Act
	h.r.SetParticipants(testWS, false, true)

	// Assert: the view is read off the topic first, so a fact that was not
	// drawn fails here rather than leaving the page waiting for it.
	drawn := h.view(t)
	if proto.Equal(before, drawn) {
		t.Fatal("the released strip's view is unchanged, want the fact drawn")
	}
	if after := <-views; !proto.Equal(drawn, after) {
		t.Fatalf("the page on the released strip was sent %v, want %v", after, drawn)
	}
}

// TestTheRosterReadsAReleasedWorkspacesLastStatus covers the remnant: what the
// roster reads of the strip is unchanged by the release.
func TestTheRosterReadsAReleasedWorkspacesLastStatus(t *testing.T) {
	reads := map[string]func(r *resolver) proto.Message{
		"its status":           func(r *resolver) proto.Message { return r.Status(testWS) },
		"its session's status": func(r *resolver) proto.Message { return r.SessionStatus(testWS) },
		"its turn clock":       func(r *resolver) proto.Message { return r.TurnClock(testWS) },
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			workingWithKeepalive(h)
			before := read(h.r)

			// Act
			h.r.ReleaseWorkspace(testWS)

			// Assert
			if after := read(h.r); !proto.Equal(before, after) {
				t.Fatalf("read %v after the release, want %v as before it", after, before)
			}
			if held := h.holds(); len(held) != 0 {
				t.Fatalf("reading the released workspace rebuilt %v", held)
			}
		})
	}
}

// TestAMergeStillWaitsOnAReleasedWorkspacesWork covers the other reader of a
// released workspace: a merge of a workspace still served here that waits on
// one handed over goes on drawing the work it was handed over with.
func TestAMergeStillWaitsOnAReleasedWorkspacesWork(t *testing.T) {
	// Arrange
	const other = ids.WorkspaceID("ws-other")
	h := newHarness(t)
	if err := h.r.SetWorkspaceDir(other, t.TempDir()); err != nil {
		t.Fatalf("SetWorkspaceDir: %v", err)
	}
	connected(h)
	h.r.OnTurnOpened(other, "turn-other")
	h.r.OnLiveWorkChanged(other, liveSet([]string{"a-1"}, []string{"s-1", "s-2"}, nil))
	facts := awaiting()
	facts.AwaitOther, facts.AwaitOtherName = other, "other-branch"
	h.r.SetMerge(testWS, facts)
	h.r.ReleaseWorkspace(other)

	// Act: the waiting workspace's strip is drawn again.
	h.r.SetParticipants(testWS, false, true)

	// Assert
	got := h.view(t).GetStrip().GetStatus().GetMerging().GetAwaitingFree()
	if got.GetOtherWorkspace() != "other-branch" || !got.GetTurnInFlight() || got.GetSubagents() != 1 || got.GetShells() != 2 {
		t.Fatalf("awaiting_free = %+v, want other-branch's turn, subagent and 2 shells", got)
	}
}

// TestNothingRebuildsAReleasedFooter covers every kind of late arrival: none
// leaves state behind, and each is recorded at its own level.
func TestNothingRebuildsAReleasedFooter(t *testing.T) {
	tests := []struct {
		name  string
		act   func(t *testing.T, h *harness)
		level string
	}{
		{name: "a fact of the daemon's own", act: func(t *testing.T, h *harness) { h.r.SetParticipants(testWS, true, false) }, level: "debug"},
		{name: "a frame of the session watcher", act: func(t *testing.T, h *harness) { h.r.OnTurnOpened(testWS, "turn-2") }, level: "error"},
		{name: "the next keep-alive", act: func(t *testing.T, h *harness) { h.r.SetNextKeepalive(testWS, instant) }},
		{name: "a stream that subscribes", act: func(t *testing.T, h *harness) {
			if _, open := <-h.r.Topic(testWS).Subscribe(context.Background()); open {
				t.Fatal("a released strip served a view")
			}
		}},
		{name: "every timer it had armed", act: func(t *testing.T, h *harness) { h.clock.Advance(testVendorWaitGrace * 1000) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			workingWithKeepalive(h)
			h.r.ReleaseWorkspace(testWS)

			// Act
			tt.act(t, h)

			// Assert
			if held := h.holds(); len(held) != 0 {
				t.Fatalf("a late arrival rebuilt %v", held)
			}
			late := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Operation: opReleased})
			if tt.level == "" {
				if len(late) != 0 {
					t.Fatalf("records = %+v, want none", late)
				}
				return
			}
			if len(late) != 1 || late[0].Level != tt.level || late[0].Context["workspace_id"] != string(testWS) {
				t.Fatalf("records = %+v, want one at %s naming the workspace", late, tt.level)
			}
		})
	}
}

// TestAFrameUnderAnAttachedPageIsRefused covers the frame that cannot come: it
// is recorded even while the strip is still drawn, and draws nothing.
func TestAFrameUnderAnAttachedPageIsRefused(t *testing.T) {
	// Arrange
	h := newHarness(t)
	workingWithKeepalive(h)
	h.r.Topic(testWS).Subscribe(t.Context())
	before := h.view(t)
	h.r.ReleaseWorkspace(testWS)

	// Act
	h.r.OnTurnOpened(testWS, "turn-2")

	// Assert
	if !proto.Equal(before, h.view(t)) {
		t.Fatal("a frame of a closed watcher was drawn")
	}
	if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: "error", Operation: opReleased}); !ok {
		t.Fatalf("records = %+v, want the frame recorded at ERROR", h.log.Records())
	}
}

// TestReleasingOneWorkspaceKeepsTheOthers covers the neighbor.
func TestReleasingOneWorkspaceKeepsTheOthers(t *testing.T) {
	// Arrange
	h := newHarness(t)
	workingWithKeepalive(h)

	// Act
	h.r.ReleaseWorkspace(ids.WorkspaceID("ws-2"))

	// Assert
	if held := h.holds(); len(held) != 3 {
		t.Fatalf("the workspace served here holds %v, want all of its state", held)
	}
}

// TestReleasingAFooterTwiceIsRecorded covers the defect.
func TestReleasingAFooterTwiceIsRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.r.ReleaseWorkspace(testWS)

	// Act
	h.r.ReleaseWorkspace(testWS)

	// Assert
	if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.footer.release_workspace"}); !ok {
		t.Fatalf("records = %+v, want the second release at ERROR", h.log.Records())
	}
	if !h.r.released.Refuses(testWS, viewbind.FromDaemon) {
		t.Fatal("the second release undid the first")
	}
}
