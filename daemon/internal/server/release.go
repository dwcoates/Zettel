package server

import (
	"fmt"
	"maps"
	"slices"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/workspaceapi"
)

// A WORKSPACE HANDED OVER FOR GOOD IS RELEASED. This daemon goes on running
// for as long as another workspace is busy here, hours at times, and nothing
// it holds for the workspace is asked of it again: every rpc naming it is
// forwarded to its successor or refused `transferring_away` (resolveRef).
//
// THE MARK IS WHAT A NEW STREAM IS JUDGED BY, AND IT COMES BEFORE ANYTHING IS
// DROPPED. A stream resolved its workspace before the transfer and reaches its
// topics after the release, so each per-workspace stream subscribes first and
// reads the mark second (releasedRefusal): one that read no mark subscribed
// before it, to topics that therefore stand until it ends, and one that reads
// it is refused as any later one is.

// perWorkspaceSource is what the server keeps one of per workspace and streams
// subscribe to: a publish.Topic or a publish.Events.
type perWorkspaceSource[V any] interface {
	*V
	RetireWhenIdle(then func())
}

// perWorkspace answers the workspace's entry in m, minting a zero one on first
// use. It is the one lazy accessor every per-workspace topic and event source
// goes through, under the server's mu. A released workspace whose entry went
// is answered a retired one, kept nowhere: nothing reads what is published on
// it, and a stream that subscribes to it is refused by the mark.
func perWorkspace[V any, P perWorkspaceSource[V]](s *server, m map[ids.WorkspaceID]*V, ws ids.WorkspaceID) *V {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := m[ws]
	if ok {
		return v
	}
	v = new(V)
	if s.released.Marked(ws) {
		P(v).RetireWhenIdle(func() {})
		return v
	}
	m[ws] = v
	return v
}

// retireEntry drops WS's entry of m with its last subscriber, at once when it
// has none.
func retireEntry[V any, P perWorkspaceSource[V]](s *server, m map[ids.WorkspaceID]*V, ws ids.WorkspaceID) {
	retireEntryThen[V, P](s, m, ws, func() {})
}

// retireEntryThen is retireEntry, running then, off mu, once the entry is
// gone: at once when there is none.
func retireEntryThen[V any, P perWorkspaceSource[V]](s *server, m map[ids.WorkspaceID]*V, ws ids.WorkspaceID, then func()) {
	s.mu.Lock()
	v, ok := m[ws]
	s.mu.Unlock()
	if !ok {
		then()
		return
	}
	P(v).RetireWhenIdle(func() {
		s.mu.Lock()
		delete(m, ws)
		s.mu.Unlock()
		then()
	})
}

// ReleaseWorkspace drops what this server holds for WS, which another daemon
// now serves for good (rollout.Deps.ReleaseWorkspace). It is called once per
// workspace. A stream still held is served as it was: each topic goes with its
// own last subscriber.
//
// WHAT STAYS is a few marks and counts of fixed size, and the feed watch
// tokens: a page that opened its feed just before the transfer landed watches
// it just after, here, and its token is how that watch is known to be one of
// this workspace's and refused with the successor's address rather than as an
// unknown token's, which the page reads as an outage. A token is an address,
// kept as every token this daemon mints is.
func (s *server) ReleaseWorkspace(ws ids.WorkspaceID) {
	const op = "daemon.server.release_workspace"
	s.mu.Lock()
	if !s.released.Mark(s.log, op, ws) {
		s.mu.Unlock()
		return
	}
	delete(s.hostIdentityAwaited, ws)
	maps.DeleteFunc(s.rollbackPlans, func(_ string, plan rollbackPlan) bool { return plan.ws == ws })
	streams := s.hostHeld[ws] + s.webHeld[ws]
	s.mu.Unlock()

	s.selectionMu.Lock()
	delete(s.selections, ws)
	s.selectionMu.Unlock()
	s.highlights.mu.Lock()
	delete(s.highlights.held, ws)
	s.highlights.mu.Unlock()
	s.questions.take(ws)
	s.composerMu.Lock()
	delete(s.composerReports, ws)
	s.composerMu.Unlock()
	// AFTER the holders that state their changes to it are emptied.
	s.nextPrompts.release(ws)

	retireEntry(s, s.hostNoticeTopics, ws)
	retireEntry(s, s.hostEvents, ws)
	// THE LABELS THAT ANSWER NOTHING ARE PART OF THE HOST VIEW, so they stay
	// as long as an editor still reads it.
	retireEntryThen(s, s.hostStateTopics, ws, func() {
		s.composerMu.Lock()
		defer s.composerMu.Unlock()
		delete(s.composerUnanswered, ws)
	})
	retireEntry(s, s.webEvents, ws)
	retireEntry(s, s.webTopics, ws)
	retireEntry(s, s.webStateTopics, ws)
	retireEntry(s, s.selectionTopics, ws)
	retireEntry(s, s.imageOverlayTopics, ws)
	retireEntry(s, s.responseHighlightTopics, ws)
	retireEntry(s, s.responseQuestionTopics, ws)
	retireEntry(s, s.composerEntryTopics, ws)
	s.releaseReveals(ws)
	s.log.Info(op, "released a workspace another daemon serves for good",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "streams_held": streams})
}

