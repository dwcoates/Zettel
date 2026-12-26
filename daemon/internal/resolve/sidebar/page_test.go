package sidebar

import (
	"maps"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/visibilitystate"
)

func TestPageVerdict(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	tests := []struct {
		name       string
		in         pageInputs
		wantLoaded bool
		wantFlips  time.Time
	}{
		{name: "a workspace that is not visible holds no page, whatever else holds",
			in: pageInputs{selected: true, working: true, unread: true}, wantLoaded: false},
		{name: "a cold-gated selection holds no page",
			in: pageInputs{visible: true, selected: true, coldGated: true}, wantLoaded: false},
		{name: "a cold-gated workspace holds no page, even working or unread",
			in: pageInputs{visible: true, coldGated: true, working: true, unread: true, leftAt: ago(time.Second)}, wantLoaded: false},
		{name: "the selection holds its page",
			in: pageInputs{visible: true, selected: true, awayUnloaded: true}, wantLoaded: true},
		{name: "a one-shot or sync merge off screen holds no page, even working",
			in: pageInputs{visible: true, awayUnloaded: true, working: true}, wantLoaded: false},
		{name: "a one-shot or sync merge keeps its page for the away grace",
			in: pageInputs{visible: true, awayUnloaded: true, awayFrom: ago(20 * time.Second)}, wantLoaded: true, wantFlips: now.Add(PageAwayGrace - 20*time.Second)},
		{name: "a one-shot or sync merge lets its page go after the away grace",
			in: pageInputs{visible: true, awayUnloaded: true, awayFrom: ago(PageAwayGrace)}, wantLoaded: false},
		{name: "a working workspace holds its page",
			in: pageInputs{visible: true, working: true, leftAt: ago(time.Hour)}, wantLoaded: true},
		{name: "an unread result lets its page go an hour after its turn ended",
			in: pageInputs{visible: true, unread: true, turnEndedAt: ago(PageUnreadHold)}, wantLoaded: false},
		{name: "an unread result whose hour ran out keeps its page for the leave grace",
			in: pageInputs{visible: true, unread: true, turnEndedAt: ago(2 * time.Hour), leftAt: ago(4 * time.Second)}, wantLoaded: true, wantFlips: now.Add(PageLeaveGrace - 4*time.Second)},
		{name: "an unread result inside its hour outlasts an earlier leave grace",
			in: pageInputs{visible: true, unread: true, turnEndedAt: ago(30 * time.Minute), leftAt: ago(PageLeaveGrace)}, wantLoaded: true, wantFlips: now.Add(30 * time.Minute)},
		{name: "a viewed workspace lets its page go after the leave grace",
			in: pageInputs{visible: true, leftAt: ago(PageLeaveGrace)}, wantLoaded: false},
		{name: "a visit that first viewed it holds the page for the first-view grace",
			in: pageInputs{visible: true, leftAt: ago(14 * time.Minute), leftFirstViewed: true}, wantLoaded: true, wantFlips: now.Add(time.Minute)},
		{name: "a workspace never left and idle holds no page",
			in: pageInputs{visible: true}, wantLoaded: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			loaded, flips := pageVerdict(tt.in, now)

			// Assert
			if loaded != tt.wantLoaded || !flips.Equal(tt.wantFlips) {
				t.Fatalf("pageVerdict = (%v, %v), want (%v, %v)", loaded, flips, tt.wantLoaded, tt.wantFlips)
			}
		})
	}
}

func TestPageWorking(t *testing.T) {
	tests := []struct {
		name string
		arm  string
		top  bool
		want bool
	}{
		{name: "a running turn is working", arm: "thinking", want: true},
		{name: "a booting session is working", arm: startingArm, want: true},
		{name: "a workspace with no session yet is not working", arm: noSessionYetArm, want: false},
		{name: "a finished turn is not working", arm: "done", want: false},
		{name: "top priority is working whatever its arm", arm: "done", top: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := pageWorking(tt.arm, tt.top)

			// Assert
			if got != tt.want {
				t.Fatalf("pageWorking(%q, %v) = %v, want %v", tt.arm, tt.top, got, tt.want)
			}
		})
	}
}

func TestVerdictRecorded(t *testing.T) {
	tests := []struct {
		name              string
		was, seen, loaded bool
		want              bool
	}{
		{name: "a first verdict that holds nothing is not recorded", seen: false, loaded: false, want: false},
		{name: "a verdict turned loaded is recorded", was: false, seen: true, loaded: true, want: true},
		{name: "a verdict turned unloaded is recorded", was: true, seen: true, loaded: false, want: true},
		{name: "an unchanged loaded verdict is not recorded", was: true, seen: true, loaded: true, want: false},
		{name: "an unchanged unloaded verdict is not recorded", was: false, seen: true, loaded: false, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := verdictRecorded(tt.was, tt.seen, tt.loaded)

			// Assert
			if got != tt.want {
				t.Fatalf("verdictRecorded(%v, %v, %v) = %v, want %v", tt.was, tt.seen, tt.loaded, got, tt.want)
			}
		})
	}
}

