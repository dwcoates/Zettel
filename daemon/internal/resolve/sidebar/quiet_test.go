package sidebar_test

import (
	"sync"
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/viewquiet"
	"zettel/logging/clock/clocktest"
)

type skipCounter struct {
	mu      sync.Mutex
	skipped map[string]int
}

func (s *skipCounter) CountViewRenderSkipped(view string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skipped[view]++
}

// quietResolver is a live one-workspace roster behind a quiet gate, recording
// every status change it reports.
func quietResolver(t *testing.T) (sidebar.Resolver, *viewquiet.Gate, *skipCounter, func() []ids.WorkspaceID, *dlog.TestSurfaces) {
	t.Helper()
	counter := &skipCounter{skipped: map[string]int{}}
	gate := viewquiet.New(counter)
	var mu sync.Mutex
	var changes []ids.WorkspaceID
	r, surfaces := newResolver(t, sidebar.WithQuiet(gate),
		sidebar.WithStatusChangeSink(func(ws ids.WorkspaceID, _ time.Time) {
			mu.Lock()
			defer mu.Unlock()
			changes = append(changes, ws)
		}))
	r.SetRegistry(registry(workspace(string(theWS), "one")))
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
	mu.Lock()
	changes = nil
	mu.Unlock()
	return r, gate, counter, func() []ids.WorkspaceID {
		mu.Lock()
		defer mu.Unlock()
		return append([]ids.WorkspaceID(nil), changes...)
	}, surfaces
}

func TestAQuietRosterPublishesNothingButStillReportsTheStatusChange(t *testing.T) {
	// Arrange
	r, gate, counter, changes, _ := quietResolver(t)
	before := latestPush(t, r).GetRevision()
	gate.Set(true)

	// Act: the arm moves from ready to submitting while the lid is closed.
	r.SetTurn(theWS, &footer.TurnStarted{At: epoch, Act: footer.ActPrompt})

	// Assert
	if got := latestPush(t, r).GetRevision(); got != before {
		t.Fatalf("revision = %d, want %d: a quiet roster publishes nothing", got, before)
	}
	if got := changes(); len(got) != 1 || got[0] != theWS {
		t.Fatalf("status changes = %v, want the one move of %s", got, theWS)
	}
	if counter.skipped[sidebar.QuietViewName] == 0 {
		t.Fatal("no skipped render was counted")
	}
}

func TestLeavingTheQuietStatePublishesTheCurrentRosterOnce(t *testing.T) {
	// Arrange
	r, gate, _, changes, _ := quietResolver(t)
	before := latestPush(t, r).GetRevision()
	gate.Set(true)
	r.SetTurn(theWS, &footer.TurnStarted{At: epoch, Act: footer.ActPrompt})
	r.SetTitle(theWS, "a summary while the lid is closed")
	updates := subscribe(t, r)
	<-updates // the topic's replay of the last roster published

	// Act
	gate.Set(false)

	// Assert
	roster := <-updates
	if roster.GetRevision() != before+1 {
		t.Fatalf("revision = %d, want one roster after %d", roster.GetRevision(), before)
	}
	if got := statusName(onlyRow(t, r)); got != "submitting" {
		t.Fatalf("status = %q, want the current submitting", got)
	}
	select {
	case extra := <-updates:
		t.Fatalf("a second roster was published: %v", extra.GetRevision())
	default:
	}
	if got := changes(); len(got) != 1 {
		t.Fatalf("status changes = %v, want the one move, not repeated by the resync", got)
	}
}

func TestAQuietRosterPublishesARowMovingOntoADepartureArm(t *testing.T) {
	tests := []struct {
		name  string
		merge []string
		want  string
	}{
		{name: "a merge starting", merge: []string{"queued", "merging"}, want: "merging"},
		{name: "a merge landing", merge: []string{"queued", "merging", "merged"}, want: "merged"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: every merge state before the last is set while the lid is open.
			r, gate, _, _, surfaces := quietResolver(t)
			for _, state := range tt.merge[:len(tt.merge)-1] {
				r.SetMerge(theWS, mergeStates[state])
			}
			before := latestPush(t, r).GetRevision()
			gate.Set(true)

			// Act
			r.SetMerge(theWS, mergeStates[tt.merge[len(tt.merge)-1]])

			// Assert
			if got := latestPush(t, r).GetRevision(); got != before+1 {
				t.Fatalf("revision = %d, want %d: a departure is published while quiet", got, before+1)
			}
			if got := statusName(onlyRow(t, r)); got != tt.want {
				t.Fatalf("status = %q, want %q", got, tt.want)
			}
			if _, ok := dlog.FindRecord(surfaces.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.sidebar.quiet_departure"}); !ok {
				t.Fatalf("no daemon.sidebar.quiet_departure record: %v", surfaces.Records())
			}
		})
	}
}

