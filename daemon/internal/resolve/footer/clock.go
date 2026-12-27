package footer

import (
	"context"
	"time"

	"zettel/logging/clock"
)

// Clock is the resolver's whole dependency on time. It exists because the R1
// dwell — the one-shot successor push that retires a momentary status — is a
// DAEMON-SIDE timer, and a test that waited on the real one would be waiting
// on wall-clock rather than on a fact. It is the daemon's one scheduling
// clock (clock.Scheduler), which clocktest.Fake drives in tests.
type Clock interface {
	clock.Scheduler
	// WithTimeout bounds the turn record's state and history calls
	// (turnrecord.go).
	WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// Timer is one scheduled dwell.
type Timer = clock.Callback

// SystemClock is the production Clock: the real one.
type SystemClock = clock.System
