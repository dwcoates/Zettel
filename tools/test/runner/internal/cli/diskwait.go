package cli

import (
	"time"

	"zettel/testrun/internal/events"
	"zettel/testrun/internal/ramdisk"
)

// DiskWait states a run's wait for its RAM disk on the run's events, from
// before anything else of the run is stated: without it a run that waited for
// minutes looked the same as one that hung (2026-12-23).
type DiskWait struct {
	// Events is the run's stream.
	Events *events.Emitter
	// Now is the clock the wait is timed by.
	Now   func() time.Time
	since time.Time
}

// Waiting states what the run waits for (ramdisk.Manager.Waiting).
func (d *DiskWait) Waiting(w ramdisk.SeatWait) {
	if d.since.IsZero() {
		d.since = d.Now()
	}
	d.Events.WaitingForRAMDisk(w)
}

// Ended states that the wait is over, with the run on its RAM disk or, because
// of failed, on the host's own. A run that never waited states nothing.
func (d *DiskWait) Ended(failed error) {
	if d.since.IsZero() {
		return
	}
	d.Events.RAMDiskWaitEnded(d.Now().Sub(d.since), failed)
}
