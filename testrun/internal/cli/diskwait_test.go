package cli

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/events"
	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/seats"
)

func TestDiskWaitStatesTheWaitAndItsEnd(t *testing.T) {
	line := func(ahead int) ramdisk.SeatWait { return ramdisk.SeatWait{Why: seats.InLine, Ahead: ahead} }
	cases := []struct {
		name  string
		waits []ramdisk.SeatWait
		// failed is what the wait ended in, nil for a disk.
		failed error
		// wantWaits is how many waits are stated, and wantEnd whether an end is.
		wantWaits int
		wantEnd   bool
	}{
		{name: "a run that never waited states nothing"},
		{name: "a run that never waited and has no disk states nothing", failed: errors.New("no disk")},
		{name: "a wait that moves is timed from its beginning", waits: []ramdisk.SeatWait{line(2), line(1)}, wantWaits: 2, wantEnd: true},
		{name: "a wait that fails says so", waits: []ramdisk.SeatWait{line(1)}, failed: errors.New("no disk"), wantWaits: 1, wantEnd: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a second passes at every reading of the clock.
			var buf bytes.Buffer
			now := time.Unix(100, 0)
			d := &DiskWait{Events: events.New(&buf, &run.Log{Out: io.Discard, Err: io.Discard}), Now: func() time.Time { now = now.Add(time.Second); return now }}

			// Act
			for _, w := range tc.waits {
				d.Waiting(w)
			}
			d.Ended(tc.failed)

			// Assert
			var waits int
			var end *testrunv1.TestRunRamDiskWaitEnded
			for buf.Len() > 0 {
				ev, err := events.Read(&buf)
				if err != nil {
					t.Fatal(err)
				}
				if ev.GetWaitingForRamDisk() != nil {
					waits++
				}
				if ended := ev.GetRamDiskWaitEnded(); ended != nil {
					end = ended
				}
			}
			if waits != tc.wantWaits || (end != nil) != tc.wantEnd {
				t.Fatalf("stated %d waits and the end %v; want %d waits, and an end: %v", waits, end, tc.wantWaits, tc.wantEnd)
			}
			if tc.wantEnd && (end.GetWaitedMs() != 1000 || (end.GetFailed() != nil) != (tc.failed != nil)) {
				t.Fatalf("the end is %v; want 1000ms waited, failed: %v", end, tc.failed != nil)
			}
		})
	}
}

func TestDiskWaitNeedsNoReader(t *testing.T) {
	// Arrange: a run whose caller reads no events.
	d := &DiskWait{Now: time.Now}

	// Act, Assert: neither panics.
	d.Waiting(ramdisk.SeatWait{Why: seats.Full})
	d.Ended(nil)
}
