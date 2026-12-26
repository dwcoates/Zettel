package footer

import (
	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/viewbind"
)

// ReleaseWorkspace implements Resolver. The accumulation, the topic and the
// keep-alive go with the strip's last subscriber, at once when it has none;
// until then the strip is drawn as it was.
//
// WHAT THE ROSTER READS STAYS: this daemon still lists the workspace, on the
// status its strip last showed (remnantLocked), until it exits.
func (r *resolver) ReleaseWorkspace(ws ids.WorkspaceID) {
	const op = "daemon.footer.release_workspace"
	r.mu.Lock()
	if !r.released.Mark(r.log.Global(), op, ws) {
		r.mu.Unlock()
		return
	}
	topic := r.topicLocked(ws)
	r.mu.Unlock()
	topic.RetireWhenIdle(func() { r.dropReleased(ws) })
}

// dropReleased drops what the footer holds for the released WS, once its topic
// has retired.
func (r *resolver) dropReleased(ws ids.WorkspaceID) {
	r.mu.Lock()
	s, held := r.states[ws]
	if held {
		s.stopTimers()
		r.remnants[ws] = r.remnantLocked(ws, s)
		delete(r.states, ws)
	}
	delete(r.topics, ws)
	delete(r.keepalives, ws)
	r.released.Drop(ws)
	r.mu.Unlock()
	r.log.Global().Info("daemon.footer.release_workspace", "dropped a workspace's footer; another daemon serves the workspace for good",
		dlog.Context{"workspace_id": string(ws), "held": held})
}

// remnantLocked is what the roster reads of a released workspace, as its strip
// last showed it, resolved now for a strip that published nothing: its status,
// its session's status beneath a merge, its turn clock and its merge's start,
// and the counts of its work, which another workspace's merge waiting on it
// still draws (awaitingFree). Each is a few words, whatever the conversation's length. Called under r.mu.
func (r *resolver) remnantLocked(ws ids.WorkspaceID, s *wsState) *wsState {
	log := s.log
	if log == nil {
		log = r.log.Global().With(dlog.Context{"workspace_id": string(ws)})
	}
	quiet := dlog.WithoutDebug(log)
	kept := newWSState()
	kept.id, kept.dir, kept.log = s.id, s.dir, s.log
	if kept.published = s.published; kept.published == nil {
		kept.published = r.status(s, quiet)
	}
	if kept.publishedSession = s.publishedSession; kept.publishedSession == nil {
		kept.publishedSession = r.sessionStatusOf(s, quiet)
	}
	if kept.publishedClock = s.publishedClock; kept.publishedClock == nil {
		kept.publishedClock = r.clockCell(s)
	}
	if kept.publishedMergeStart = s.publishedMergeStart; kept.publishedMergeStart == nil {
		kept.publishedMergeStart = mergeStartedAt(s.merge)
	}
	work := s.workInForce()
	kept.releasedWork = &work
	return kept
}

// stopTimers stops every timer S armed. One that already fired finds the
// workspace released (recordLate).
func (s *wsState) stopTimers() {
	for _, armed := range []*Timer{&s.momentary, &s.silence, &s.waitGrace} {
		if *armed != nil {
			(*armed).Stop()
			*armed = nil
		}
	}
}

// recordLate records a change refused because WS was released.
func (r *resolver) recordLate(ws ids.WorkspaceID, change string, origin viewbind.Origin) {
	viewbind.LateArrival{
		Operation: "daemon.footer.released_workspace",
		Fact:      logsite.Msg("a fact named a workspace another daemon serves for good; the footer holds nothing for it and took nothing"),
		Frame:     logsite.Msg("a session watcher's frame reached the footer of a workspace that was handed over for good; it was drawn nowhere"),
	}.Record(r.log, ws, change, origin)
}
