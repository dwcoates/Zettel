// Package forkpeer reaches the daemon that serves a fork's parent when it is not
// the one making the fork.
//
// SEVERAL DAEMONS RUN AT ONCE while a handover is open: an older one keeps each
// workspace busy on it until that workspace is free
// (docs/investigations/2026-11-16-several-daemons-plan.md), while the newest
// makes every new workspace. Only the serving daemon has the parent's shim, its
// delivery hold and its turn ends, so it is asked (zettel.v1 HoldForkPoint and
// ReleaseForkPoint). A daemon that cannot be reached refuses the fork: nothing
// is ever answered in its place.
package forkpeer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"

	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/protoarm"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/workspace"
)

const op = "daemon.forkpeer"

// DefaultAnswerBound bounds one answer from the serving daemon, which may first
// wait out, each within its own bound, its adoption of the parent, its connection
// to the parent's shim, and another fork's hold on the parent.
const DefaultAnswerBound = rollout.DefaultAdoptionWaitBound + workspace.DefaultForkConnectBound + workspace.DefaultForkHoldBound

// Deps are the peers' collaborators. All are required but AnswerBound.
type Deps struct {
	// Serving answers this daemon's standing toward each workspace.
	Serving promptroute.Serving
	// ServingElsewhere answers the private address of the other live daemon a
	// workspace's serving row names, false when it names none, one that no
	// longer runs, or this one.
	ServingElsewhere func(ctx context.Context, ws ids.WorkspaceID) (address string, ok bool, err error)
	// Client dials another daemon's private address.
	Client *http.Client
	Log    dlog.Logger
	// AnswerBound bounds one answer; zero means DefaultAnswerBound.
	AnswerBound time.Duration
}

// Peers is workspace.ForkPeers over the daemons' own API.
type Peers struct{ deps Deps }

var _ workspace.ForkPeers = (*Peers)(nil)

// New builds the peers.
func New(deps Deps) (*Peers, error) {
	switch {
	case deps.Serving == nil:
		return nil, errors.New("forkpeer: the serving standing is required")
	case deps.ServingElsewhere == nil:
		return nil, errors.New("forkpeer: the serving row's read is required")
	case deps.Client == nil:
		return nil, errors.New("forkpeer: the client is required")
	case deps.Log == nil:
		return nil, errors.New("forkpeer: a logger is required")
	}
	if deps.AnswerBound <= 0 {
		deps.AnswerBound = DefaultAnswerBound
	}
	return &Peers{deps: deps}, nil
}

// ServedBy implements workspace.ForkPeers.
//
// THE SERVING ROW IS READ FIRST, whatever this daemon stands as. A standing of
// "owned" is also what a daemon answers of a workspace it knows nothing about
// (rollout.Controller.Standing), so it never outweighs a row naming another live
// daemon. With no such row, the parent is found as the daemon's own prompts find
// a workspace: an adoption under way here is waited out, and a workspace handed
// on is its successor's.
func (p *Peers) ServedBy(ctx context.Context, ws ids.WorkspaceID) (string, error) {
	address, ok, err := p.deps.ServingElsewhere(ctx, ws)
	if err == nil && !ok {
		address, err = promptroute.Route(ctx, p.deps.Serving, p.deps.ServingElsewhere, ws)
	}
	if err != nil {
		return "", fmt.Errorf("forkpeer: tell which daemon serves %q: %w", ws, err)
	}
	return address, nil
}

// Probe implements workspace.ForkPeers.
func (p *Peers) Probe(ctx context.Context, address string, parent ids.WorkspaceID) error {
	req := &zettelv1.HoldForkPointRequest{Purpose: &zettelv1.HoldForkPointRequest_Probe{Probe: &zettelv1.HoldForkPointProbe{}}}
	return p.recorded(ctx, address, parent, p.askForkable(ctx, address, parent, req, p.deps.AnswerBound))
}

// Await implements workspace.ForkPeers. It waits as long as the parent's turn
// runs, which has no expected time: CTX ends it, and so does the serving daemon
// when it stops or the parent moves off it, with ErrForkParentMoved. A wait that
// ends without a finished turn refuses nothing, so it is its caller's to record.
func (p *Peers) Await(ctx context.Context, address string, parent ids.WorkspaceID) error {
	req := &zettelv1.HoldForkPointRequest{Purpose: &zettelv1.HoldForkPointRequest_Await{Await: &zettelv1.HoldForkPointAwait{}}}
	return p.askForkable(ctx, address, parent, req, 0)
}

