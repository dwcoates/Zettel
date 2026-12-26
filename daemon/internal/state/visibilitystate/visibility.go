package visibilitystate

import (
	"time"
)

// Withholding is whether, and why, the editor's tab bar withholds an open
// workspace's tab. It is THE ONE STATEMENT of a workspace's visibility: the
// roster's tab bar draws it, and the daemon decides from it which workspaces
// run (Runs), so what the user sees and what the daemon runs cannot disagree.
type Withholding int

const (
	// Drawn is a workspace the tab bar draws.
	Drawn Withholding = iota
	// WithheldBacklogged is a workspace the user hid (SetWorkspaceBacklogged).
	WithheldBacklogged
	// WithheldCollapsed is a workspace whose repository section or
	// subsection is collapsed.
	WithheldCollapsed
)

// String names the withholding for the records.
func (w Withholding) String() string {
	switch w {
	case Drawn:
		return "drawn"
	case WithheldBacklogged:
		return "backlogged"
	case WithheldCollapsed:
		return "collapsed"
	default:
		return "unknown"
	}
}

// ShimHold is until when a workspace's resource allocation holds its IDLE
// shim up: the shim half of workspace resource allocation (owner rulings,
// 2026-11-24), which the roster derives beside the page verdict and the cache
// keeper parks by. A busy session is never parked by it; it says only how
// long an idle one waits. The zero value holds nothing: an idle session is
// parked at once.
type ShimHold struct {
	// Indefinite holds the shim up for as long as what decided it stands (the
	// selection, work, a lead, a queue-bypass holder, a one-shot); the
	// roster reports the change that ends it.
	Indefinite bool
	// Until holds the shim up before this instant, when Indefinite is not
	// set; zero holds nothing.
	Until time.Time
}

// HoldsAt reports whether the hold keeps an idle shim up at NOW.
func (h ShimHold) HoldsAt(now time.Time) bool {
	return h.Indefinite || now.Before(h.Until)
}