func TestADepartureRecordsWhetherTheVisitFirstViewedTheWorkspace(t *testing.T) {
	tests := []struct {
		name              string
		viewedAtArrival   bool
		viewedAtDeparture bool
		want              bool
	}{
		{name: "a visit that viewed an unread workspace first viewed it", viewedAtArrival: false, viewedAtDeparture: true, want: true},
		{name: "a visit to an already viewed workspace did not", viewedAtArrival: true, viewedAtDeparture: true, want: false},
		{name: "a visit that viewed nothing did not", viewedAtArrival: false, viewedAtDeparture: false, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := &wsState{}
			if tt.viewedAtArrival {
				s.viewedArm = "done"
			}
			noteArrival(s)
			s.viewedArm = ""
			if tt.viewedAtDeparture {
				s.viewedArm = "done"
			}
			left := time.UnixMilli(1_700_000_000_000)

			// Act
			noteDeparture(s, left)

			// Assert
			if s.leftFirstViewed != tt.want || s.leftAt == nil || !s.leftAt.Equal(left) {
				t.Fatalf("leftFirstViewed = %v, leftAt = %v; want %v at %v", s.leftFirstViewed, s.leftAt, tt.want, left)
			}
		})
	}
}

func TestShimHoldOf(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	tests := []struct {
		name string
		in   pageInputs
		want visibilitystate.ShimHold
	}{
		{name: "a workspace that is not visible holds none", in: pageInputs{working: true}, want: visibilitystate.ShimHold{}},
		{name: "the selection holds it while selected", in: pageInputs{visible: true, selected: true}, want: visibilitystate.ShimHold{Indefinite: true}},
		{name: "a working workspace holds it while working", in: pageInputs{visible: true, working: true}, want: visibilitystate.ShimHold{Indefinite: true}},
		{name: "a lead or bypass holder always holds it", in: pageInputs{visible: true, alwaysShown: true}, want: visibilitystate.ShimHold{Indefinite: true}},
		{name: "a one-shot keeps running", in: pageInputs{visible: true, oneShot: true, awayUnloaded: true}, want: visibilitystate.ShimHold{Indefinite: true}},
		{name: "a sync merge at an active step holds it", in: pageInputs{visible: true, awayUnloaded: true, mergeActive: true}, want: visibilitystate.ShimHold{Indefinite: true}},
		{name: "a sync merge waiting in line holds none: its merge parks it", in: pageInputs{visible: true, awayUnloaded: true, turnEndedAt: ago(time.Second)}, want: visibilitystate.ShimHold{}},
		{name: "a later interaction moves the fifteen minutes",
			in: pageInputs{visible: true, turnEndedAt: ago(10 * time.Minute), interactedAt: ago(5 * time.Minute)}, want: visibilitystate.ShimHold{Until: now.Add(ShimIdleHold - 5*time.Minute)}},
		{name: "an earlier interaction leaves the turn's end deciding",
			in: pageInputs{visible: true, turnEndedAt: ago(time.Minute), interactedAt: ago(5 * time.Minute)}, want: visibilitystate.ShimHold{Until: now.Add(ShimIdleHold - time.Minute)}},
		{name: "past the fifteen minutes it holds none",
			in: pageInputs{visible: true, turnEndedAt: ago(ShimIdleHold)}, want: visibilitystate.ShimHold{}},
		{name: "an idle workspace with no turn and no interaction holds none", in: pageInputs{visible: true}, want: visibilitystate.ShimHold{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := shimHoldOf(tt.in, now)

			// Assert
			if got != tt.want {
				t.Fatalf("shimHoldOf = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLastTurnEnd(t *testing.T) {
	early := time.UnixMilli(1_700_000_000_000)
	late := early.Add(time.Minute)
	tests := []struct {
		name     string
		seen     *time.Time
		recorded *time.Time
		want     *time.Time
	}{
		{name: "neither knows an end", want: nil},
		{name: "only this roster saw it", seen: &early, want: &early},
		{name: "only the record holds it", recorded: &early, want: &early},
		{name: "the later of the two wins, the record's", seen: &early, recorded: &late, want: &late},
		{name: "the later of the two wins, the roster's", seen: &late, recorded: &early, want: &late},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := &wsState{turnEndedAt: tt.seen}

			// Act
			got := s.lastTurnEnd(tt.recorded)

			// Assert
			if (got == nil) != (tt.want == nil) || (got != nil && !got.Equal(*tt.want)) {
				t.Fatalf("lastTurnEnd = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPageLeaveGraceIsSixtySeconds(t *testing.T) {
	// Act / Assert
	if PageLeaveGrace != 60*time.Second {
		t.Fatalf("PageLeaveGrace = %v, want 60s", PageLeaveGrace)
	}
}

func TestRecentFloor(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	three := []floorCandidate{
		{id: "old", lastLoaded: ago(time.Hour)},
		{id: "new", lastLoaded: ago(time.Second)},
		{id: "mid", lastLoaded: ago(time.Minute)},
	}
	tests := []struct {
		name       string
		held       int
		candidates []floorCandidate
		floor      int
		want       map[ids.WorkspaceID]bool
	}{
		{name: "room for every candidate holds them all", held: 0, candidates: three, floor: 5,
			want: map[ids.WorkspaceID]bool{"old": true, "new": true, "mid": true}},
		{name: "the room left is filled most recently loaded first", held: 1, candidates: three, floor: 3,
			want: map[ids.WorkspaceID]bool{"new": true, "mid": true}},
		{name: "pages the rules hold fill the floor, so none is held", held: 3, candidates: three, floor: 3,
			want: map[ids.WorkspaceID]bool{}},
		{name: "pages the rules hold past the floor leave no room", held: 4, candidates: three, floor: 3,
			want: map[ids.WorkspaceID]bool{}},
		{name: "no candidate holds nothing", held: 0, candidates: nil, floor: 3,
			want: map[ids.WorkspaceID]bool{}},
		{name: "an equal instant ranks by workspace ID", held: 0, floor: 1,
			candidates: []floorCandidate{{id: "b", lastLoaded: now}, {id: "a", lastLoaded: now}},
			want:       map[ids.WorkspaceID]bool{"a": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			before := append([]floorCandidate(nil), tt.candidates...)

			// Act
			got := recentFloor(tt.held, tt.candidates, tt.floor)

			// Assert
			if len(got) != len(tt.want) || !maps.Equal(got, tt.want) {
				t.Fatalf("recentFloor = %v, want %v", got, tt.want)
			}
			for i := range before {
				if tt.candidates[i] != before[i] {
					t.Fatalf("recentFloor reordered its caller's candidates: %v, was %v", tt.candidates, before)
				}
			}
		})
	}
}

func TestNoteRuleHeld(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	tests := []struct {
		name   string
		was    *time.Time
		loaded bool
		flips  time.Time
		want   *time.Time
	}{
		{name: "a page held until a clock flips it is held through the flip",
			loaded: true, flips: now.Add(time.Minute), want: at(time.Minute)},
		{name: "a page held with no clock is held through now",
			was: at(-time.Hour), loaded: true, want: at(0)},
		{name: "a page let go keeps the instant it was last held",
			was: at(-time.Hour), loaded: false, want: at(-time.Hour)},
		{name: "a page let go before the deadline recorded is held through now",
			was: at(time.Minute), loaded: false, want: at(0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := &wsState{pageRuleHeldThrough: tt.was}

			// Act
			noteRuleHeld(s, tt.loaded, tt.flips, now)

			// Assert
			got := s.pageRuleHeldThrough
			if (got == nil) != (tt.want == nil) || (got != nil && !got.Equal(*tt.want)) {
				t.Fatalf("pageRuleHeldThrough = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLastLoadedOf(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	tests := []struct {
		name       string
		held       *time.Time
		interacted *time.Time
		want       time.Time
		wantKnown  bool
	}{
		{name: "a rule's hold alone is the instant", held: at(-time.Minute), want: now.Add(-time.Minute), wantKnown: true},
		{name: "an interaction alone is the instant", interacted: at(-time.Hour), want: now.Add(-time.Hour), wantKnown: true},
		{name: "neither known is unknown", wantKnown: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := &wsState{pageRuleHeldThrough: tt.held}

			// Act
			got, known := lastLoadedOf(s, pageInputs{interactedAt: tt.interacted})

			// Assert
			if known != tt.wantKnown || !got.Equal(tt.want) {
				t.Fatalf("lastLoadedOf = (%v, %v), want (%v, %v)", got, known, tt.want, tt.wantKnown)
			}
		})
	}
}

func TestNoteRuleHeldSaysWhetherAClockEndsTheHold(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	tests := []struct {
		name   string
		loaded bool
		flips  time.Time
		want   bool
	}{
		{name: "a page held with no clock is held open", loaded: true, want: true},
		{name: "a page a clock lets go is not", loaded: true, flips: now.Add(time.Minute), want: false},
		{name: "a page let go is not", loaded: false, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := &wsState{pageRuleOpen: !tt.want}

			// Act
			noteRuleHeld(s, tt.loaded, tt.flips, now)

			// Assert
			if s.pageRuleOpen != tt.want {
				t.Fatalf("pageRuleOpen = %v, want %v", s.pageRuleOpen, tt.want)
			}
		})
	}
}

func TestNoteHeldStill(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	held, fact := now.Add(-time.Hour), now.Add(-time.Minute)
	tests := []struct {
		name   string
		open   bool
		factAt time.Time
		want   time.Time
	}{
		{name: "a page held with no clock was held through the last fact that rendered nothing", open: true, factAt: fact, want: fact},
		{name: "no such fact leaves the hold as last recorded", open: true, want: held},
		{name: "a page not held open keeps its recorded instant", open: false, factAt: fact, want: held},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			was := held
			s := &wsState{pageRuleHeldThrough: &was, pageRuleOpen: tt.open}

			// Act
			noteHeldStill(s, tt.factAt)

			// Assert
			if got := s.pageRuleHeldThrough; !got.Equal(tt.want) {
				t.Fatalf("pageRuleHeldThrough = %v, want %v", got, tt.want)
			}
		})
	}
}