// askForkable asks REQ of the daemon at ADDRESS and answers nil when it says
// PARENT can be forked.
func (p *Peers) askForkable(ctx context.Context, address string, parent ids.WorkspaceID, req *zettelv1.HoldForkPointRequest, bound time.Duration) error {
	call, success, err := p.open(ctx, address, parent, req, bound)
	if err != nil {
		return err
	}
	defer call.end()
	if success.GetForkable() == nil {
		return refused(parent, "a malformed answer: it does not say the parent is forkable")
	}
	return nil
}

// Hold implements workspace.ForkPeers.
//
// THE RELEASE IS THE PROOF. The serving daemon answers it only while the hold
// still stands, so a success says no prompt reached the parent from the point to
// now. A hold that lapsed, or a daemon that cannot be asked, refuses the fork
// USE made.
func (p *Peers) Hold(ctx context.Context, address string, parent ids.WorkspaceID, use workspace.ForkUse) error {
	req := &zettelv1.HoldForkPointRequest{Purpose: &zettelv1.HoldForkPointRequest_Hold{Hold: &zettelv1.HoldForkPointHold{}}}
	call, success, err := p.open(ctx, address, parent, req, p.deps.AnswerBound)
	if err != nil {
		return p.recorded(ctx, address, parent, err)
	}
	defer call.end()
	held := success.GetHeld()
	if held.GetCut() == nil || held.GetHoldId() == "" {
		return p.recorded(ctx, address, parent, refused(parent, "a malformed answer: a hold without a point and a hold id"))
	}
	if err := use(ctx, held.GetCut()); err != nil {
		return err
	}
	err = p.release(ctx, address, parent, held.GetHoldId())
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		// The call that kept the hold ended with its caller.
		err = callerLeft(ctx, parent)
	}
	return p.recorded(ctx, address, parent, err)
}

// release ends the hold HOLDID, answering nil only when it stood until now. The
// fork is made by then, so a caller that leaves does not cut it.
func (p *Peers) release(ctx context.Context, address string, parent ids.WorkspaceID, holdID string) error {
	ctx, cancel := context.WithTimeoutCause(context.WithoutCancel(ctx), p.deps.AnswerBound, unanswered(p.deps.AnswerBound))
	defer cancel()
	client := connect.NewClient[zettelv1.ReleaseForkPointRequest, zettelv1.ReleaseForkPointResponse](
		p.deps.Client, "http://"+address+zettelv1connect.ZettelReleaseForkPointProcedure)
	req := connect.NewRequest(&zettelv1.ReleaseForkPointRequest{HoldId: holdID})
	req.Header().Set(promptroute.ForwardedHeader, "1")
	resp, err := client.CallUnary(ctx, req)
	if err != nil {
		return refused(parent, fmt.Sprintf("it could not be asked whether the parent stayed held at %s: %v", address, endOf(ctx, err)))
	}
	if resp.Msg.GetSuccess() == nil {
		return refused(parent, "the parent's hold lapsed while the fork was being made, so the fork may carry an unfinished turn")
	}
	return nil
}

// call is one standing HoldForkPoint call.
type call struct {
	stream *connect.ServerStreamForClient[zettelv1.HoldForkPointResponse]
	cancel context.CancelCauseFunc
	log    dlog.Logger
}

// end lets the call go. THE CANCEL COMES FIRST: closing a stream reads it to its
// end, which a standing hold reaches only at the serving daemon's bound.
func (c *call) end() {
	c.cancel(nil)
	if err := c.stream.Close(); err != nil {
		c.log.Debug(op, "closing the call to the serving daemon failed", dlog.Context{"cause": err.Error()})
	}
}

// unanswered is the cause of a call BOUND ended.
func unanswered(bound time.Duration) error { return fmt.Errorf("it did not answer within %s", bound) }

