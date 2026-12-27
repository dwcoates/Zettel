package hostapi

import (
	"time"
)

// Claim is what a claim came to: the newest held banner's target, or none.
type Claim struct {
	// Held is whether a banner was held.
	Held bool
	// Target is the newest held banner's workspace. Zero unless Held.
	Target Target
	// MadeAt is when that banner was made. Zero unless Held.
	MadeAt time.Time
	// LastChoice is when the user last chose a workspace here (Forget), zero
	// when they have not. Several daemons hold banners during a handover, and
	// a banner made before the user's latest choice on ANY of them steers
	// nothing, so the claim that spans them needs it (server.focusClaim).
	LastChoice time.Time
}
