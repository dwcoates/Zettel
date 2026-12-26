// Package wsm is the daemon's state client: the sole owner of the durable
// fact inventory and of the occupancy lease's policy metadata.
//
// It holds no orchestration logic. Peers call it; it calls only the database.
// See docs/overhaul/daemon.md decision 3 "WSM, THE STATE CLIENT" and
// ARCHITECTURE.md "wsm (internal/wsm)".
package wsm

import (
	"zettel/daemon/internal/ids"
)

// The identity newtypes are aliases of internal/ids, the leaf that holds one
// spelling of each. Aliasing rather than redeclaring is what lets feedid —
// which sits below wsm and may not import it — name the same types.
type (
	// WorkspaceID is the daemon-minted, opaque workspace identity.
	WorkspaceID = ids.WorkspaceID
	// RepoID is the daemon-minted repository identity.
	RepoID = ids.RepoID
	// InstanceID identifies one daemon process.
	InstanceID = ids.InstanceID
	// LeaseID identifies one acquisition of a workspace's occupancy lease.
	LeaseID = ids.LeaseID
	// TurnID is the daemon-minted turn identity.
	TurnID = ids.TurnID
	// TaskID identifies one user task.
	TaskID = ids.TaskID
	// SubsectionID identifies one repository subsection.
	SubsectionID = ids.SubsectionID
	// FaultID identifies one recorded fault.
	FaultID = ids.FaultID
	// ProcessIdentity names one process across pid reuse.
	ProcessIdentity = ids.ProcessIdentity
)

// MergeLeftAheadDidNotLand is the removal cause of a merge whose merge ahead
// left the queue without landing. The store removes an entry for it only while
// the entry still records that (AheadFailed), else ErrMergeAheadReturned.
const MergeLeftAheadDidNotLand = "ahead_did_not_land"
