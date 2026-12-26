package server

import (
	"context"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// WatchWorkspaceMentions serves one page's workspace mention targets: the
// names its bubbles link to the workspaces they switch to.
func (s *server) WatchWorkspaceMentions(
	ctx context.Context,
	req *connect.Request[zettelv1.WatchWorkspaceMentionsRequest],
	out *connect.ServerStream[zettelv1.WatchWorkspaceMentionsResponse],
) error {
	return serveThenEnd(s, "WatchWorkspaceMentions", out, workspaceMentionsEnding(), func() error {
		return s.watchWorkspaceMentions(ctx, req.Msg, out)
	})
}

// workspaceMentionsEnding is the mention stream's planned ending frame, the
// dedicated rpc's and a page subscription's alike.
func workspaceMentionsEnding() *zettelv1.WatchWorkspaceMentionsResponse {
	return &zettelv1.WatchWorkspaceMentionsResponse{
		Push: &zettelv1.WatchWorkspaceMentionsResponse_Ending{Ending: &zettelv1.DaemonStreamEnding{}},
	}
}

// watchWorkspaceMentions is the body, written to whatever sink carries it.
//
// THE SET IS THE ROSTER'S, RESOLVED FOR ONE VIEWER. Every roster the sidebar
// publishes is turned into the viewer's targets (`mentionCandidates.targets`), and a set
// equal to the last one this stream sent is not sent again: the roster
// publishes on every row change, and nearly none of those change a link.
func (s *server) watchWorkspaceMentions(
	ctx context.Context,
	msg *zettelv1.WatchWorkspaceMentionsRequest,
	out streamSink[zettelv1.WatchWorkspaceMentionsResponse],
) error {
	const rpc = "WatchWorkspaceMentions"
	if err := validateWorkspaceRef("viewer", msg.GetViewer()); err != nil {
		return err
	}
	viewer := msg.GetViewer().GetId()
	log := s.log.With(dlog.Context{"viewer": viewer})
	targets := s.mentionTracker(viewer)
	return serveTopic(s, ctx, rpc, log, s.deps.Sidebar.Topic(), &changedOnlySink[zettelv1.WatchWorkspaceMentionsResponse, *zettelv1.WatchWorkspaceMentionsResponse]{
		out: out,
		sent: func(m *zettelv1.WatchWorkspaceMentionsResponse) {
			log.Debug(rpc, "sent a changed set of workspace mention targets",
				dlog.Context{"targets": len(m.GetTargets().GetTargets())})
		},
	}, func(push *frontendRoster) *zettelv1.WatchWorkspaceMentionsResponse {
		return &zettelv1.WatchWorkspaceMentionsResponse{
			Push: &zettelv1.WatchWorkspaceMentionsResponse_Targets{Targets: targets.targets(push)},
		}
	})
}

// RecentlyClosedMentionWindow is how long after a workspace closes its name
// still links (owner request, 2026-11-17): a workspace closed at or after
// NOW less this window is a mention target, and a click on it reopens it.
const RecentlyClosedMentionWindow = 5 * 24 * time.Hour

// targets resolves VIEWER's workspace mention targets from the candidates of
// one roster (mentionCandidates), at NOW: the one set the viewer's page links
// and the viewer's composer completes (frontend.v1.WorkspaceMentionTargets), so
// the two cannot differ.
//
// Every workspace the workspaces stream carries is a LIVE candidate: the Open
// section's in its drawn order, then the backlog's. Every workspace
// closed within RecentlyClosedMentionWindow follows as a CLOSED candidate:
// the merged, then the closed stream's, in that order; a closed row without a
// close record is none, since nothing vouches for when it closed. A name only
// one candidate carries names it. A name several carry names the one of them
// in the viewer's own repository when exactly one is, and otherwise no one. A
// name a live candidate carries is settled among the live ones alone, so a
// closed workspace whose name was reused never costs the live one its link.
// The viewer's own workspace is never a target, and a name it carries names
// no other workspace either, so a word the reader's own workspace is called
// never switches somewhere else.
//
// The targets answered are the candidates' own messages, which every viewer
// shares: nobody changes one.
func (c *mentionCandidates) targets(viewer string, now time.Time) *frontendv1.WorkspaceMentionTargets {
	since := now.Add(-RecentlyClosedMentionWindow).UnixMilli()
	viewerRepository := ""
	for _, live := range c.live {
		if live.id() == viewer {
			viewerRepository = live.repository()
		}
	}
	targets := &frontendv1.WorkspaceMentionTargets{}
	add := func(candidate *mentionCandidate, carriers []*mentionCandidate) {
		if candidate.name() == "" || candidate.id() == viewer || mentionNamed(carriers, viewerRepository, since) != candidate {
			return
		}
		targets.Targets = append(targets.Targets, candidate.target)
	}
	for _, live := range c.live {
		add(live, c.liveByName[live.name()])
	}
	for _, closed := range c.closed {
		if len(c.liveByName[closed.name()]) == 0 {
			add(closed, c.closedByName[closed.name()])
		}
	}
	return targets
}

// mentionNamed answers the candidate a name CARRIERS share names, or nil: the
// one carrier, or the one of several in VIEWERREPOSITORY ("" for a viewer whose
// repository is unknown, which prefers no one). A carrier that closed before
// SINCE carries nothing any more.
func mentionNamed(carriers []*mentionCandidate, viewerRepository string, since int64) *mentionCandidate {
	var carrier, own *mentionCandidate
	carrying, owned := 0, 0
	for _, candidate := range carriers {
		if candidate.closed && candidate.closedAtMs < since {
			continue
		}
		carrying, carrier = carrying+1, candidate
		if viewerRepository != "" && candidate.repository() == viewerRepository {
			owned, own = owned+1, candidate
		}
	}
	switch {
	case carrying == 1:
		return carrier
	case owned == 1:
		return own
	}
	return nil
}

// mentionTargetsTracker resolves one viewer's mention targets from each
// roster in turn, answering whether the set differs from the last it
// answered: the host stream's change filter (hostMentions), since the roster
// publishes on every row change and nearly none of those change a target. It
// holds nothing of the roster but that last set, whose targets are shared.
type mentionTargetsTracker struct {
	viewer string
	// now is the clock the recently closed window is measured against.
	now func() time.Time
	// board holds the candidates every viewer resolves from.
	board *mentionBoard
	last  *frontendv1.WorkspaceMentionTargets
}

// targets resolves PUSH's targets.
func (t *mentionTargetsTracker) targets(push *frontendRoster) *frontendv1.WorkspaceMentionTargets {
	return t.board.candidates(push).targets(t.viewer, t.now())
}

// mentionTracker answers VIEWER's tracker, resolving from the server's one
// board by the server's clock.
func (s *server) mentionTracker(viewer string) *mentionTargetsTracker {
	return &mentionTargetsTracker{viewer: viewer, now: s.now, board: s.mentions}
}

// mentionTargetsNow answers VIEWER's mention targets as the roster stands, or
// nil while the sidebar has published none: the set a page's first open
// carries, resolved as its mention stream resolves every later one.
func (s *server) mentionTargetsNow(viewer string) *frontendv1.WorkspaceMentionTargets {
	// REVISION RETURNS ONLY ONCE EVERY CHANGE MADE BEFORE THIS CALL IS IN THE
	// LAST PUSH, so the push read below holds a workspace made just now.
	s.deps.Sidebar.Revision()
	push, ok := s.deps.Sidebar.Topic().Latest()
	if !ok {
		return nil
	}
	return s.mentionTracker(viewer).targets(push)
}

// next resolves ROSTER's targets, and whether they differ from the last set
// next answered (the first set always does).
func (t *mentionTargetsTracker) next(roster *frontendRoster) (*frontendv1.WorkspaceMentionTargets, bool) {
	set := t.targets(roster)
	if t.last != nil && proto.Equal(t.last, set) {
		return set, false
	}
	t.last = set
	return set, true
}

// changedOnlySink sends a frame only when it differs from the last one it
// sent, so a stream whose view is DERIVED from a busier topic pushes only the
// derived view's changes. SENT, when set, is told of each frame that went out.
type changedOnlySink[R any, P interface {
	*R
	proto.Message
}] struct {
	out  streamSink[R]
	last P
	sent func(*R)
}

// Send implements streamSink.
func (c *changedOnlySink[R, P]) Send(m *R) error {
	if c.last != nil && proto.Equal(c.last, P(m)) {
		return nil
	}
	if err := c.out.Send(m); err != nil {
		return err
	}
	c.last = P(m)
	if c.sent != nil {
		c.sent(m)
	}
	return nil
}