func TestLeavingTheQuietStateAfterAPublishedDepartureRepublishesNothing(t *testing.T) {
	// Arrange
	r, gate, _, _, _ := quietResolver(t)
	r.SetMerge(theWS, mergeStates["queued"])
	gate.Set(true)
	r.SetMerge(theWS, mergeStates["merging"])
	published := latestPush(t, r).GetRevision()

	// Act
	gate.Set(false)

	// Assert
	if got := latestPush(t, r).GetRevision(); got != published {
		t.Fatalf("revision = %d, want %d: the departure's roster was already current", got, published)
	}
}

func TestDepartureArmNamesTheArmsAMergeRemovesAWorktreeUnder(t *testing.T) {
	tests := []struct {
		arm  string
		want bool
	}{
		{arm: "merging", want: true},
		{arm: "merged", want: true},
		{arm: "merge_queued", want: false},
		{arm: "merge_failed", want: false},
		{arm: "thinking", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.arm, func(t *testing.T) {
			// Act
			got := sidebar.DepartureArm(tt.arm)

			// Assert
			if got != tt.want {
				t.Fatalf("DepartureArm(%q) = %v, want %v", tt.arm, got, tt.want)
			}
		})
	}
}

func TestAQuietRosterPublishesAChangedMergedSet(t *testing.T) {
	tests := []struct {
		name      string
		after     sidebar.Registry
		wantMoved bool
	}{
		{name: "a merged workspace nuked while quiet is published", after: registry(workspace(string(theWS), "one")), wantMoved: true},
		{name: "a change that leaves the merged set alone waits for the lid", after: registry(workspace(string(theWS), "renamed"), mergedAt("m", time.Hour)), wantMoved: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a merged workspace beside the live one, then the lid
			// closes.
			r, gate, _, _, surfaces := quietResolver(t)
			r.SetRegistry(registry(workspace(string(theWS), "one"), mergedAt("m", time.Hour)))
			before := latestPush(t, r).GetRevision()
			gate.Set(true)

			// Act.
			r.SetRegistry(tt.after)

			// Assert: a changed set is published while quiet, so a page and
			// the summary it is drawn beside never name two sets.
			if moved := latestPush(t, r).GetRevision() != before; moved != tt.wantMoved {
				t.Fatalf("published = %v, want %v", moved, tt.wantMoved)
			}
			_, recorded := dlog.FindRecord(surfaces.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.sidebar.quiet_merged_set"})
			if recorded != tt.wantMoved {
				t.Fatalf("quiet_merged_set recorded = %v, want %v", recorded, tt.wantMoved)
			}
			if tt.wantMoved {
				page, err := r.MergedPage(sidebar.MergedPageQuery{Order: sidebar.MergedByMerge})
				if err != nil || page.Revision != latestPush(t, r).GetRecentlyMerged().GetMergedRevision().GetRevision() || len(page.Rows) != 0 {
					t.Fatalf("page = %v (%v), want no rows under the published summary's token", page, err)
				}
			}
		})
	}
}

func TestAMergedWorkspaceMovingOntoADepartureArmWhileQuietIsStillADeparture(t *testing.T) {
	// Arrange: the registry closed the live workspace as merged before the
	// orchestrator's merged facts arrived, so it is in the merged set, in no
	// stream, while its arm still projects the merge's run.
	r, gate, _, changes, surfaces := quietResolver(t)
	r.SetMerge(theWS, mergeStates["queued"])
	r.SetRegistry(registry(mergedAt(string(theWS), 0)))
	gate.Set(true)

	// Act: the merge's run starts, a departure arm.
	r.SetMerge(theWS, mergeStates["merging"])

	// Assert: its status change is reported and the departure recorded, as
	// for a row a stream carries.
	if got := changes(); len(got) == 0 || got[len(got)-1] != theWS {
		t.Fatalf("status changes = %v, want %s's move onto merging", got, theWS)
	}
	if _, ok := dlog.FindRecord(surfaces.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.sidebar.quiet_departure"}); !ok {
		t.Fatalf("no daemon.sidebar.quiet_departure record: %v", surfaces.Records())
	}
}

// openLid is a quiet gate that is not quiet yet, for a test that counts none
// of what it skips.
func openLid() *viewquiet.Gate {
	return viewquiet.New(&skipCounter{skipped: map[string]int{}})
}

