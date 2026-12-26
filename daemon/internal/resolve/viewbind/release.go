package viewbind

import (
	"zettel/logging/logsite"

	"zettel/daemon/internal/callstack"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// A WORKSPACE ANOTHER DAEMON SERVES FOR GOOD IS RELEASED here
// (rollout.Deps.ReleaseWorkspace): every part of the daemon that accumulates
// for it, the view resolvers first among them, drops what it holds. Nothing
// brings a released workspace back.
//
// THE MARK COMES FIRST AND THE STATE GOES LAST. A page still on the
// workspace's strip keeps it exactly as it was, facts and all, until its
// stream ends; the state goes with the strip's last subscriber
// (publish.Topic.RetireWhenIdle).

// Released is the workspaces its owner was told to release, each with whether
// its state has gone yet. It is guarded by the owner's lock.
type Released map[ids.WorkspaceID]bool

// Mark records that WS was released. A workspace is handed over for good
// once, so one marked already is a defect: it is recorded on LOG as OP's, and
// Mark reports false, for the owner to change nothing.
func (r Released) Mark(log dlog.Logger, op string, ws ids.WorkspaceID) bool {
	if r.Marked(ws) {
		log.Error(op, "a workspace was released twice; the second release changed nothing",
			dlog.Context{"workspace_id": string(ws), "invariant_violation": "a workspace is handed over for good once"})
		return false
	}
	r[ws] = false
	return true
}

// Marked reports whether WS was released, its state gone or not.
func (r Released) Marked(ws ids.WorkspaceID) bool {
	_, marked := r[ws]
	return marked
}

// Drop records that WS's state is gone.
func (r Released) Drop(ws ids.WorkspaceID) { r[ws] = true }

// Dropped reports whether WS was released and its state is gone.
func (r Released) Dropped(ws ids.WorkspaceID) bool { return r[ws] }

// Refuses reports whether a change to WS from ORIGIN is refused. A session
// watcher's frame is refused from the mark on: its watcher was closed before
// the workspace was handed over. A fact of the daemon's own is taken for as
// long as the state stands.
func (r Released) Refuses(ws ids.WorkspaceID, origin Origin) bool {
	dropped, marked := r[ws]
	return dropped || marked && origin == FromWatcher
}

// Origin is where a change to a workspace's view comes from.
type Origin int

const (
	// FromDaemon is a fact the daemon states itself: a rename, a child's
	// standing, a timer. One can name any workspace the registry lists, a
	// released one included.
	FromDaemon Origin = iota
	// FromWatcher is a frame of the workspace's session watcher. None can
	// follow a release: the handover closes the watcher, joining what it had
	// in flight, before it hands the workspace over.
	FromWatcher
)

// LateArrival is one resolver's records of the changes it refused for a
// workspace it had released.
type LateArrival struct {
	// Operation is the operation the records carry.
	Operation string
	// Fact is the DEBUG record's message, for a fact of the daemon's own.
	Fact logsite.Message
	// Frame is the ERROR record's message, for a watcher's frame.
	Frame logsite.Message
}

// Record records that CHANGE, an operation from ORIGIN, was refused for WS. It
// goes to the global sink, since the workspace's own was dropped with it.
func (l LateArrival) Record(surfaces dlog.Surfaces, ws ids.WorkspaceID, change string, origin Origin) {
	fields := dlog.Context{"workspace_id": string(ws), "change": change}
	if origin == FromDaemon {
		surfaces.Global().Log(dlog.LevelDebug, l.Operation, l.Fact, fields)
		return
	}
	fields["source"] = callstack.Outward(1)
	fields["invariant_violation"] = "a released workspace's session watcher is closed"
	surfaces.Global().Log(dlog.LevelError, l.Operation, l.Frame, fields)
}
