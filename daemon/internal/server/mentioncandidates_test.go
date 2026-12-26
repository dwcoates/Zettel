package server

import (
	"slices"
	"testing"
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/sidebarapi"
)

// targetNamed answers the target of SET named NAME, failing the test when it
// has none.
func targetNamed(t *testing.T, set *frontendv1.WorkspaceMentionTargets, name string) *frontendv1.WorkspaceMentionTarget {
	t.Helper()
	for _, target := range set.GetTargets() {
		if target.GetName().GetText() == name {
			return target
		}
	}
	t.Fatalf("no target is named %q in %v", name, targetNames(set))
	return nil
}

// TestTwoViewersOfOneRosterShareItsCandidates pins what the board is for: the
// candidates of one roster are made once, and the viewers are sent the very
// same messages, live, merged and closed alike.
func TestTwoViewersOfOneRosterShareItsCandidates(t *testing.T) {
	// Arrange.
	push := withClosed(mentionRoster([]*frontendv1.RosterOpenRow{mentionRow("v", "one"), mentionRow("w", "two"), mentionRow("a", "alpha")}),
		nil, []*frontendv1.RosterRow{closedRow("c", "given-up", time.Hour)}).push
	board := boardOver(closedRow("m", "landed", time.Hour))

	// Act.
	first := trackerOf("v", board).targets(push)
	made := board.held
	second := trackerOf("w", board).targets(push)

	// Assert.
	if board.held != made {
		t.Fatal("the second viewer of one roster had its candidates made again")
	}
	for _, name := range []string{"alpha", "landed", "given-up"} {
		if targetNamed(t, first, name) != targetNamed(t, second, name) {
			t.Fatalf("the viewers hold a target %q each, want one shared", name)
		}
	}
}

// TestViewersInTwoRepositoriesResolveASharedNameApart pins that sharing the
// candidates shares no viewer's answer: a name two workspaces carry names the
// one in the viewer's own repository, open and merged alike.
func TestViewersInTwoRepositoriesResolveASharedNameApart(t *testing.T) {
	// Arrange.
	push := openOnly(mentionRoster([]*frontendv1.RosterOpenRow{
		mentionRowIn("v", "one", "doom"), mentionRowIn("w", "two", "learn"),
		mentionRowIn("a", "fix", "doom"), mentionRowIn("b", "fix", "learn"),
	})).push
	board := boardOver(closedRowIn("m", "landed", "doom", time.Hour), closedRowIn("n", "landed", "learn", time.Hour))

	for viewer, want := range map[string][]string{
		"v": {"two=w", "fix=a", "landed=m (closed)"},
		"w": {"one=v", "fix=b", "landed=n (closed)"},
	} {
		// Act.
		got := targetNames(trackerOf(viewer, board).targets(push))

		// Assert.
		if !slices.Equal(got, want) {
			t.Errorf("viewer %s's targets = %v, want %v", viewer, got, want)
		}
	}
}

// TestTheBoardMakesCandidatesOncePerRoster walks one board through the states
// of the roster and of the merged mentions, two viewers asking at each: the
// candidates are made again only when one of the two changed, once for both.
func TestTheBoardMakesCandidatesOncePerRoster(t *testing.T) {
	// Arrange.
	merged := mergedMentionsOf(closedRow("m", "landed", time.Hour))
	board := &mentionBoard{merged: func() *sidebarapi.MergedMentions { return merged }}
	alpha := openOnly(mentionRoster([]*frontendv1.RosterOpenRow{mentionRow("a", "alpha")})).push
	beta := openOnly(mentionRoster([]*frontendv1.RosterOpenRow{mentionRow("a", "alpha"), mentionRow("b", "beta")})).push

	steps := []struct {
		name     string
		push     *frontendv1.RosterPush
		before   func()
		wantMade bool
		want     []string
	}{
		{name: "the first roster", push: alpha, wantMade: true, want: []string{"alpha=a", "landed=m (closed)"}},
		{name: "the same roster again", push: alpha, want: []string{"alpha=a", "landed=m (closed)"}},
		{name: "another roster", push: beta, wantMade: true, want: []string{"alpha=a", "beta=b", "landed=m (closed)"}},
		{name: "a landing", push: beta, wantMade: true, want: []string{"alpha=a", "beta=b", "landed=m (closed)", "next=n (closed)"},
			before: func() {
				merged = mergedMentionsOf(closedRow("m", "landed", time.Hour), closedRow("n", "next", time.Minute))
			}},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			if step.before != nil {
				step.before()
			}
			held := board.held

			// Act.
			first := trackerOf("v", board).targets(step.push)
			made := board.held
			second := trackerOf("w", board).targets(step.push)

			// Assert.
			if (made != held) != step.wantMade || board.held != made {
				t.Fatalf("made for the first viewer = %v (want %v), again for the second = %v", made != held, step.wantMade, board.held != made)
			}
			for _, got := range [][]string{targetNames(first), targetNames(second)} {
				if !slices.Equal(got, step.want) {
					t.Fatalf("targets = %v, want %v", got, step.want)
				}
			}
		})
	}
}