// TestLeavingTheQuietStatePublishesWhatADeclinedFactLeftOwed walks the facts
// that move nothing themselves while the lid is closed, and what the lid's
// opening must still publish for them.
func TestLeavingTheQuietStatePublishesWhatADeclinedFactLeftOwed(t *testing.T) {
	first, moved := epoch.Add(time.Minute), epoch.Add(2*time.Minute)
	interacted := func(t *testing.T, r sidebarResolver) int64 {
		return rowOf(t, latestPush(t, r), theWS).GetLastInteracted().GetAtMs()
	}
	tests := []struct {
		name string
		// while is what is told while the lid is closed.
		while       func(r sidebarResolver, clock *clocktest.Manual)
		drawn       func(t *testing.T, r sidebarResolver) int64
		quiet, open int64
	}{
		{name: "a queue stated before an interaction moved its instant alone", while: func(r sidebarResolver, _ *clocktest.Manual) {
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{})
			r.SetInteracted(theWS, moved)
		}, drawn: interacted, quiet: first.UnixMilli(), open: moved.UnixMilli()},
		{name: "a queue stated after an interaction moved its instant alone", while: func(r sidebarResolver, _ *clocktest.Manual) {
			r.SetInteracted(theWS, moved)
			r.SetMergeQueue(theRepo, sidebar.MergeQueue{})
		}, drawn: interacted, quiet: first.UnixMilli(), open: moved.UnixMilli()},
		{name: "the clock moved something after a fact that moved nothing", while: func(r sidebarResolver, clock *clocktest.Manual) {
			r.FooterStatusChanged(theWS)
			r.Settle()
			clock.Advance(25 * time.Hour)
		}, drawn: func(t *testing.T, r sidebarResolver) int64 {
			return int64(len(recentOf(summaryOf(t, r))))
		}, quiet: 1, open: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			gate, clock := openLid(), clocktest.NewManual(epoch)
			r, _ := scriptedRoster(t, clock, registry(workspace(string(theWS), "one"), mergedAt("w-landed", time.Hour)), sidebar.WithQuiet(gate))
			r.SetInteracted(theWS, first)
			gate.Set(true)
			tt.while(r, clock)
			if got := tt.drawn(t, r); got != tt.quiet {
				t.Fatalf("while quiet the roster draws %d, want the %d it stood at", got, tt.quiet)
			}

			// Act
			gate.Set(false)

			// Assert
			if got := tt.drawn(t, r); got != tt.open {
				t.Fatalf("once the lid opened the roster draws %d, want %d", got, tt.open)
			}
		})
	}
}

// TestAMergeQueueRestatedWhileQuietDerivesNothing holds a queue's change to
// one render while the lid is closed too, with an interaction's instant still
// owed to its row, which only a roster that builds rows can state.
func TestAMergeQueueRestatedWhileQuietDerivesNothing(t *testing.T) {
	// Arrange
	gate := openLid()
	r, _ := scriptedRoster(t, clocktest.NewManual(epoch), registry(workspace(string(theWS), "one")), sidebar.WithQuiet(gate))
	r.SetInteracted(theWS, epoch.Add(time.Minute))
	r.SetInteracted(theWS, epoch.Add(2*time.Minute))
	gate.Set(true)
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{{Workspace: theWS}}})
	mark := len(r.surfaces.Records())

	// Act
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{Line: []sidebar.QueueEntry{{Workspace: theWS}}})
	r.SetOffQueue(nil)
	r.SetGithubQueue(nil)

	// Assert
	if got := costSince(t, r.surfaces.Records(), mark).renders; got != 0 {
		t.Fatalf("restating the queues while quiet rendered %d times, want none", got)
	}
}

// TestARosterPublishedWhileQuietStatesTheInstantsADeclinedStatementOwed moves
// an interaction's instant after a queue stated what stood, both with the lid
// closed, and then publishes a roster for another workspace's departure.
func TestARosterPublishedWhileQuietStatesTheInstantsADeclinedStatementOwed(t *testing.T) {
	// Arrange
	gate, moved := openLid(), epoch.Add(2*time.Minute)
	r, foot := scriptedRoster(t, clocktest.NewManual(epoch), registry(workspace(string(theWS), "one"), workspace("w2", "two")), sidebar.WithQuiet(gate))
	r.SetInteracted(theWS, epoch.Add(time.Minute))
	gate.Set(true)
	r.SetMergeQueue(theRepo, sidebar.MergeQueue{})
	r.SetInteracted(theWS, moved)
	before := latestPush(t, r).GetRevision()
	foot.state("w2", footerReading{status: testingStatus()})

	// Act
	r.FooterStatusChanged("w2")

	// Assert
	push := latestPush(t, r)
	if push.GetRevision() == before {
		t.Fatal("the departure published no roster while the lid was closed")
	}
	if got := rowOf(t, push, theWS).GetLastInteracted().GetAtMs(); got != moved.UnixMilli() {
		t.Fatalf("the row states the interaction at %d, want %d", got, moved.UnixMilli())
	}
}
