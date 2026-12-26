package daemonrules

import (
	"regexp"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// clockWait is a package waiting on a clock by its own hand, whichever clock and
// whichever of its waits.
var clockWait = regexp.MustCompile(`[cC]lock(\.System\{\})?\.(After|NewTimer|NewTicker|AfterFunc)\(`)

// TestEachScheduleIsTheSharedOne pins each periodic package's loop to the one
// shared schedule: a hand-rolled wait-and-run loop beside it fails here. A
// sweep's is the one that survives the process (sweepguard.Timetable), and a
// job the phone hotspot paces runs on the paced schedule
// (hotspotpace.Pace.Loop), which is the one schedule of every paced job.
func TestEachScheduleIsTheSharedOne(t *testing.T) {
	for _, tc := range []struct{ dir, schedule string }{
		{internalRepodivergenceDir, ".Pace.Loop("},
		{internalWorktreereapDir, "timetable.Run("},
		{"../src/services/resources/internal/storagesweep", "s.sweeps.Run("},
		{"../src/services/resources/internal/storagesweep", "s.trims.Run("},
	} {
		dir := tc.dir
		t.Run(dir+" "+tc.schedule, func(t *testing.T) {
			// Act.
			repeats := sourcescan.Count(t, dir, tc.schedule)
			waits := len(sourcescan.SitesMatching(t, dir, clockWait))
			// clock.Repeat counts from the process's start, so a restart runs
			// its job again.
			fromStart := sourcescan.Count(t, dir, "clock.Repeat(")

			// Assert.
			if repeats != 1 || waits != 0 || fromStart != 0 {
				t.Fatalf("%s appears %d times, a hand-rolled wait on a clock %d times and clock.Repeat %d times; want one and neither other", tc.schedule, repeats, waits, fromStart)
			}
		})
	}
}
