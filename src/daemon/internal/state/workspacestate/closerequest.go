package workspacestate

import (
	"time"
)

// FinishRequest is a workspace's STANDING FINISH REQUEST: the daemon finishes
// the workspace as By, with Outcome, once nothing blocks the finish, unless it
// is withdrawn first. The columns keep the names an earlier build gave them
// (close_requested_at, close_requested_by), which the build serving beside
// this one during a handover still reads.
type FinishRequest struct {
	// At is when the request was registered.
	At time.Time
	// By is who asked, and the cause the finish it carries out records: the
	// user or an agent.
	By FinishCause
	// Outcome is how the work ended, recorded by the finish it carries out:
	// delivered or abandoned. A landing never stands as a request; it waits
	// in its merge queue.
	Outcome FinishOutcome
	// Children is the family rule the finish it carries out applies
	// (ChildrenPolicy): what it waits on, and whether it de-parents the
	// workspace's open children when it is carried out.
	Children ChildrenPolicy
}
