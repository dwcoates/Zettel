package sessionstate

import (
	"time"
)

// CacheLapse is a backlogged workspace's projected cache lapse.
type CacheLapse struct {
	// LapsesAt is when the cache lapses. At or before now, it is cold.
	LapsesAt time.Time
	// GatedTokens is the context a resume after the lapse re-reads when the
	// cold gate will ask for it; nil when the context is under the gate's
	// floor and the resume continues without asking.
	GatedTokens *uint64
}

// Lapsed reports whether the cache has lapsed at NOW.
func (l CacheLapse) Lapsed(now time.Time) bool {
	return !now.Before(l.LapsesAt)
}