// isReleased reports whether WS was released.
func (s *server) isReleased(ws ids.WorkspaceID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.released.Marked(ws)
}

// releasedRefusal refuses a stream of WS that subscribed after WS was
// released, exactly as resolveRef refuses one opened then, and answers nil for
// every other. It is called once the stream holds its subscriptions and before
// it is accepted.
func (s *server) releasedRefusal(rpc string, ws ids.WorkspaceID) error {
	if !s.isReleased(ws) {
		return nil
	}
	return refuseStream(s.log, rpc, s.transferringAway(ws))
}

// transferringAway is the refusal of a workspace this daemon handed to a
// successor, whose address it carries.
func (s *server) transferringAway(ws ids.WorkspaceID) refusal {
	return s.fill(refusal{
		Arm:    workspaceapi.ArmTransferringAway,
		Reason: fmt.Sprintf("workspace %q has been handed to a successor daemon", ws),
		Info:   true,
	})
}

// overtaken reports whether SUBJECT's workspace was released while rpc was
// under way, answering RPC's refusal onto RESP: what the rpc then found was
// let go, and what it changed was not kept, so it is the successor's whatever
// it would have answered. An rpc whose answer rests on what this daemon holds
// asks it once it has read or changed that, since the mark comes before
// anything is dropped. An rpc the fleet or the queue refuses when its
// workspace is served elsewhere has no need of it.
func (s *server) overtaken(subject resolved, rpc string, resp proto.Message) (*connect.Error, bool) {
	ws := subject.Record.ID
	if !s.isReleased(ws) {
		return nil, false
	}
	return s.refuse(subject.Log, rpc, resp, s.transferringAway(ws)), true
}

// releasedAlready reports whether WS was released, recording as an error that
// a step of its transfer came after: a release follows the last step of a
// transfer that can no longer be taken back, so none can. OP is the step.
func (s *server) releasedAlready(op string, ws ids.WorkspaceID) bool {
	if !s.isReleased(ws) {
		return false
	}
	s.log.Error(op, "a step of a workspace's transfer came after the workspace was released; it changed nothing",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "invariant_violation": "a workspace is released after the last step of its transfer"})
	return true
}

// lateChange reports whether WS was released, recording that a change of what
// this server held for it changed nothing: a call that was under way when the
// workspace's transfer became final, or an edge of one. OP is the change's
// operation, for the record.
func (s *server) lateChange(op string, ws ids.WorkspaceID) bool {
	if !s.isReleased(ws) {
		return false
	}
	s.log.Debug(op, "the workspace is another daemon's for good; the change was not kept", dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	return true
}

// retirable is a topic or an event source, read for whether it is gone.
type retirable interface{ Retired() bool }

// nobodyReads reports whether every one of the released WS's topics named has
// gone with its last subscriber: what a late edge would publish on them is not
// worth composing. OP is the edge's operation, for the record.
func (s *server) nobodyReads(op string, ws ids.WorkspaceID, topics ...retirable) bool {
	if slices.ContainsFunc(topics, func(t retirable) bool { return !t.Retired() }) {
		return false
	}
	s.log.Debug(op, "the workspace is another daemon's for good and no stream of it is left here; nothing was published",
		dlog.Context{dlog.KeyWorkspaceID: string(ws)})
	return true
}
