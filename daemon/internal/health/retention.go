package health

import (
	"context"
	"time"

	"zettel/daemon/internal/clock"
	"zettel/daemon/internal/dlog"
)

// opRetainFaults is the operation the retention's passes are recorded under.
const opRetainFaults = "daemon.health.retain_faults"

// MomentaryRetention is how long a resolved MOMENTARY fault is kept. Nothing in
// the daemon reads one again: it is the record a person looks up when they ask
// what a bounce did to a session. Three days is how long the rest of what they
// would read beside it stands: a finished workspace (workspace.PurgeAge) and
// the newest copy of the state database (wsm.MigrationCopyRetention). The
// busiest ordinary day on record wrote 1,078 of them (2026-11-26), so about
// 3,000 stand at most.
//
// EVERY OTHER KIND IS KEPT for as long as its workspace is, and goes with it.
// `final_answer_unresolved` must be: wsm.DB.FaultRecorded asks whether one was
// EVER recorded for a turn, so dropping one would raise an old verdict afresh.
// The rest are about a thousand rows in three months, which cost nothing.
const MomentaryRetention = 3 * 24 * time.Hour

// The retention's schedule. It is a schedule, not a bound on any operation: the
// first pass waits out the boot's own traffic, and a daemon that lives on
// passes once a day.
const (
	retentionStartDelay = 5 * time.Minute
	retentionEvery      = 24 * time.Hour
)

// RetentionStore is the slice of the state client the retention needs.
type RetentionStore interface {
	// Promoted is closed once the handle writes (wsm.DB.Promoted).
	Promoted() <-chan struct{}
	// PruneResolvedFaults drops the resolved faults of kinds past an instant.
	PruneResolvedFaults(ctx context.Context, kinds []string, before time.Time) (int64, error)
}

// RetainFaults drops the momentary faults resolved more than MomentaryRetention
// ago, on its schedule, until ctx ends, and answers ctx.Err().
//
// ONLY A WRITING DAEMON DOES IT. A handover's successor runs its background
// loops while its handle is still read-only, so the schedule begins at the
// promotion latch and no pass ever asks a write of a read-only handle.
func RetainFaults(ctx context.Context, store RetentionStore, c clock.Clock, log dlog.Logger) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-store.Promoted():
	}
	return clock.Repeat(ctx, c, retentionStartDelay, retentionEvery, func(ctx context.Context) {
		before := c.Now().Add(-MomentaryRetention)
		fields := dlog.Context{"before": before}
		dropped, err := store.PruneResolvedFaults(ctx, MomentaryKinds(), before)
		fields["dropped"] = dropped
		if err != nil {
			// THE STORE RECORDED WHY, at the level it calls for (wsm's read and
			// write). This says what the pass had done by then.
			fields["cause"] = err.Error()
			log.Info(opRetainFaults, "the pass ended before it had dropped every momentary fault past its retention; the next pass drops the rest", fields)
			return
		}
		if dropped == 0 {
			log.Debug(opRetainFaults, "no momentary fault is past its retention", fields)
			return
		}
		log.Info(opRetainFaults, "dropped the momentary faults past their retention", fields)
	})
}
