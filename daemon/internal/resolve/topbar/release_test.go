package topbar

import (
	"context"
	"testing"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

const opReleased = "daemon.topbar.released_workspace"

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

// started brings the workspace to a drawn strip with a keep-alive ahead, so
// every map holds something of it.
func (h *harness) started(t *testing.T) {
	t.Helper()
	h.ready(t)
	h.r.SetNextKeepalive(testWS, instant)
}

// TestReleaseWorkspaceDropsWhatTheTopbarHolds covers when the state goes: at
// once with nobody watching, and with the last subscriber otherwise.
func TestReleaseWorkspaceDropsWhatTheTopbarHolds(t *testing.T) {
	tests := []struct {
		name        string
		subscribers int
		leave       int
		held        int
	}{
		{name: "nobody watches the strip"},
		{name: "a page still watches", subscribers: 1, held: 3},
		{name: "the last page has left", subscribers: 2, leave: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.started(t)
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
				t.Fatalf("the topbar holds %v for the released workspace, want %d kinds of state", held, tt.held)
			}
		})
	}
}

// TestNothingRebuildsAReleasedTopbar covers every kind of late arrival: none
// leaves state behind or writes the store the successor now writes, and each
// is recorded at its own level.
func TestNothingRebuildsAReleasedTopbar(t *testing.T) {
	tests := []struct {
		name  string
		act   func(t *testing.T, h *harness)
		level string
	}{
		{name: "a fact of the daemon's own", act: func(_ *testing.T, h *harness) { h.r.SetName(testWS, "renamed") }, level: "debug"},
		{name: "the account", act: func(_ *testing.T, h *harness) { h.r.SetAccount(testWS, testAccount("dev@example.com")) }, level: "debug"},
		{name: "the model catalog", act: func(_ *testing.T, h *harness) {
			h.r.SetModelCatalog(testWS, []*conversationv1.ModelOption{{}})
		}, level: "debug"},
		{name: "a session start", act: func(_ *testing.T, h *harness) {
			h.r.OnSessionStarted(testWS, sessionStarted("vend-2", "claude-opus-5"))
		}, level: "error"},
		{name: "a session update", act: func(_ *testing.T, h *harness) {
			h.r.OnSessionUpdate(testWS, contextUsage(1, 200_000, 1, "claude-opus-5"))
		}, level: "error"},
		{name: "the next keep-alive", act: func(_ *testing.T, h *harness) { h.r.SetNextKeepalive(testWS, instant) }},
		{name: "a stream that subscribes", act: func(t *testing.T, h *harness) {
			if _, open := <-h.r.Topic(testWS).Subscribe(context.Background()); open {
				t.Fatal("a released strip served a view")
			}
		}},
		{name: "a panel that reads its session facts", act: func(t *testing.T, h *harness) {
			if facts, ok := h.r.StatusFacts(testWS); ok {
				t.Fatalf("StatusFacts = %+v for a released workspace, want none", facts)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			h := newHarness(t, WithSelectionStore(store))
			h.started(t)
			h.r.ReleaseWorkspace(testWS)
			store.selections, store.catalogs, store.contexts = nil, nil, nil // a write to one now panics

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

// TestAPageOnAReleasedTopbar covers the page that outlives the transfer: the
// daemon's own facts are drawn on it as before, and a frame of the closed
// watcher is not.
func TestAPageOnAReleasedTopbar(t *testing.T) {
	tests := []struct {
		name  string
		act   func(h *harness)
		drawn bool
	}{
		{name: "a fact", act: func(h *harness) { h.r.SetName(testWS, "renamed") }, drawn: true},
		{name: "a frame", act: func(h *harness) {
			h.r.OnSessionUpdate(testWS, contextUsage(1, 200_000, 1, "claude-opus-5"))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.started(t)
			h.r.Topic(testWS).Subscribe(t.Context())
			before := h.view(t)
			h.r.ReleaseWorkspace(testWS)

			// Act
			tt.act(h)

			// Assert
			if drawn := !proto.Equal(before, h.view(t)); drawn != tt.drawn {
				t.Fatalf("drawn = %v, want %v", drawn, tt.drawn)
			}
		})
	}
}

// TestReleasingATopbarOnce covers the neighbor a release leaves whole and the
// second release, which is a defect.
func TestReleasingATopbarOnce(t *testing.T) {
	tests := []struct {
		name     string
		release  []ids.WorkspaceID
		held     int
		recorded bool
	}{
		{name: "another workspace's release", release: []ids.WorkspaceID{"ws-2"}, held: 3},
		{name: "the same workspace's twice", release: []ids.WorkspaceID{testWS, testWS}, recorded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.started(t)

			// Act
			for _, ws := range tt.release {
				h.r.ReleaseWorkspace(ws)
			}

			// Assert
			if held := h.holds(); len(held) != tt.held {
				t.Fatalf("holds %v, want %d kinds of state", held, tt.held)
			}
			_, recorded := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.topbar.release_workspace"})
			if recorded != tt.recorded {
				t.Fatalf("a second release recorded at ERROR = %v, want %v", recorded, tt.recorded)
			}
		})
	}
}
