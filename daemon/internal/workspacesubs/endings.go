package workspacesubs

import (
	"context"
	"slices"
	"sync"

	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// This file is WHEN A SUBSCRIPTION ENDS BY ITSELF: once the workspace it follows
// has finished and nothing more of it is left to tell (Concluded). It ends
// whichever events it asked for, and whether or not its subscriber was told the
// last edge. The implicit followings (a parent's one update, the merge queue
// lead's) are no stored subscription, and nothing here touches them.
//
// THE LOOP THAT TELLS THE EDGES ENDS THE SUBSCRIPTIONS, after it told the last
// one, so no edge ever finds its subscribers already gone.
//
// ONLY A DAEMON THAT WRITES THE STATE ALONE ENDS ONE (Deps.Promoted): beside the
// daemon it takes over from, that one may still hold an edge untold. As it comes
// to write alone it ends every subscription already concluded (sweep), whatever
// left it standing: an edge lost with a stopped daemon, or a delete that failed.

// Followings are the stored subscriptions this service ends, and how it finds
// them.
type Followings interface {
	// EndFollowings ends every stored subscription to a workspace while it is
	// finished, answering the subscribers it ended.
	EndFollowings(ctx context.Context, followed ids.WorkspaceID) ([]ids.WorkspaceID, error)
	WorkspaceSubscriptions(ctx context.Context) ([]noticestate.WorkspaceSubscription, error)
}

// Standing answers a workspace's record once this service holds the edge of
// every finish the record shows (wsedges.Reporter.ToldStanding).
type Standing interface {
	ToldStanding(ctx context.Context, ws ids.WorkspaceID) (workspacestate.Workspace, error)
}

// Concluded reports whether workspace WS has finished with nothing more of it left
// to tell, and how its work ended.
//
// THE WAITING EDGES ARE READ LAST: each read before them answers only once every
// edge it could have seen the cause of is reported here, so an edge still to be
// delivered is one of them.
func (s *Service) Concluded(ctx context.Context, ws ids.WorkspaceID) (workspacestate.FinishOutcome, bool, error) {
	record, err := s.deps.Standing.ToldStanding(ctx, ws)
	if err != nil {
		return "", false, err
	}
	if !record.Finished {
		return "", false, nil
	}
	still, err := s.deps.Judging.LandingStillToTell(ctx, ws)
	if err != nil {
		return "", false, err
	}
	if still || s.loop.Waiting(func(i item) bool { return !i.sweep && i.edge.ws == ws }) {
		return "", false, nil
	}
	outcome := workspacestate.OutcomeUnrecorded
	if record.Finish != nil {
		outcome = record.Finish.Outcome
	}
	return outcome, true, nil
}

// alone reports whether this daemon writes the state alone.
func (s *Service) alone() bool {
	select {
	case <-s.deps.Promoted:
		return true
	default:
		return false
	}
}

// concludes reports whether the edge being delivered is the last of its workspace
// WS, so its subscriptions end with it, and how the workspace's work ended. A
// question that failed is recorded at ERROR, and the subscriptions stand.
func (s *Service) concludes(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) (workspacestate.FinishOutcome, bool) {
	if !s.alone() {
		return "", false
	}
	outcome, concluded, err := s.Concluded(ctx, ws)
	if err != nil {
		s.deps.Log.Global().Error(op, "could not read whether the followed workspace has anything left to tell; its subscriptions stand until the next daemon looks again", dlog.WithCause(fields, err))
		return "", false
	}
	return outcome, concluded
}

// end ends every stored subscription to workspace WS, whose work ended as OUTCOME.
// One that could not be ended is recorded at ERROR and stands, in the store and in
// its subscriber's footer alike.
func (s *Service) end(ctx context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome) {
	log := s.deps.Log.Global()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "outcome": outcome.String()}
	ended, err := s.deps.Followings.EndFollowings(ctx, ws)
	if err != nil {
		log.Error(op, "could not end the subscriptions to a finished workspace; they stand until the next daemon ends them", dlog.WithCause(fields, err))
		return
	}
	for _, subscriber := range ended {
		log.Info(op, "ended a subscription to a finished workspace, of which nothing more is left to tell", dlog.Merge(fields, dlog.Context{"subscriber": string(subscriber)}))
	}
}

// sweepOnceAlone asks the loop for the sweep as this daemon comes to write the
// state alone, and answers the wait for the asking to be over. A daemon that stops
// first asks for none, and its successor sweeps.
func (s *Service) sweepOnceAlone(ctx context.Context) (wait func()) {
	if s.alone() {
		s.loop.Report(item{sweep: true})
		return func() {}
	}
	var asking sync.WaitGroup
	asking.Add(1)
	// inflight: joined: Run waits for it before it returns.
	go func() {
		defer asking.Done()
		select {
		case <-ctx.Done():
		case <-s.deps.Promoted:
			s.loop.Report(item{sweep: true})
		}
	}()
	return asking.Wait
}

// sweep ends every stored subscription whose followed workspace is concluded.
func (s *Service) sweep(ctx context.Context) {
	stored, err := s.deps.Followings.WorkspaceSubscriptions(ctx)
	if err != nil {
		s.deps.Log.Global().Error(op, "could not read the stored subscriptions; those to finished workspaces stand until the next daemon ends them", dlog.WithCause(nil, err))
		return
	}
	var followed []ids.WorkspaceID
	for _, sub := range stored {
		if !slices.Contains(followed, sub.Followed) {
			followed = append(followed, sub.Followed)
		}
	}
	for _, ws := range followed {
		if outcome, concluded := s.concludes(ctx, ws, dlog.Context{dlog.KeyWorkspaceID: string(ws)}); concluded {
			s.end(ctx, ws, outcome)
		}
	}
	if len(followed) == 0 {
		return
	}
	s.deps.Log.Global().Info(op, "looked at every workspace subscription as the daemon came to write the state alone, and ended those to workspaces with nothing left to tell", dlog.Context{"followed": len(followed)})
}
