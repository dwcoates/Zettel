package noticestate

import (
	"errors"
	"time"

	"zettel/daemon/internal/ids"
)

// GatherID is a gather's daemon-minted identity.
type GatherID string

// NewGatherID mints a gather identity.
func NewGatherID() GatherID { return GatherID(ids.Mint()) }

// GatherTrigger is what sent a gather's first update. ITS SPELLINGS ARE
// DURABLE.
type GatherTrigger string

// The triggers.
const (
	// GatherAllResolved is every target resolved: the latch.
	GatherAllResolved GatherTrigger = "all_resolved"
	// GatherTimedOut is the deadline passing first.
	GatherTimedOut GatherTrigger = "timed_out"
)

// GatherResolutionKind is how a target resolved. ITS SPELLINGS ARE DURABLE.
type GatherResolutionKind string

// The resolutions.
const (
	// GatherAnswered is the target's turn ending on a final response.
	GatherAnswered GatherResolutionKind = "answered"
	// GatherClosed is the target closing, or being forgotten, unanswered.
	GatherClosed GatherResolutionKind = "closed"
)

// Gather is one gather and its targets, in the order the caller named them.
type Gather struct {
	ID GatherID
	// Caller is the workspace the gather prompts on behalf of, with its name
	// and dir as they stood when the gather was made.
	Caller     ids.WorkspaceID
	CallerName string
	CallerDir  string
	// Key is the request's idempotency key: one gather per key.
	Key        string
	PromptText string
	CreatedAt  time.Time
	DeadlineAt time.Time
	// FirstTold is the first update, nil until it is told.
	FirstTold *GatherFirstTold
	Targets   []GatherTarget
}

// GatherFirstTold is when a gather's first update was told, and what sent it.
type GatherFirstTold struct {
	At      time.Time
	Trigger GatherTrigger
}

// GatherTarget is one accepted target.
type GatherTarget struct {
	Workspace ids.WorkspaceID
	// Name and Dir are the workspace's as they stood when the gather was made.
	Name string
	Dir  string
	// Turn is the turn the prompt was minted as; SucceedingTurn follows it to
	// the turn that now carries it.
	Turn ids.TurnID
	// Resolution is how the target resolved, nil while it is outstanding.
	Resolution *GatherResolution
	// ToldAt is when the caller was told the resolution: in the first update,
	// or in its own later notice. Nil while untold.
	ToldAt *time.Time
}

// GatherResolution is how and when a target resolved.
type GatherResolution struct {
	Kind GatherResolutionKind
	At   time.Time
	// Text is the answer's markdown, set exactly when Kind is GatherAnswered.
	Text string
}

// Outstanding reports whether the target has not resolved.
func (t GatherTarget) Outstanding() bool { return t.Resolution == nil }

// Settled reports whether nothing more is owed about the gather: its first
// update was told and so was every target's resolution.
func (g Gather) Settled() bool {
	if g.FirstTold == nil {
		return false
	}
	for _, t := range g.Targets {
		if t.ToldAt == nil {
			return false
		}
	}
	return true
}

// AllResolved reports whether every target resolved.
func (g Gather) AllResolved() bool {
	for _, t := range g.Targets {
		if t.Outstanding() {
			return false
		}
	}
	return true
}

// ErrDuplicateGather is a gather whose idempotency key another gather holds.
var ErrDuplicateGather = errors.New("wsm: a gather already holds this idempotency key")