// TestANewRosterKeepsTheTargetsOfWorkspacesThatDidNotChange pins that a viewer
// holding an older set shares its messages with the newest one: only a target
// that states something else is made.
func TestANewRosterKeepsTheTargetsOfWorkspacesThatDidNotChange(t *testing.T) {
	// Arrange.
	board := boardOver(closedRow("m", "landed", time.Hour))
	tracker := trackerOf("v", board)
	older := tracker.targets(openOnly(mentionRoster([]*frontendv1.RosterOpenRow{mentionRow("a", "alpha"), mentionRow("b", "beta")})).push)

	// Act: b is renamed.
	newer := tracker.targets(openOnly(mentionRoster([]*frontendv1.RosterOpenRow{mentionRow("a", "alpha"), mentionRow("b", "gamma")})).push)

	// Assert.
	for _, name := range []string{"alpha", "landed"} {
		if targetNamed(t, older, name) != targetNamed(t, newer, name) {
			t.Errorf("the unchanged target %q was made again", name)
		}
	}
	if got, want := targetNames(older), []string{"alpha=a", "beta=b", "landed=m (closed)"}; !slices.Equal(got, want) {
		t.Errorf("the older set = %v, want %v: a later roster changed it", got, want)
	}
	if got, want := targetNames(newer), []string{"alpha=a", "gamma=b", "landed=m (closed)"}; !slices.Equal(got, want) {
		t.Errorf("the newer set = %v, want %v", got, want)
	}
}

// TestTheRecentlyClosedWindowMovesWithTheClockOverOneRoster pins that the
// shared candidates freeze no clock: a workspace whose window runs out stops
// being a target, and stops contesting its name, with no roster in between.
func TestTheRecentlyClosedWindowMovesWithTheClockOverOneRoster(t *testing.T) {
	// Arrange: two closed workspaces share a name, one closed an hour before
	// the other's window ends.
	now := mentionNow
	tracker := trackerOf("v", boardOver(
		closedRow("old", "fix", RecentlyClosedMentionWindow-time.Hour), closedRow("new", "fix", time.Hour)))
	tracker.now = func() time.Time { return now }
	push := openOnly(mentionRoster(nil)).push

	// Act.
	contested := targetNames(tracker.targets(push))
	now = now.Add(2 * time.Hour)
	settled := targetNames(tracker.targets(push))

	// Assert.
	if len(contested) != 0 {
		t.Errorf("targets with both in the window = %v, want none", contested)
	}
	if want := []string{"fix=new (closed)"}; !slices.Equal(settled, want) {
		t.Errorf("targets once the older left the window = %v, want %v", settled, want)
	}
}

// TestTheBoardPanicsWhenTheRosterHoldsNoRegistry pins the invariant the board
// asserts: a push the roster topic delivered means the roster holds a
// registry, so merged mentions answered as none are a bug.
func TestTheBoardPanicsWhenTheRosterHoldsNoRegistry(t *testing.T) {
	// Arrange.
	board := &mentionBoard{merged: func() *sidebarapi.MergedMentions { return nil }}

	// Act / Assert.
	defer func() {
		if recover() == nil {
			t.Fatal("the board did not panic on a push beside no registry")
		}
	}()
	board.candidates(openOnly(mentionRoster(nil)).push)
}
