package sessionstate

import (
	"errors"
	"time"

	idspkg "zettel/daemon/internal/ids"
)

// ErrQueueBypassHeld refuses a take while another workspace of the same
// repository holds the mode. The error wraps it beside the holder's id.
var ErrQueueBypassHeld = errors.New("wsm: another workspace of the repository holds the queue bypass mode")

// QueueBypass is one workspace's standing toward its repository's queue
// bypass mode.
type QueueBypass struct {
	// Holds reports that this workspace holds the mode.
	Holds bool
	// HeldBy is the workspace holding the mode when it is another one of the
	// same repository; empty when the mode is free or this workspace holds it.
	HeldBy idspkg.WorkspaceID
	// RepoID is the workspace's repository, whose queue the mode stops.
	RepoID idspkg.RepoID
	// ParkedVendorSessionID is the conversation the workspace is not running,
	// kept for the next switch; empty when it has none yet.
	ParkedVendorSessionID string
	// ParkedClockAt is when the parked conversation's cache was last written;
	// nil when it never was or none is parked.
	ParkedClockAt *time.Time
	// ParkedCold reports the parked conversation's cache known lapsed.
	ParkedCold bool
}
