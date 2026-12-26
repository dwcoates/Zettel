package mergestate

import (
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/ids"
)

// MergeQueuePause is one repository's standing pause
// (frontend.v1.RosterOpenRowSpaceMergeQueuePaused): when it began, who asked for it,
// whether it was a hard stop, and whether it was made to land a change.
type MergeQueuePause struct {
	// At is when the queue was paused. Zero for a pause recorded before its
	// record was kept (layout 83).
	At time.Time
	// By is who asked for the pause.
	By MergeQueuePauser
	// Hard reports a hard stop (zettel.v1.UpdateMergeQueuePause.hard).
	Hard bool
	// ToLand reports a pause made to land a change
	// (zettel.v1.UpdateMergeQueuePause.to_land): the only pause the queue
	// bypass holder's end-of-turn let-through lifts. Any other pause -- one
	// the owner asked for, one the host's fault made -- stands until it is
	// resumed. False for a pause written before layout 137.
	ToLand bool
}

// Validate refuses a pause record a writer must never write: one with no
// instant, no pauser, or a workspace pauser with no name. Only a row written
// before layout 83 reads back unrecorded.
func (p MergeQueuePause) Validate() error {
	if p.At.IsZero() {
		return errors.New("wsm: a merge queue pause names no instant")
	}
	switch p.By.Kind {
	case MergeQueuePauserUser:
		return nil
	case MergeQueuePauserWorkspace:
		if p.By.Name == "" || p.By.Workspace == "" {
			return errors.New("wsm: a merge queue pause by a workspace names no workspace")
		}
		return nil
	case MergeQueuePauserHost:
		if p.By.Cause == "" {
			return errors.New("wsm: a merge queue pause for a fault of the host names no cause")
		}
		if p.ToLand {
			return errors.New("wsm: a merge queue pause for a fault of the host is never made to land a change")
		}
		return nil
	}
	return fmt.Errorf("wsm: a merge queue pause names undeclared pauser kind %d", int(p.By.Kind))
}

// MergeQueuePauser is who paused a queue.
type MergeQueuePauser struct {
	Kind MergeQueuePauserKind
	// Name is the pausing workspace's name as it stood when it paused the
	// queue; empty for any other kind.
	Name string
	// Workspace is the pausing workspace's id; empty for any other kind, and
	// for a pause written before layout 131.
	Workspace ids.WorkspaceID
	// Cause is what the host could not do, for a host pause; empty for any
	// other kind.
	Cause string
}

// MergeQueuePauserKind is which kind of asker paused a queue.
type MergeQueuePauserKind int

// The pauser kinds. The zero value is a pause whose asker was not recorded:
// one written before layout 83.
const (
	// MergeQueuePauserUnrecorded is a pause recorded before its asker was.
	MergeQueuePauserUnrecorded MergeQueuePauserKind = iota
	// MergeQueuePauserUser is the user, from the editor or the webapp.
	MergeQueuePauserUser
	// MergeQueuePauserWorkspace is a workspace's agent.
	MergeQueuePauserWorkspace
	// MergeQueuePauserHost is the daemon itself, holding the queue on a fault
	// of the host: a test gate whose runner could not be built or started.
	MergeQueuePauserHost
)

// String names the kind as the log and the paused_by column do; a pause
// whose asker was not recorded is "unrecorded".
func (k MergeQueuePauserKind) String() string {
	if k == MergeQueuePauserUnrecorded {
		return "unrecorded"
	}
	return k.Column()
}

// Column is the kind's paused_by value.
func (k MergeQueuePauserKind) Column() string {
	switch k {
	case MergeQueuePauserUser:
		return "user"
	case MergeQueuePauserWorkspace:
		return "workspace"
	case MergeQueuePauserHost:
		return "host"
	}
	panic(fmt.Sprintf("wsm: merge queue pauser kind %d has no column value", int(k)))
}
