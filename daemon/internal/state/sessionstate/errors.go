package sessionstate

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// ErrSessionDeleted is returned when a session whose terminal is "deleted" is
// asked to come back. A deleted session REFUSES resurrection.
var ErrSessionDeleted = errors.New("wsm: session was deleted and refuses resurrection")

// ErrRemoteControlOn is returned by ParkSession for a workspace whose remote
// control is on: such a workspace needs a live shim for claude.ai to reach it,
// so it never parks (owner ruling, 2026-11-27).
var ErrRemoteControlOn = errors.New("wsm: the workspace's remote control is on, so it never parks")

// ErrParkOutsideParkSession is returned when a park is recorded through any
// write but ParkSession, the one entry that accepts only a workspace of the
// ordinary lifecycle.
var ErrParkOutsideParkSession = errors.New("wsm: a park is recorded only through ParkSession")

// ErrSessionIdentityMissing is returned when a session row is written with no
// host session identity. The identity is what Emacs correlates transcripts,
// health probes and fault windows against, and a row without one is not a
// session the host view can ever be composed from — so the write is REFUSED
// here rather than persisted to fail every later compose forever.
var ErrSessionIdentityMissing = errors.New("wsm: a session record carries no host session id")

// LeaseHeldError refuses an acquisition because the workspace's occupancy
// lease is already held. It carries the CURRENT holder so the caller can say
// who is in the way rather than retrying blindly.
type LeaseHeldError struct {
	// Workspace is the contended workspace.
	Workspace ids.WorkspaceID
	// Lease is the acquisition in force.
	Lease ids.LeaseID
	// Holder is the peer that holds it.
	Holder LeaseHolder
	// Policy is what that holder projects onto new submissions.
	Policy LeasePolicy
}

// Error implements error.
func (e *LeaseHeldError) Error() string {
	return fmt.Sprintf("wsm: workspace %s lease already held by %s (lease %s, policy %s)", e.Workspace, e.Holder, e.Lease, e.Policy)
}

// ServingError refuses an instance what only the workspace's serving daemon may
// do: giving up the serving ownership, so a bystander never gives away another
// daemon's workspace, and writing what a roster derived about it (writeServed).
type ServingError struct {
	// Workspace is the workspace whose ownership was contested.
	Workspace ids.WorkspaceID
	// Holder is the instance that actually serves it, empty when none does.
	Holder ids.InstanceID
	// Claimant is the instance that was refused.
	Claimant ids.InstanceID
}

// Error implements error.
func (e *ServingError) Error() string {
	if e.Holder == "" {
		return fmt.Sprintf("wsm: workspace %s is served by no instance; %s cannot release it", e.Workspace, e.Claimant)
	}
	return fmt.Sprintf("wsm: workspace %s is served by %s, not %s", e.Workspace, e.Holder, e.Claimant)
}

// String names a lease holder, for logs and refusals.
func (h LeaseHolder) String() string {
	switch h {
	case HolderMerge:
		return "merge"
	case HolderRestart:
		return "restart"
	case HolderDrain:
		return "drain"
	case HolderHibernate:
		return "hibernate"
	case HolderFinish:
		return "finish"
	default:
		return fmt.Sprintf("holder(%d)", int(h))
	}
}

// Valid reports whether the holder is one of the declared arms.
func (h LeaseHolder) Valid() bool { return h >= HolderMerge && h <= HolderFinish }

// OccupiesOpenOnly reports whether a holder's lease is refused on a finished
// workspace (ErrFinished): the holders that start or end the workspace's
// session, which a finished workspace never has again.
func (h LeaseHolder) OccupiesOpenOnly() bool { return h == HolderRestart || h == HolderFinish }

// String names a lease policy, for logs and refusals.
func (p LeasePolicy) String() string {
	switch p {
	case PolicyRefuse:
		return "refuse"
	case PolicyHold:
		return "hold"
	case PolicyParked:
		return "parked"
	default:
		return fmt.Sprintf("policy(%d)", int(p))
	}
}

// Valid reports whether the policy is one of the declared arms.
func (p LeasePolicy) Valid() bool { return p >= PolicyRefuse && p <= PolicyParked }
