package viewbind

import (
	"sync"

	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// Binding is one workspace's log sink as a view resolver holds it. It is part
// of the workspace's accumulation, guarded by the resolver's lock.
type Binding struct {
	// Dir is the workspace's directory, bound at registration or resolved
	// through the registry at the first meeting (Binder.Settle).
	Dir string
	// Log is the workspace's logger, nil until its directory is bound.
	Log dlog.Logger
	// Central says Log writes to the central log, naming the workspace, because
	// its directory is gone.
	Central bool
	// violated records that this never-bound workspace was already recorded at
	// ERROR, so the violation is stated once per workspace.
	violated bool
}

// Logger is the workspace's logger, or the global sink naming WS for one whose
// directory was never bound. It reads nothing but the binding, so it is called
// wherever a record is written, under the resolver's lock.
func (b *Binding) Logger(surfaces dlog.Surfaces, ws ids.WorkspaceID) dlog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return surfaces.Global().With(dlog.Context{"workspace_id": string(ws)})
}

// Bind binds the workspace to its own sink LOG, of its directory DIR.
func (b *Binding) Bind(dir string, log dlog.Logger) {
	b.Dir, b.Log, b.Central = dir, log, false
}

// LogsCentrally reports whether the workspace's records go to the central log,
// so a change made to every workspace at once is written there once for all of
// them.
func (b *Binding) LogsCentrally() bool { return b.Log == nil || b.Central }

// Binder settles the log sink of a workspace a view resolver meets before it
// was bound, THROUGH THE REGISTRY AND NEVER UNDER THE RESOLVER'S LOCK. The
// registry is the state database, and opening a sink reads it again and opens
// files; every workspace's view waits on the one lock, so held across them it
// held up every view for as long as one read queued for the database.
type Binder struct {
	// Lock is the resolver's lock, the one its Bindings are guarded by.
	Lock sync.Locker
	// Surfaces are the resolver's, which keep a record back while Lock is held
	// (lockwatch.TimedMutex.HoldBack).
	Surfaces dlog.Surfaces
	// Registry answers a workspace's directory; nil resolves none.
	Registry Registry
	// Operation and Bound are the record of a workspace bound this way.
	Operation string
	Bound     logsite.Message
	// Violation is the statement of a workspace the registry cannot answer.
	Violation Violation
}

// Settle settles the sink of WS, which has none bound: it is bound, or its
// violation recorded, when Settle returns. BINDING finds the workspace's
// binding in the resolver's accumulation, under the lock.
//
// THE CALLER HOLDS THE LOCK, AND SETTLE RELEASES IT while it resolves, holding
// it again when it returns. So whatever the caller read under the lock before
// the call may have changed, and BINDING is asked only after: the workspace may
// have been bound, or released, in between.
//
// It returns only once the sink is settled, so a source that states two facts
// one after the other has the first applied before it can state the second.
//
// A workspace the registry cannot answer is an invariant violation, since every
// workspace is bound at registration or listed there: it is recorded at ERROR
// once, on the global sink, and the workspace is served on that sink
// (Binding.Logger). The registry is asked again at its next change.
func (b Binder) Settle(ws ids.WorkspaceID, binding func() *Binding) {
	resolved, cause := b.resolveUnlocked(ws)
	bound := binding()
	switch {
	case bound.Log != nil:
	case cause == nil:
		bound.Dir, bound.Log, bound.Central = resolved.Dir, resolved.Log, resolved.Central
		bound.Log.Log(dlog.LevelInfo, b.Operation, b.Bound, dlog.Context{"workspace_dir": bound.Dir})
	case !bound.violated:
		bound.violated = true
		b.Violation.Record(b.Surfaces, ws, cause)
	}
}

// resolveUnlocked is Resolve with the lock released, and held again however it
// ends: a panic unwinds through callers that release the lock they took.
func (b Binder) resolveUnlocked(ws ids.WorkspaceID) (Binding, error) {
	b.Lock.Unlock()
	defer b.Lock.Lock()
	return Resolve(b.Surfaces, b.Registry, ws)
}
