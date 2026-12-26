package sidebar

import (
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// EVERY WORKSPACE'S LOG SINK IS RESOLVED BEFORE THE ROSTER'S LOCK IS TAKEN TO
// APPLY A BATCH, and only looked up under it (logFor). Resolving one reads the
// state database and opens files, and every reader and every change of the
// roster waits on the one lock, so a render that resolved a sink held them all
// for as long as that read queued for the database.
//
// A workspace is known by its registry record alone, so the changes that carry
// records (mutation.records) are the ones that can bring a sink to resolve, and
// the leader of a combined commit resolves them for its whole batch: neither
// the caller of a posted change, who may hold a lock of its own, nor the render
// waits for one.

// sink is one workspace's resolved log sink.
type sink struct {
	log dlog.Logger
	// dir is the directory it was resolved for.
	dir string
	// central says the directory could host no sink of its own, so log is the
	// central one naming the workspace.
	central bool
}

// sinkKey names what a sink is resolved for. One batch may name a workspace at
// two directories, the one a registry in it moves the workspace to and the one
// it leaves, and each has its own sink.
type sinkKey struct {
	ws  ids.WorkspaceID
	dir string
}

func sinkKeyOf(rec *workspacestate.Workspace) sinkKey { return sinkKey{ws: rec.ID, dir: rec.Dir} }

// standsFor reports whether S need not be resolved again for REC.
//
// AN OPEN WORKSPACE'S CENTRAL FALLBACK DOES NOT STAND, since its worktree may
// be recreated and its own sink then resolves; a finished one's directory does
// not come back.
func (s sink) standsFor(rec *workspacestate.Workspace) bool {
	return s.log != nil && s.dir == rec.Dir && (!s.central || rec.Finished)
}

// resolveSinks answers the log sink of every workspace BATCH names: of each
// record it installs, and of each workspace a scoped change of it is about. A
// sink the roster holds is answered as it stands (standsFor), and every other
// is resolved here, off the roster's lock. The caller leads the batch.
//
// AN OPEN WORKSPACE ON THE CENTRAL SINK IS TRIED AGAIN ONLY HERE, when a change
// names it or a registry is installed. If its directory comes back with no
// change to the workspace, its records stay central until the next of either.
func (r *resolver) resolveSinks(batch []*mutation) map[sinkKey]sink {
	sinks := map[sinkKey]sink{}
	unresolved := map[sinkKey]struct{}{}
	r.mu.Lock()
	name := func(rec *workspacestate.Workspace) {
		if k, ok := r.state.kept[rec.ID]; ok && k.sink.standsFor(rec) {
			sinks[sinkKeyOf(rec)] = k.sink
			return
		}
		unresolved[sinkKeyOf(rec)] = struct{}{}
	}
	for _, m := range batch {
		for i := range m.records {
			name(&m.records[i])
		}
		if !m.scoped {
			continue
		}
		// One the batch itself installs first is among its records.
		if rec, ok := r.state.record(m.ws); ok {
			name(rec)
		}
	}
	r.mu.Unlock()
	for key := range unresolved {
		sinks[key] = r.resolveSink(key.ws, key.dir)
	}
	return sinks
}

// resolveSink resolves the sink of WS at DIR.
//
// A REGISTERED WORKSPACE WHOSE DIRECTORY CANNOT HOST A SINK IS ORDINARY: a
// landed workspace keeps its registry row after its worktree is reaped, and
// the roster renders it on. Its records go to the central sink naming it
// (dlog.Surfaces.WorkspaceOrCentral, the surface for callers that render
// every workspace the registry holds), and nothing about it is a violation.
func (r *resolver) resolveSink(ws ids.WorkspaceID, dir string) sink {
	log, err := r.log.Workspace(dir)
	if err != nil {
		log = r.log.WorkspaceOrCentral(dir)
	}
	return sink{log: log.With(dlog.Context{"workspace_id": string(ws)}), dir: dir, central: err != nil}
}

// installSinks keeps, of the SINKS resolved for M's batch, those of the
// workspaces M names, just before M is applied: a registry the same batch
// installed before M forgets what was kept for a workspace it does not carry
// (forgetNuked), which M may bring back. A scoped change's workspace is taken at
// the directory of the record in force as M is applied. Caller holds mu.
func (r *resolver) installSinks(m *mutation, sinks map[sinkKey]sink) {
	for i := range m.records {
		r.state.keptOf(m.records[i].ID).sink = sinks[sinkKeyOf(&m.records[i])]
	}
	rec, ok := r.state.record(m.ws)
	if !m.scoped || !ok {
		return
	}
	if s, ok := sinks[sinkKeyOf(rec)]; ok {
		r.state.keptOf(m.ws).sink = s
	}
}

// logFor answers the logger a workspace-scoped record goes to: the sink kept
// for the workspace, the directory's of the newest registry that named it. It
// resolves nothing, so it is called wherever a render writes a record. Caller
// holds mu.
//
// A WORKSPACE WITH NO SINK IS AN INVARIANT VIOLATION, recorded as one on the
// global sink rather than written there by default: a fact named a workspace
// the registry does not carry, or a registry was installed without its records
// (mutation.records).
func (r *resolver) logFor(ws ids.WorkspaceID) dlog.Logger {
	if _, ok := r.state.record(ws); !ok {
		return r.log.Global().With(dlog.Context{
			"workspace_id":        string(ws),
			"invariant_violation": "roster fact for a workspace the registry does not carry",
			"remediation":         "install the registry before routing the workspace's frames",
		})
	}
	if log := r.state.keptOf(ws).sink.log; log != nil {
		return log
	}
	return r.log.Global().With(dlog.Context{
		"workspace_id":        string(ws),
		"invariant_violation": "the registry was installed without resolving the workspace's log sink",
		"remediation":         "carry the records the change installs on its mutation (mutation.records)",
	})
}
