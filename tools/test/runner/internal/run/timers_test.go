package run

import (
	"slices"
	"testing"
	"time"

	"zettel/logging/clock/census"
)

func TestWaitsRunOut(t *testing.T) {
	for name, tc := range map[string]struct {
		timers []census.Count
		want   []string
	}{
		"no census": {},
		"the longest total comes first": {
			timers: []census.Count{
				{Kind: census.Timer, Site: "zettel/a.wait", Fires: 2, Waited: 100 * time.Millisecond, Longest: 90 * time.Millisecond},
				{Kind: census.Timeout, Site: "zettel/b.stop", Fires: 1, Waited: 5 * time.Second, Longest: 5 * time.Second},
			},
			want: []string{"5s in 1 wait (timeout) at zettel/b.stop", "100ms in 2 waits (timer, the longest 90ms) at zettel/a.wait"},
		},
		"an After may have had no one waiting": {
			timers: []census.Count{{Kind: census.After, Site: "zettel/a.wait", Fires: 1, Waited: time.Second, Longest: time.Second}},
			want:   []string{"at most 1s in 1 wait (after) at zettel/a.wait"},
		},
		"a ticker is no wait that ran out": {
			timers: []census.Count{{Kind: census.Ticker, Site: "zettel/a.poll", Fires: 9, Waited: 9 * time.Second, Longest: time.Second}},
		},
		"a wait of exactly the shortest is listed": {
			timers: []census.Count{{Kind: census.AfterFunc, Site: "zettel/a.wait", Fires: 1, Waited: shortWait, Longest: shortWait}},
			want:   []string{"10ms in 1 wait (after_func) at zettel/a.wait"},
		},
		"many short waits are not one long one": {
			timers: []census.Count{{Kind: census.Timer, Site: "zettel/a.wait", Fires: 100, Waited: 900 * time.Millisecond, Longest: 9 * time.Millisecond}},
		},
		"one long wait among many short ones is listed": {
			timers: []census.Count{{Kind: census.Timer, Site: "zettel/a.wait", Fires: 100, Waited: 900 * time.Millisecond, Longest: 50 * time.Millisecond}},
			want:   []string{"900ms in 100 waits (timer, the longest 50ms) at zettel/a.wait"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			before := slices.Clone(tc.timers)

			// Act
			got := waitsRunOut(tc.timers)

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Fatalf("waitsRunOut = %q, want %q", got, tc.want)
			}
			if !slices.Equal(tc.timers, before) {
				t.Fatalf("the unit's own census was changed to %v, from %v", tc.timers, before)
			}
		})
	}
}
