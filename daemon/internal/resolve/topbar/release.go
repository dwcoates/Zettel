package topbar

import (
	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/viewbind"
)

// ReleaseWorkspace implements Resolver. The accumulation, the topic and the
// keep-alive go with the strip's last subscriber, at once when it has none;
// until then the strip is drawn as it was. Nothing of it stays: a reader that
// asks after a released workspace (a panel, a merge's check of its context) is
// answered as for one whose session never started.
func (r *resolver) ReleaseWorkspace(ws ids.WorkspaceID) {
	const op = "daemon.topbar.release_workspace"
	r.mu.Lock()
	if !r.released.Mark(r.log.Global(), op, ws) {
		r.mu.Unlock()
		return
	}
	topic := r.topicLocked(ws)
	r.mu.Unlock()
	topic.RetireWhenIdle(func() { r.dropReleased(ws) })
}

// dropReleased drops everything the topbar holds for the released WS, once its
// topic has retired.
func (r *resolver) dropReleased(ws ids.WorkspaceID) {
	r.mu.Lock()
	_, held := r.states[ws]
	delete(r.states, ws)
	delete(r.topics, ws)
	delete(r.keepalives, ws)
	r.released.Drop(ws)
	r.mu.Unlock()
	r.log.Global().Info("daemon.topbar.release_workspace", "dropped a workspace's topbar; another daemon serves the workspace for good",
		dlog.Context{"workspace_id": string(ws), "held": held})
}

// recordLate records a change refused because WS was released.
func (r *resolver) recordLate(ws ids.WorkspaceID, change string, origin viewbind.Origin) {
	viewbind.LateArrival{
		Operation: "daemon.topbar.released_workspace",
		Fact:      logsite.Msg("a fact named a workspace another daemon serves for good; the topbar holds nothing for it and took nothing"),
		Frame:     logsite.Msg("a session watcher's frame reached the topbar of a workspace that was handed over for good; it was drawn nowhere"),
	}.Record(r.log, ws, change, origin)
}