// endOf is what ended a call that failed with ERR: the bound CTX ran out on, or
// ERR itself.
func endOf(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

// open asks the daemon at ADDRESS about PARENT and answers its first frame's
// success, with the call still standing. BOUND bounds that frame's arrival, zero
// for a wait with no expected time.
func (p *Peers) open(ctx context.Context, address string, parent ids.WorkspaceID, msg *zettelv1.HoldForkPointRequest, bound time.Duration) (*call, *zettelv1.HoldForkPointSuccess, error) {
	msg.Workspace = &workspacev1.WorkspaceRef{Id: string(parent)}
	client := connect.NewClient[zettelv1.HoldForkPointRequest, zettelv1.HoldForkPointResponse](
		p.deps.Client, "http://"+address+zettelv1connect.ZettelHoldForkPointProcedure)
	req := connect.NewRequest(msg)
	req.Header().Set(promptroute.ForwardedHeader, "1")
	callCtx, cancel := context.WithCancelCause(ctx)
	if bound > 0 {
		arrival := time.AfterFunc(bound, func() { cancel(unanswered(bound)) })
		defer arrival.Stop()
	}
	stream, err := client.CallServerStream(callCtx, req)
	if err != nil {
		cancel(nil)
		return nil, nil, unasked(ctx, callCtx, address, parent, err)
	}
	standing := &call{stream: stream, cancel: cancel, log: p.deps.Log.With(dlog.Context{"address": address, "parent": string(parent)})}
	if !stream.Receive() {
		err := stream.Err()
		if err == nil {
			err = errors.New("it ended the call without an answer")
		}
		err = unasked(ctx, callCtx, address, parent, err)
		standing.end()
		return nil, nil, err
	}
	resp := stream.Msg()
	if success := resp.GetSuccess(); success != nil {
		return standing, success, nil
	}
	standing.end()
	switch cause := resp.GetError().GetCause().(type) {
	case *zettelv1.HoldForkPointError_NotServedHere:
		return nil, nil, fmt.Errorf("%w: the daemon at %s does not serve %q", workspace.ErrForkParentMoved, address, parent)
	case *zettelv1.HoldForkPointError_NothingFinished:
		return nil, nil, fmt.Errorf("%w: %w: the parent %q is in its conversation's first turn", workspace.ErrForkRefused, workspace.ErrForkNothingFinished, parent)
	case *zettelv1.HoldForkPointError_NoPoint:
		return nil, nil, refused(parent, cause.NoPoint.GetDetail())
	default:
		arm, ok := protoarm.Name(resp.GetError().ProtoReflect(), "cause")
		if !ok {
			return nil, nil, refused(parent, "it answered neither a point nor why there is none")
		}
		return nil, nil, refused(parent, "it answered "+string(arm))
	}
}

// unasked is the error of a call to the daemon at ADDRESS that ended with ERR
// and no answer.
func unasked(ctx, callCtx context.Context, address string, parent ids.WorkspaceID, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return callerLeft(ctx, parent)
	case promptroute.TargetGone(err):
		// A daemon that ended serves nothing, so where the parent went is read
		// again; a row still naming the ended daemon refuses the fork.
		return fmt.Errorf("%w: the daemon at %s, which served %q, no longer runs: %w", workspace.ErrForkParentMoved, address, parent, err)
	case context.Cause(callCtx) != nil:
		return unreached(address, parent, context.Cause(callCtx))
	case connect.CodeOf(err) == connect.CodeCanceled:
		// Its caller is still here, so it is that daemon's serving that ended.
		return fmt.Errorf("%w: the daemon at %s stopped serving while it was asked about %q: %w", workspace.ErrForkParentMoved, address, parent, err)
	case connect.CodeOf(err) == connect.CodeUnavailable:
		return unreached(address, parent, err)
	case connect.CodeOf(err) == connect.CodeUnimplemented:
		return refused(parent, "it runs an older version of Zettel that cannot name a fork point; fork again once the workspace has moved off it")
	}
	return fmt.Errorf("%w: the daemon serving %q at %s failed to answer: %w", workspace.ErrForkRefused, parent, address, err)
}

// callerLeft is a call whose caller, whose context is CTX, went away.
func callerLeft(ctx context.Context, parent ids.WorkspaceID) error {
	return fmt.Errorf("forkpeer: the caller went away while the daemon serving %q was asked: %w", parent, errors.Join(ctx.Err(), context.Cause(ctx)))
}

// unreached is a fork whose parent's daemon at ADDRESS no answer came from.
func unreached(address string, parent ids.WorkspaceID, err error) error {
	return fmt.Errorf("%w: the daemon serving %q at %s could not be reached: %w", workspace.ErrForkRefused, parent, address, err)
}

// refused is a fork the daemon serving PARENT gave no usable point for.
func refused(parent ids.WorkspaceID, why string) error {
	return fmt.Errorf("%w: the daemon serving %q: %s", workspace.ErrForkRefused, parent, why)
}

// recorded answers ERR, recording at ERROR one that refuses the fork. A parent
// that moved, or that has no finished turn, is an answer its caller acts on, and
// a caller that left is no failure.
func (p *Peers) recorded(ctx context.Context, address string, parent ids.WorkspaceID, err error) error {
	fields := dlog.Context{"address": address, "parent": string(parent)}
	switch {
	case err == nil, errors.Is(err, workspace.ErrForkParentMoved), errors.Is(err, workspace.ErrForkNothingFinished):
	case errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled):
		p.deps.Log.Info(op, "the caller went away while the daemon serving the fork's parent was asked", dlog.WithCause(fields, err))
	default:
		p.deps.Log.Error(op, "the daemon serving the fork's parent gave no usable fork point; the fork is refused", dlog.WithCause(fields, err))
	}
	return err
}
