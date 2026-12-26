// forkpoint.go serves HoldForkPoint and ReleaseForkPoint: what this daemon
// answers the daemon making a fork of a workspace it serves
// (internal/forkpeer is the caller).
package server

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	"zettel/logging/clock"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/workspace"
)

const opForkPoint = "daemon.server.forkpoint"

// ForkPoints is what the fleet answers about a fork's parent it serves
// (workspace.Fleet).
type ForkPoints interface {
	HoldForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, use workspaceapi.ForkUse) error
	LocalProbeForkPoint(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID) error
	LocalAwaitForkable(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, ends workspace.TurnEnds) error
	ForkPointStands(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, cut *conversationv1.ForkCut) error
}

// forkHolds are the holds standing for other daemons, by id.
//
// A RELEASE FINDS ITS HOLD STANDING OR NOT AT ALL: whoever takes an id out of
// the map, the release or the hold's own end, is the only one that does, under
// one lock, so a release that succeeds happened while the parent was held.
type forkHolds struct {
	mu    sync.Mutex
	holds map[string]forkHold
}

// forkHold is one standing hold: the parent held, the point it was held at, and
// what its release closes.
type forkHold struct {
	parent   ids.WorkspaceID
	cut      *conversationv1.ForkCut
	released chan struct{}
}

func (h *forkHolds) add(parent ids.WorkspaceID, cut *conversationv1.ForkCut) (string, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holds == nil {
		h.holds = map[string]forkHold{}
	}
	id, released := rand.Text(), make(chan struct{})
	h.holds[id] = forkHold{parent: parent, cut: cut, released: released}
	return id, released
}

// standing answers the hold ID, and false when none stands.
func (h *forkHolds) standing(id string) (forkHold, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	hold, ok := h.holds[id]
	return hold, ok
}

// release ends the standing hold ID, answering false when none stands.
func (h *forkHolds) release(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	hold, ok := h.holds[id]
	if ok {
		delete(h.holds, id)
		close(hold.released)
	}
	return ok
}

// HoldForkPoint answers where a fork of a workspace this daemon serves ends,
// holding it meanwhile (endpoint_hold_fork_point.proto).
func (s *server) HoldForkPoint(
	ctx context.Context,
	req *connect.Request[zettelv1.HoldForkPointRequest],
	stream *connect.ServerStream[zettelv1.HoldForkPointResponse],
) error {
	const rpc = "HoldForkPoint"
	if req.Msg.GetPurpose() == nil {
		return invalid("purpose", "a purpose arm is required")
	}
	resp := &zettelv1.HoldForkPointResponse{}
	subject, cerr, done := s.subjectForAdoption(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		if cerr != nil {
			return cerr
		}
		return stream.Send(resp)
	}
	parent := subject.Record.ID
	// The hold and the wait end with this daemon's serving life, as every
	// standing stream does.
	ctx, release := ctxend.WithLife(ctx, s.life)
	defer release()

	var err error
	switch req.Msg.GetPurpose().(type) {
	case *zettelv1.HoldForkPointRequest_Probe:
		if err = s.deps.ForkPoints.LocalProbeForkPoint(ctx, subject.Log, parent); err == nil {
			return stream.Send(forkable())
		}
	case *zettelv1.HoldForkPointRequest_Await:
		if err = s.deps.ForkPoints.LocalAwaitForkable(ctx, subject.Log, parent, s.deps.TurnEnds); err == nil {
			return stream.Send(forkable())
		}
	case *zettelv1.HoldForkPointRequest_Hold:
		sent := false
		err = s.deps.ForkPoints.HoldForkPoint(ctx, subject.Log, parent, func(ctx context.Context, cut *conversationv1.ForkCut) error {
			sent = true
			return s.standHeld(ctx, subject.Log, parent, cut, stream)
		})
		if err == nil {
			return nil
		}
		if sent {
			return fail(subject.Log, rpc, err)
		}
	default:
		return invalid("purpose", "an unknown purpose arm")
	}
	if ctx.Err() != nil {
		// The caller left, or this daemon stopped serving: neither says anything
		// about the parent.
		return fail(subject.Log, rpc, ctx.Err())
	}
	answered := forkPointError(err)
	if answered == nil {
		return fail(subject.Log, rpc, err)
	}
	subject.Log.Info(opForkPoint, "answered another daemon that no fork point is given", dlog.Context{"cause": err.Error()})
	return stream.Send(&zettelv1.HoldForkPointResponse{Result: &zettelv1.HoldForkPointResponse_Error{Error: answered}})
}

