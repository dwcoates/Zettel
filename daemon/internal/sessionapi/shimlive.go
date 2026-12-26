package sessionapi

import (
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// ShimLive is the shim's own statement of work live in it, as this watcher
// holds it.
type ShimLive struct {
	// Turn is the turn in flight the shim named; nil when it named none.
	Turn *ids.TurnID
	// LiveWork is how many detached items the shim named live.
	LiveWork int
	// VendorBusy is whether the shim stated its vendor busy. A statement from
	// a shim whose contract predates SESSION_CONTRACT_VENDOR_ACTIVITY_LEVEL
	// names no activity, and its vendor is read as idle.
	VendorBusy bool
	// KeepaliveAlone is whether the shim named an unanswered keep-alive as all
	// that is live in it: no turn, no detached work, nothing else of the
	// vendor's.
	KeepaliveAlone bool
	// At is when this watcher took the statement.
	At time.Time
	// Source names the statement: a stand-down refusal, or a re-announcement.
	Source string
}

// Context is the statement's record fields.
func (s ShimLive) Context() dlog.Context {
	return dlog.Context{
		"shim_turn_in_flight": ids.Optional(s.Turn), "shim_live_work": s.LiveWork,
		"shim_vendor_busy": s.VendorBusy, "shim_source": s.Source,
	}
}
