package feed

import (
	"errors"
	"maps"
	"runtime"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// A WORKSPACE ANOTHER DAEMON SERVES FOR GOOD IS RELEASED. A daemon left
// running after a deploy, for the workspaces it still serves, kept every
// workspace it had handed over: 787 MB of feed state five hours later
// (2026-12-24). The rollout calls ReleaseWorkspace once a transfer can no
// longer be taken back, and everything the feed holds for the workspace goes.
//
// THE RELEASE IS ONE WAY, and nothing builds the workspace's state again:
// stateOf, the one place state is born, refuses a released workspace, and so
// does the primed entry (prime.go). Its callers take the refusal as the call
// asks for:
//
//   - a SESSION FRAME (sessionwatcher.FeedSink) is recorded at ERROR and draws
//     nothing (frameState): the release follows the close of the workspace's
//     session watcher, so a frame after it is a defect;
//   - a call that RECORDS DURABLY what this daemon's own work made records it
//     still, for the daemon that serves the workspace, and keeps nothing
//     (latewrites.go);
//   - every other call is recorded at DEBUG (factState) and is ignored, or
//     answers what it answers for a workspace that holds nothing;
//   - a read that answers an error answers ErrReleased.
//
// WHAT IS KEPT: the mark (releasedWorkspace), the workspace's display name
// (names.go), which other workspaces' rows are drawn with, the repository its
// pull request references link into (pullrefs.go), which a late sent prompt's
// row is drawn with, and the host view's ask (hostask.go): an Emacs still
// attached keeps its host view until its stream ends, and a republish of that
// view, for a rename, composes it from HostAsk again.

// opRelease is the operation a release, and every call refused after it, is
// recorded under.
const opRelease = "daemon.feed.workspace_released"

// ErrReleased is what a feed read answers for a workspace this daemon
// released: another daemon serves it for good (ReleaseWorkspace).
var ErrReleased = errors.New("feed: the workspace was released to the daemon that now serves it")

// releasedWorkspace is what is left of a released workspace.
type releasedWorkspace struct {
	// mainAgent is the main agent its session was last named with, "" for
	// none: another workspace's cross-session row still names this one by it
	// (workspaceOfSession).
	mainAgent string
	// draining is its state while tails opened before the release still
	// follow it, nil once the last has gone. A tail is owed the publications
	// the quiet gate holds back from it (followQuiet) and nothing else. r.mu
	// guards it.
	draining *wsState
	// pulls is the pull requests lent to the one hold that draws a late sent
	// prompt, nil outside it (lendPulls). r.mu guards it.
	pulls *primedPulls
}

// ReleaseWorkspace implements Resolver.
//
// THE RELEASE RUNS BEHIND EVERY EARLIER CALL'S STORE WORK (storework.go): a
// call is wholly before the release, its settle included, or it sees it. A
// tail still open keeps its stream, is sent no removals, and the state it
// follows goes with the last of them (dropDrained). No durable row is
// forgotten and no fault is closed: both are the serving daemon's now.
func (r *resolver) ReleaseWorkspace(ws ids.WorkspaceID) {
	r.prime(ws)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.afterUnlock(func(hold storeHold) {
		hold.settle(func() { r.release(ws) })
	})
}

// release drops everything held for WS and marks it released. THE MARK STANDS
// BEFORE THE PRIMED ENTRY GOES, which is what keeps a prime running across the
// release from leaving an entry behind (primedEntry). Called with r.mu held.
func (r *resolver) release(ws ids.WorkspaceID) {
	if r.isReleased(ws) {
		r.releasedLogger(ws).Debug(opRelease, "a workspace was released again; it holds nothing to drop", nil)
		return
	}
	log := r.logger(ws)
	mark := &releasedWorkspace{}
	s, drawn := r.workspaces[ws]
	if drawn {
		mark.mainAgent = s.mainAgent
		for unit := range s.stalls {
			r.disarmAnswerStall(s, unit)
		}
		if s.followed() {
			mark.draining = s
		}
	}
	r.released.Store(ws, mark)

	r.primes.Delete(ws)
	delete(r.workspaces, ws)
	delete(r.loggers, ws)
	delete(r.held, ws)
	delete(r.pullKnown, ws)
	delete(r.accounts, ws)
	delete(r.networks, ws)
	delete(r.responseLinksSeen, ws)
	maps.DeleteFunc(r.tokens, func(_ string, t *watchToken) bool { return t.ws == ws })
	r.releaseDeliveries(ws)

	log.Info(opRelease, "the feed dropped everything it held for a workspace another daemon now serves",
		dlog.Context{"drawn": drawn, "tails_open": mark.draining != nil})
}

// releaseDeliveries forgets WS's rows from every cross-session message, and
// each message no other workspace's row is drawn for. A message another
// workspace drew keeps both its ends, so its rows still name WS. Called with
// r.mu held.
func (r *resolver) releaseDeliveries(ws ids.WorkspaceID) {
	ours := func(ref deliveryRowRef, _ bool) bool { return ref.ws == ws }
	for id, d := range r.deliveries {
		before := len(d.sends) + len(d.peers)
		maps.DeleteFunc(d.sends, ours)
		maps.DeleteFunc(d.peers, ours)
		if left := len(d.sends) + len(d.peers); left == 0 && before > 0 {
			delete(r.deliveries, id)
		}
	}
}

// followed reports whether a tail is open on any of S's feeds.
func (s *wsState) followed() bool {
	for _, f := range s.feeds {
		if len(f.subs) > 0 {
			return true
		}
	}
	return false
}

// dropDrained drops a released WS's state once no tail follows it. Called
// with r.mu held, by a tail that just went.
func (r *resolver) dropDrained(ws ids.WorkspaceID) {
	mark, ok := r.releasedMark(ws)
	if !ok || mark.draining == nil || mark.draining.followed() {
		return
	}
	mark.draining = nil
	r.releasedLogger(ws).Debug(opRelease, "the last tail of a released workspace went; the state it followed is dropped", nil)
}

// releasedMark answers WS's mark, false for a workspace never released.
func (r *resolver) releasedMark(ws ids.WorkspaceID) (*releasedWorkspace, bool) {
	mark, ok := r.released.Load(ws)
	if !ok {
		return nil, false
	}
	return mark.(*releasedWorkspace), true
}

// isReleased reports whether WS was released.
func (r *resolver) isReleased(ws ids.WorkspaceID) bool {
	_, ok := r.releasedMark(ws)
	return ok
}

// releasedLogger is a released WS's logger: the central sink, since the
// workspace's own log is the serving daemon's.
func (r *resolver) releasedLogger(ws ids.WorkspaceID) dlog.Logger {
	return r.deps.Log.Global().With(dlog.Context{dlog.KeyWorkspaceID: string(ws)})
}

// frameState is stateOf for a session frame, whose refusal is a defect.
func (r *resolver) frameState(ws ids.WorkspaceID) (*wsState, bool) {
	s, ok := r.stateOf(ws)
	if !ok {
		r.releasedLogger(ws).Error(opRelease,
			"a session frame arrived for a workspace this daemon released; it was not drawn",
			dlog.Context{"call": callerName()})
	}
	return s, ok
}

// factState is stateOf for every call that is no session frame.
func (r *resolver) factState(ws ids.WorkspaceID) (*wsState, bool) {
	s, ok := r.stateOf(ws)
	if !ok {
		r.noteRefused(ws, callerName())
	}
	return s, ok
}

// refuses reports, and records, a call naming a released WS that asks for no
// state: one that would write a table of its own, or answers without one.
func (r *resolver) refuses(ws ids.WorkspaceID) bool {
	if !r.isReleased(ws) {
		return false
	}
	r.noteRefused(ws, callerName())
	return true
}

// noteRefused records CALL, refused because WS was released.
func (r *resolver) noteRefused(ws ids.WorkspaceID, call string) {
	r.releasedLogger(ws).Debug(opRelease,
		"a call named a workspace this daemon released; nothing was changed for it",
		dlog.Context{"call": call})
}

// callerName names the function that called the caller of callerName.
func callerName() string {
	var pc [1]uintptr
	runtime.Callers(3, pc[:])
	return functionAt(pc[0])
}
