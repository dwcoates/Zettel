package run

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"zettel/logging/clock/census"
)

// shortWait is the shortest average wait of a site worth a line in a run's
// log. The goal the
// line serves is that no passing test sits through a one-shot timer of 10 ms
// or more (docs/optimization/WAITS.md).
const shortWait = 10 * time.Millisecond

// waitsRunOut says which one-shot waits of a unit ran to their end, one line a
// site, the longest total first: what the unit sat through instead of an
// event. So whoever adds such a wait reads it in their own run, and not only in
// the merge gate's metrics.
//
// A site counts by its AVERAGE wait (shortWait), since a census holds its total
// and how often it fired: one long wait among many short ones is not said.
//
// A ticker is left out: its ticks are work on a schedule, not a wait that ran
// out. An After says "at most", since it counts whether or not anyone still
// waited for it (census.After).
func waitsRunOut(timers []census.Count) []string {
	long := slices.DeleteFunc(slices.Clone(timers), func(c census.Count) bool {
		return c.Kind == census.Ticker || c.Waited < shortWait*time.Duration(c.Fires)
	})
	slices.SortStableFunc(long, func(a, b census.Count) int { return cmp.Compare(b.Waited, a.Waited) })
	lines := make([]string, len(long))
	for i, c := range long {
		most := ""
		if c.Kind == census.After {
			most = "at most "
		}
		waits := "waits"
		if c.Fires == 1 {
			waits = "wait"
		}
		lines[i] = fmt.Sprintf("%s%s in %d %s (%s) at %s", most, c.Waited.Round(time.Millisecond), c.Fires, waits, c.Kind, c.Site)
	}
	return lines
}
