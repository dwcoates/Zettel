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
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/workspace"
)

const op = "daemon.forkpeer"

// DefaultAnswerBound bounds one answer from the serving daemon: it may first
// wait out a call standing on the parent, as a forwarded prompt does.
const DefaultAnswerBound = promptroute.DefaultForwardBound

// Deps are the peers' collaborators. All are required but AnswerBound.
type Deps struct {
	// Self is this daemon's instance.
	Self ids.InstanceID
	// Serving answers this daemon's standing toward each workspace.
	Serving promptroute.Serving
	// Row is the workspace's serving row: the instance that claimed it, nil
	// when released.
	Row func(ctx context.Context, ws ids.WorkspaceID) (*ids.InstanceID, error)
	// InstanceAddress answers a daemon instance's private address, and whether
	// it still runs.
	InstanceAddress func(instance ids.InstanceID) (string, bool, error)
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
	case deps.Self == "":
		return nil, errors.New("forkpeer: this daemon's instance is required")
	case deps.Serving == nil:
		return nil, errors.New("forkpeer: the serving standing is required")
	case deps.Row == nil:
		return nil, errors.New("forkpeer: the serving row's read is required")
	case deps.InstanceAddress == nil:
		return nil, errors.New("forkpeer: the instance address read is required")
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
// THE SERVING ROW IS READ FIRST: it names a live daemon that still drives the
// workspace whatever this daemon's own standing says of it. A row naming no
// other live daemon leaves the standing: a workspace handed on is the
// successor's, one not adopted yet is waited for, and any other is served here.
func (p *Peers) ServedBy(ctx context.Context, ws ids.WorkspaceID) (string, error) {
	owner, err := p.deps.Row(ctx, ws)
	if err != nil {
		return "", fmt.Errorf("forkpeer: read %q's serving row: %w", ws, err)
	}
	if owner != nil && *owner != "" && *owner != p.deps.Self {
		address, alive, err := p.deps.InstanceAddress(*owner)
		if err != nil {
			return "", fmt.Errorf("forkpeer: %q's serving daemon %s: %w", ws, *owner, err)
		}
		if alive {
			return address, nil
		}
	}
	standing := p.deps.Serving.Standing(ws)
	if standing == rollout.StandingNotYetAdopted {
		if standing, err = p.deps.Serving.AwaitAdopted(ctx, ws); err != nil {
			return "", fmt.Errorf("forkpeer: await the adoption of %q: %w", ws, err)
		}
	}
	switch standing {
	case rollout.StandingOwned:
		return "", nil
	case rollout.StandingTransferringAway:
		if address := p.deps.Serving.SuccessorAddress(); address != "" {
			return address, nil
		}
		return "", fmt.Errorf("forkpeer: workspace %q was handed on and no successor is named", ws)
	default:
		return "", fmt.Errorf("forkpeer: workspace %q stands %s and no daemon is named to serve it", ws, standing)
	}
}

// Probe implements workspace.ForkPeers.
func (p *Peers) Probe(ctx context.Context, address string, parent ids.WorkspaceID) error {
	ctx, cancel := context.WithTimeout(ctx, p.deps.AnswerBound)
	defer cancel()
	req := &zettelv1.HoldForkPointRequest{Purpose: &zettelv1.HoldForkPointRequest_Probe{Probe: &zettelv1.HoldForkPointProbe{}}}
	stream, success, err := p.open(ctx, address, parent, req)
	if err != nil {
		return err
	}
	defer p.shut(stream, address, parent)
	if success.GetForkable() == nil {
		return p.malformed(address, parent, "a probe was answered without saying the parent is forkable")
	}
	return nil
}

// Await implements workspace.ForkPeers. It waits as long as the parent's turn
// runs, which has no expected time: CTX, the serving daemon's end and the
// workspace's move are what end it.
func (p *Peers) Await(ctx context.Context, address string, parent ids.WorkspaceID) error {
	req := &zettelv1.HoldForkPointRequest{Purpose: &zettelv1.HoldForkPointRequest_Await{Await: &zettelv1.HoldForkPointAwait{}}}
	stream, success, err := p.open(ctx, address, parent, req)
	if err != nil {
		return err
	}
	defer p.shut(stream, address, parent)
	if success.GetForkable() == nil {
		return p.malformed(address, parent, "a wait was answered without saying the parent is forkable")
	}
	return nil
}

// Hold implements workspace.ForkPeers.
//
// THE RELEASE IS THE PROOF. The serving daemon answers it only while the hold
// still stands, so a success says the parent started no turn from the point to
// now. A hold that lapsed, or a daemon that cannot be asked, refuses the fork
// USE made.
func (p *Peers) Hold(ctx context.Context, address string, parent ids.WorkspaceID, use workspace.ForkUse) error {
	// The stream stands for as long as the hold does: the bound is on the
	// point's arrival alone.
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	arrival := time.AfterFunc(p.deps.AnswerBound, cancel)
	req := &zettelv1.HoldForkPointRequest{Purpose: &zettelv1.HoldForkPointRequest_Hold{Hold: &zettelv1.HoldForkPointHold{}}}
	stream, success, err := p.open(streamCtx, address, parent, req)
	arrival.Stop()
	if err != nil {
		return err
	}
	defer p.shut(stream, address, parent)
	held := success.GetHeld()
	if held.GetCut() == nil || held.GetHoldId() == "" {
		return p.malformed(address, parent, "a hold was answered without a point and a hold id")
	}
	if err := use(ctx, held.GetCut()); err != nil {
		return err
	}
	return p.release(context.WithoutCancel(ctx), address, parent, held.GetHoldId())
}

// release ends the hold HOLDID, answering nil only when it stood until now.
func (p *Peers) release(ctx context.Context, address string, parent ids.WorkspaceID, holdID string) error {
	ctx, cancel := context.WithTimeout(ctx, p.deps.AnswerBound)
	defer cancel()
	client := connect.NewClient[zettelv1.ReleaseForkPointRequest, zettelv1.ReleaseForkPointResponse](
		p.deps.Client, "http://"+address+zettelv1connect.ZettelReleaseForkPointProcedure)
	req := connect.NewRequest(&zettelv1.ReleaseForkPointRequest{HoldId: holdID})
	req.Header().Set(promptroute.ForwardedHeader, "1")
	resp, err := client.CallUnary(ctx, req)
	if err != nil {
		return p.unreachable(address, parent, err)
	}
	if resp.Msg.GetSuccess() == nil {
		return p.refused(address, parent, "the parent's hold lapsed while the fork was being made, so the fork may carry an unfinished turn")
	}
	return nil
}

// open asks the daemon at ADDRESS about PARENT and answers its first frame's
// success, with the stream still standing.
func (p *Peers) open(ctx context.Context, address string, parent ids.WorkspaceID, msg *zettelv1.HoldForkPointRequest) (*connect.ServerStreamForClient[zettelv1.HoldForkPointResponse], *zettelv1.HoldForkPointSuccess, error) {
	msg.Workspace = &workspacev1.WorkspaceRef{Id: string(parent)}
	client := connect.NewClient[zettelv1.HoldForkPointRequest, zettelv1.HoldForkPointResponse](
		p.deps.Client, "http://"+address+zettelv1connect.ZettelHoldForkPointProcedure)
	req := connect.NewRequest(msg)
	req.Header().Set(promptroute.ForwardedHeader, "1")
	stream, err := client.CallServerStream(ctx, req)
	if err != nil {
		return nil, nil, p.unreachable(address, parent, err)
	}
	if !stream.Receive() {
		err := stream.Err()
		p.shut(stream, address, parent)
		if err == nil {
			err = errors.New("it ended the call without an answer")
		}
		return nil, nil, p.unreachable(address, parent, err)
	}
	resp := stream.Msg()
	if success := resp.GetSuccess(); success != nil {
		return stream, success, nil
	}
	p.shut(stream, address, parent)
	switch cause := resp.GetError().GetCause().(type) {
	case *zettelv1.HoldForkPointError_NotServedHere:
		return nil, nil, fmt.Errorf("%w: the daemon at %s does not serve %q", workspace.ErrForkParentMoved, address, parent)
	case *zettelv1.HoldForkPointError_NothingFinished:
		return nil, nil, fmt.Errorf("%w: %w: the parent %q is in its conversation's first turn", workspace.ErrForkRefused, workspace.ErrForkNothingFinished, parent)
	case *zettelv1.HoldForkPointError_NoPoint:
		return nil, nil, p.refused(address, parent, cause.NoPoint.GetDetail())
	default:
		return nil, nil, p.refused(address, parent, fmt.Sprintf("it answered %T", cause))
	}
}

// shut closes a call's stream. A close that fails costs nothing: the call's
// context, which every caller cancels, ends it.
func (p *Peers) shut(stream *connect.ServerStreamForClient[zettelv1.HoldForkPointResponse], address string, parent ids.WorkspaceID) {
	if err := stream.Close(); err != nil {
		p.deps.Log.Debug(op, "closing the call to the serving daemon failed", dlog.Context{"address": address, "parent": string(parent), "cause": err.Error()})
	}
}

// unreachable records and answers a serving daemon that could not be asked.
func (p *Peers) unreachable(address string, parent ids.WorkspaceID, cause error) error {
	p.deps.Log.Error(op, "the daemon serving the fork's parent could not be reached; the fork is refused", dlog.Context{
		"address": address, "parent": string(parent), "cause": cause.Error(),
	})
	return fmt.Errorf("%w: the daemon serving %q at %s could not be reached: %w", workspace.ErrForkRefused, parent, address, cause)
}

// refused records and answers a serving daemon that gave no usable point.
func (p *Peers) refused(address string, parent ids.WorkspaceID, why string) error {
	p.deps.Log.Error(op, "the daemon serving the fork's parent gave no usable fork point; the fork is refused", dlog.Context{
		"address": address, "parent": string(parent), "cause": why,
	})
	return fmt.Errorf("%w: the daemon serving %q: %s", workspace.ErrForkRefused, parent, why)
}

// malformed is refused for an answer that breaks the contract.
func (p *Peers) malformed(address string, parent ids.WorkspaceID, why string) error {
	return p.refused(address, parent, "a malformed answer: "+why)
}
