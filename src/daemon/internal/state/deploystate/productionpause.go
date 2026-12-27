package deploystate

import (
	"errors"
	"time"
)

// ProductionPause is one repository's production-check standing.
type ProductionPause struct {
	// Paused reports whether the checks are paused; Since is when the pause
	// began, zero when not paused.
	Paused bool
	Since  time.Time
}

// ProductionOwing is what OweProductionCheck did with the span a landing
// closed.
type ProductionOwing string

// The owings.
const (
	// ProductionSpanOwed is a span owed to the lead.
	ProductionSpanOwed ProductionOwing = "owed"
	// ProductionSpanEmpty is no span: the landing began where the last span
	// ended (overlapping landings), or no earlier deploy is known to start
	// from.
	ProductionSpanEmpty ProductionOwing = "empty"
	// ProductionSpanPaused is a span that ended while the checks were
	// paused, skipped.
	ProductionSpanPaused ProductionOwing = "paused"
	// ProductionSpanBeganInPause is the span the first landing after a resume
	// closed, which began during the pause, skipped.
	ProductionSpanBeganInPause ProductionOwing = "began_in_pause"
)

// ErrProductionPaused refuses a pause of checks already paused.
var ErrProductionPaused = errors.New("wsm: the repository's production checks are already paused")

// ErrProductionNotPaused refuses a resume of checks that are not paused.
var ErrProductionNotPaused = errors.New("wsm: the repository's production checks are not paused")
