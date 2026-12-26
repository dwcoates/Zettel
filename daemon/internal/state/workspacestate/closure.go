package workspacestate

import (
	"time"
)

// FinishCause says who finished a workspace.
type FinishCause string

// The causes a finish can have. A closed set: a stored value outside it is a
// corrupt row.
const (
	// FinishByUser is the user's own gesture: FinishWorkspace from the editor.
	FinishByUser FinishCause = "user"
	// FinishByAgent is an agent's request, through the agent API.
	FinishByAgent FinishCause = "agent"
	// FinishByMerge is the merge that landed the workspace.
	FinishByMerge FinishCause = "merge"
	// FinishByDaemon is the daemon itself, unasked: the workspace's directory
	// was gone, every pull request it owned merged, or the merge a hidden merge
	// workspace existed to run ended without landing.
	FinishByDaemon FinishCause = "daemon"
)

// Valid reports whether a cause is one of the declared ones.
func (c FinishCause) Valid() bool {
	switch c {
	case FinishByUser, FinishByAgent, FinishByMerge, FinishByDaemon:
		return true
	}
	return false
}

// IsGesture reports whether a finish is someone's ASK (the user's or an
// agent's) rather than the daemon recording what already happened (a merge
// landed, a directory vanished). Only an ask is refused by the family rules
// (family.go).
func (c FinishCause) IsGesture() bool {
	return c == FinishByUser || c == FinishByAgent
}

// FinishOutcome says how a finished workspace's work ended
// (zettel.v1.FinishWorkspaceRequest.outcome).
type FinishOutcome string

// The outcomes a finish records.
const (
	// OutcomeLanded is work that landed: its merge, or every pull request the
	// workspace owned merged.
	OutcomeLanded FinishOutcome = "landed"
	// OutcomeDelivered is work that ended with nothing to land.
	OutcomeDelivered FinishOutcome = "delivered"
	// OutcomeAbandoned is work that was given up.
	OutcomeAbandoned FinishOutcome = "abandoned"
	// OutcomeUnrecorded is a finish record read back with no outcome: one made
	// before the daemon recorded outcomes (finishOutcomeDDL). It is only ever
	// read, never written.
	OutcomeUnrecorded FinishOutcome = ""
)

// Stored reports whether O is an outcome a finish writes: never
// OutcomeUnrecorded, which only a record read back carries.
func (o FinishOutcome) Stored() bool {
	switch o {
	case OutcomeLanded, OutcomeDelivered, OutcomeAbandoned:
		return true
	}
	return false
}

// Requestable reports whether O is an outcome a standing finish request may
// carry: a landing waits in its merge queue, never as a standing request.
func (o FinishOutcome) Requestable() bool {
	return o == OutcomeDelivered || o == OutcomeAbandoned
}

// String names the outcome in a record or a notice.
func (o FinishOutcome) String() string {
	if o == OutcomeUnrecorded {
		return "unrecorded"
	}
	return string(o)
}

// Finish is a finished workspace's finish record.
type Finish struct {
	// At is when the workspace finished.
	At time.Time
	// By is who finished it.
	By FinishCause
	// Outcome is how its work ended: told with the finish edge to the
	// workspace's followers (wsedges), and stored with the record, so a find
	// answers it. A record read back from before it was stored is
	// OutcomeUnrecorded.
	Outcome FinishOutcome
}
