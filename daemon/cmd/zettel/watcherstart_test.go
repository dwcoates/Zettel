package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/shimapi"
	"zettel/daemon/internal/workspace"
)

// calls records what each party was told, in the order it was told.
type calls []string

func (c *calls) add(format string, args ...any) { *c = append(*c, fmt.Sprintf(format, args...)) }

// recordingLifecycle is the daemon's lifecycle sink for the edges the fleet is
// told of; any other call panics on the nil embedded sink.
type recordingLifecycle struct {
	sessionwatcher.LifecycleSink
	told *calls
}

func (r recordingLifecycle) OnDeparted(ws ids.WorkspaceID, _ sessionwatcher.Watcher, departure sessionapi.Departure) {
	r.told.add("sink departed %s %s", ws, departure.Cause)
}

func (r recordingLifecycle) OnVendorSessionID(ws ids.WorkspaceID, id string) {
	r.told.add("sink session %s %s", ws, id)
}

func TestTheFleetIsToldItsEdgesBesideTheLifecycleSink(t *testing.T) {
	tests := []struct {
		name string
		act  func(sink sessionwatcher.LifecycleSink)
		want calls
	}{
		{
			name: "a departure reaches the sink, then the fleet",
			act: func(sink sessionwatcher.LifecycleSink) {
				sink.OnDeparted("w1", nil, sessionapi.Departure{Cause: sessionapi.DepartureLinkDead})
			},
			want: calls{"sink departed w1 link_dead", "fleet departed w1 link_dead"},
		},
		{
			name: "a stated session reaches the fleet, then the sink",
			act:  func(sink sessionwatcher.LifecycleSink) { sink.OnVendorSessionID("w1", "vendor-1") },
			want: calls{"fleet session w1", "sink session w1 vendor-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			var told calls
			sink := fleetLifecycle{LifecycleSink: recordingLifecycle{told: &told}, edges: workspace.WatchEdges{
				SessionStated: func(ws ids.WorkspaceID) { told.add("fleet session %s", ws) },
				Departed: func(ws ids.WorkspaceID, departure sessionapi.Departure) {
					told.add("fleet departed %s %s", ws, departure.Cause)
				},
			}}

			// Act.
			tt.act(sink)

			// Assert.
			if !slices.Equal(told, tt.want) {
				t.Fatalf("told = %v, want %v", told, tt.want)
			}
		})
	}
}

// The three view sinks are separate types because one type cannot embed all
// three interfaces (their method sets overlap).
type (
	linkedFooter struct {
		sessionwatcher.FooterSink
		told *calls
	}
	linkedTopbar struct {
		sessionwatcher.TopbarSink
		told *calls
	}
	linkedSidebar struct {
		sessionwatcher.SidebarSink
		told *calls
	}
)

func (s linkedFooter) OnLink(ws ids.WorkspaceID, link shimapi.LinkState) {
	s.told.add("footer %s %d", ws, link)
}

func (s linkedTopbar) OnLink(ws ids.WorkspaceID, link shimapi.LinkState) {
	s.told.add("topbar %s %d", ws, link)
}

func (s linkedSidebar) OnLink(ws ids.WorkspaceID, link shimapi.LinkState) {
	s.told.add("roster %s %d", ws, link)
}

func TestALinkTheFleetStatesReachesTheFooterTheTopbarAndTheRoster(t *testing.T) {
	// Arrange.
	var told calls
	state := stateLinks(sessionwatcher.Sinks{Footer: linkedFooter{told: &told}, Topbar: linkedTopbar{told: &told}, Sidebar: linkedSidebar{told: &told}})

	// Act.
	state("w1", shimapi.LinkDead)

	// Assert.
	dead := int(shimapi.LinkDead)
	want := calls{fmt.Sprintf("footer w1 %d", dead), fmt.Sprintf("topbar w1 %d", dead), fmt.Sprintf("roster w1 %d", dead)}
	if !slices.Equal(told, want) {
		t.Fatalf("told = %v, want %v", told, want)
	}
}

// heldWatcher is a session's watcher, recording the connection it followed its
// session onto.
type heldWatcher struct {
	sessionwatcher.Watcher
	onto sessionwatcher.Client
}

func (w *heldWatcher) TakeUp(client sessionwatcher.Client) error {
	w.onto = client
	return nil
}

func TestTheQueueAsksTheWatcherTheFleetHolds(t *testing.T) {
	// Arrange.
	held := &heldWatcher{}

	// Act.
	asked := queueWatcher(fleetWatcher{held})

	// Assert: the very watcher a departure names, which the queue compares.
	if asked != promptqueue.Watcher(held) {
		t.Fatalf("queueWatcher = %v, want the watcher the fleet holds", asked)
	}
}

func TestTheFleetsWatcherFollowsItsSessionOntoTheNextConnection(t *testing.T) {
	// Arrange.
	held := &heldWatcher{}
	next := &recordingConnection{}

	// Act.
	err := fleetWatcher{held}.TakeUp(next)

	// Assert.
	if err != nil || held.onto != sessionwatcher.Client(next) {
		t.Fatalf("TakeUp = %v onto %v, want the next connection", err, held.onto)
	}
}

func TestAWatcherIsRefusedWhenTheDaemonHasNoLifecycleSink(t *testing.T) {
	// Arrange: every other sink stands, so the missing one alone can refuse.
	var told calls
	start := startWatchers(sessionwatcher.Sinks{
		Feed:    struct{ sessionwatcher.FeedSink }{},
		Footer:  linkedFooter{told: &told},
		Topbar:  linkedTopbar{told: &told},
		Sidebar: linkedSidebar{told: &told},
		Commands: struct {
			sessionwatcher.CommandCatalogSink
		}{},
		CacheLapse: struct{ sessionwatcher.CacheLapseSink }{},
		RemoteControl: struct {
			sessionwatcher.RemoteControlSink
		}{},
	})

	// Act.
	watcher, err := start(context.Background(), "w1", &recordingConnection{}, sessionapi.WatchStart{}, workspace.WatchEdges{}, dlog.NewTestLogger())

	// Assert.
	if watcher != nil || err == nil || !strings.Contains(err.Error(), "every sink") {
		t.Fatalf("start = %v, %v, want the watcher's refusal of a missing sink", watcher, err)
	}
}