// standHeld hands the held point to the caller and keeps the parent held until
// it releases, goes away, or the bound passes.
func (s *server) standHeld(ctx context.Context, log dlog.Logger, parent ids.WorkspaceID, cut *conversationv1.ForkCut, stream *connect.ServerStream[zettelv1.HoldForkPointResponse]) error {
	id, released := s.forkHolds.add(parent, cut)
	// Taken out before the parent is let go, so no release succeeds after.
	defer s.forkHolds.release(id)
	err := stream.Send(&zettelv1.HoldForkPointResponse{Result: &zettelv1.HoldForkPointResponse_Success{Success: &zettelv1.HoldForkPointSuccess{
		Outcome: &zettelv1.HoldForkPointSuccess_Held{Held: &zettelv1.HoldForkPointHeld{Cut: cut, HoldId: id}},
	}}})
	if err != nil {
		return err
	}
	bound := s.deps.ForkHoldBound
	if bound <= 0 {
		bound = workspaceapi.DefaultForkHoldBound
	}
	timer := clock.System{}.NewTimer(bound)
	defer timer.Stop()
	fields := dlog.Context{"parent": string(parent), "bound": bound.String()}
	select {
	case <-released:
		log.Info(opForkPoint, "the parent's hold was released by the daemon making the fork", fields)
	case <-ctx.Done():
		log.Info(opForkPoint, "the call holding the parent ended; the hold is let go", dlog.WithCause(fields, ctx.Err()))
	case <-timer.C:
		log.Error(opForkPoint, "the daemon making the fork did not release the parent's hold within its bound; the hold is let go", fields)
	}
	return nil
}

// ReleaseForkPoint ends a hold HoldForkPoint took.
//
// THE POINT IS CHECKED WHILE THE HOLD STANDS, AND THE RELEASE PROVES IT STOOD: a
// hold that lapsed during the check is not there to release.
func (s *server) ReleaseForkPoint(
	ctx context.Context,
	req *connect.Request[zettelv1.ReleaseForkPointRequest],
) (*connect.Response[zettelv1.ReleaseForkPointResponse], error) {
	if req.Msg.GetHoldId() == "" {
		return nil, invalid("hold_id", "the hold to release is required")
	}
	id := req.Msg.GetHoldId()
	hold, stands := s.forkHolds.standing(id)
	fields := dlog.Context{"hold_id": id, "parent": string(hold.parent)}
	if stands {
		err := s.deps.ForkPoints.ForkPointStands(ctx, s.log, hold.parent, hold.cut)
		if ctxend.Is(err) {
			return nil, fail(s.log, "ReleaseForkPoint", err)
		}
		if err != nil && !errors.Is(err, workspaceapi.ErrForkPointPassed) {
			// Recorded at ERROR where it was found (Fleet.ForkPointStands).
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		// Its caller is done with the hold whatever the check said.
		stands = s.forkHolds.release(id) && err == nil
		if err != nil {
			fields = dlog.WithCause(fields, err)
		}
	}
	if !stands {
		s.log.Info(opForkPoint, "a release named a hold that no longer stands, or whose point no longer does", fields)
		return connect.NewResponse(&zettelv1.ReleaseForkPointResponse{Result: &zettelv1.ReleaseForkPointResponse_Error{
			Error: &zettelv1.ReleaseForkPointError{Cause: &zettelv1.ReleaseForkPointError_Lapsed{Lapsed: &zettelv1.ReleaseForkPointLapsed{}}},
		}}), nil
	}
	return connect.NewResponse(&zettelv1.ReleaseForkPointResponse{
		Result: &zettelv1.ReleaseForkPointResponse_Success{Success: &zettelv1.ReleaseForkPointSuccess{}},
	}), nil
}

func forkable() *zettelv1.HoldForkPointResponse {
	return &zettelv1.HoldForkPointResponse{Result: &zettelv1.HoldForkPointResponse_Success{Success: &zettelv1.HoldForkPointSuccess{
		Outcome: &zettelv1.HoldForkPointSuccess_Forkable{Forkable: &zettelv1.HoldForkPointForkable{}},
	}}}
}

// forkPointError is ERR as the arm that answers it, nil for a failure that is
// the rpc's own.
func forkPointError(err error) *zettelv1.HoldForkPointError {
	switch {
	case errors.Is(err, workspaceapi.ErrForkParentMoved), errors.Is(err, bounce.ErrMovedAway):
		return &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_NotServedHere{NotServedHere: &zettelv1.HoldForkPointNotServedHere{}}}
	case errors.Is(err, workspaceapi.ErrForkNothingFinished):
		return &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_NothingFinished{NothingFinished: &zettelv1.HoldForkPointNothingFinished{}}}
	case errors.Is(err, workspaceapi.ErrForkRefused):
		return &zettelv1.HoldForkPointError{Cause: &zettelv1.HoldForkPointError_NoPoint{NoPoint: &zettelv1.HoldForkPointNoPoint{Detail: err.Error()}}}
	}
	return nil
}
