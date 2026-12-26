package deploystate

import (
	"time"
)

// DrainSchedule is the deploy tooling's drain-and-exit control: at most one is
// in force at a time.
type DrainSchedule struct {
	// Reason is why the daemon is draining, from zettel.v1.DrainReason.
	Reason string
	// Deadline is when the daemon exits regardless of outstanding work.
	Deadline time.Time
	// SetAt is when the schedule was put in force.
	SetAt time.Time
}
