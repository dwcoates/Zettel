package daemonrules

import (
	"regexp"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// clockWait is a package waiting on a clock by its own hand, whichever clock and
// whichever of its waits.
var clockWait = regexp.MustCompile(`[cC]lock(\.System\{\})?\.(After|NewTimer|NewTicker|AfterFunc)\(`)

// TestTheScheduleIsClockRepeat pins each periodic package's loop to the one
// shared schedule: a hand-rolled wait-and-run loop beside it fails here. A
// job the phone hotspot paces runs on the paced schedule instead
// (hotspotpace.Pace.Loop), which is the one schedule of every paced job.
func TestTheScheduleIsClockRepeat(t *testing.T) {
	for _, tc := range []struct{ dir, schedule string }{
		{internalRepodivergenceDir, ".Pace.Loop("},
		{internalWorktreereapDir, "clock.Repeat("},
	} {
		dir := tc.dir
		t.Run(dir, func(t *testing.T) {
			// Act.
			repeats := sourcescan.Count(t, dir, tc.schedule)
			waits := len(sourcescan.SitesMatching(t, dir, clockWait))

			// Assert.
			if repeats != 1 || waits != 0 {
				t.Fatalf("%s appears %d times and a hand-rolled wait on a clock %d times; want one and no own wait", tc.schedule, repeats, waits)
			}
		})
	}
}
