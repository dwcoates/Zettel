package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/protoarm"
	"zettel/logging/clock"
)

// errPredatesLinkFollowed is the refusal of a daemon whose build knows no
// followed link.
var errPredatesLinkFollowed = errors.New("the daemon asked is of a build that knows no followed link")

// tellLinkFollowed tells the daemon that serves SOURCE that the reader followed
// a link in its page AT, which is the user's interaction with it: SOURCE is
// viewed and most recent (workspace.Verbs.RecordLinkFollowed). RPC is the
// click's own, for the record.
//
// THE CLICK NEVER WAITS FOR IT. The telling is work of its own, and each click
// begins it by a defer, so the click's outcome is decided first; AT, taken as
// the click arrived, is what places it before the switch the click made.
//
// ONLY THE SERVING DAEMON VIEWS A WORKSPACE, so while a handover has two running
// the telling goes to that one, and follows the workspace when it moves on the
// way (promptroute.Follow). A view no daemon took is an ERROR record: it
// is told once, and nothing sends it again. A serving daemon of a build older
// than the telling is INFO: it is expected during the one deploy that brings the
// telling, and that view is lost. Close ends one still under way as
// such a record, once the exit has waited for it (AwaitLinksTold).
func (s *server) tellLinkFollowed(rpc string, source resolved, at time.Time) {
	ws := source.Record.ID
	told := s.linksTelling.Begin()
	inflight.ForWorkspace(string(ws)).Go(func() {
		defer told()
		fields := dlog.Context{"at": at.UTC()}
		err := promptroute.Follow(s.life, s.deps.Rollout, s.deps.ServingElsewhere, ws, func(address string) error {
			fields["target"] = address
			if address != "" {
				return s.sendLinkFollowed(address, ws, at)
			}
			err := s.deps.Verbs.RecordLinkFollowed(s.life, ws, at)
			if _, elsewhere := workspaceapi.StandingRefusal(err); elsewhere {
				return promptroute.MovedAway(err)
			}
			return err
		}, func(err error) {
			source.Log.Info(rpc, "the daemon told of the followed link no longer serves its workspace; where it went is read again", dlog.WithCause(fields, err))
		})
		if errors.Is(err, errPredatesLinkFollowed) {
			source.Log.Info(rpc, "the daemon that serves the followed link's workspace is of an older build with no way to be told of one; the workspace is not viewed by it", dlog.WithCause(fields, err))
			return
		}
		if err != nil {
			source.Log.Error(rpc, "the followed link was not recorded as the user's interaction; its workspace is not viewed by it", dlog.WithCause(fields, err))
			return
		}
		source.Log.Info(rpc, "recorded the followed link as the user's interaction with the workspace", fields)
	})
}

// AwaitLinksTold implements Server.
func (s *server) AwaitLinksTold(bound time.Duration) bool {
	ctx, cancel := clock.System{}.WithTimeout(context.Background(), bound)
	defer cancel()
	return s.linksTelling.AwaitIdle(ctx) == nil
}

// sendLinkFollowed tells the daemon at ADDRESS that the reader followed a link
// in WS's page AT.
func (s *server) sendLinkFollowed(address string, ws ids.WorkspaceID, at time.Time) error {
	// The bound is a daemon's own prompt's, whose serving daemon likewise may
	// first wait out its adoption of the workspace.
	const bound = promptroute.DefaultForwardBound
	resp, err := daemonpeers.Ask[zettelv1.ReportUserInteractionRequest, zettelv1.ReportUserInteractionResponse](
		s.life, s.deps.Forward, address, zettelv1connect.ZettelReportUserInteractionProcedure, bound,
		&zettelv1.ReportUserInteractionRequest{
			Workspace: &workspacev1.WorkspaceRef{Id: string(ws)},
			Interaction: &zettelv1.UserInteraction{Kind: &zettelv1.UserInteraction_LinkFollowed{
				LinkFollowed: &zettelv1.UserInteractionLinkFollowed{FollowedAtMs: at.UnixMilli()},
			}},
		})
	// An older build reads the arm as an interaction with no kind, and refuses
	// the request as invalid. Nothing else of this one can be: the workspace is
	// resolved and the instant is always set.
	if connect.CodeOf(err) == connect.CodeInvalidArgument {
		return fmt.Errorf("tell %s of a link followed in %q: %w: %w", address, ws, errPredatesLinkFollowed, err)
	}
	if err != nil {
		return fmt.Errorf("tell %s of a link followed in %q (bound %s): %w", address, ws, bound, err)
	}
	if resp.GetSuccess() != nil {
		return nil
	}
	arm, named := protoarm.Name(resp.GetError().ProtoReflect(), "cause")
	if !named {
		return fmt.Errorf("tell %s of a link followed in %q: it answered no outcome this build knows", address, ws)
	}
	refused := errors.New("the daemon asked refused it: " + string(arm))
	switch resp.GetError().GetCause().(type) {
	case *zettelv1.ReportUserInteractionError_TransferringAway, *zettelv1.ReportUserInteractionError_NotYetAdopted:
		return promptroute.MovedAway(refused)
	}
	return fmt.Errorf("tell %s of a link followed in %q: %w", address, ws, refused)
}

// recordReportedInteraction hands the verbs the interaction U that a client, or
// another daemon for a followed link, reported with WS.
func (s *server) recordReportedInteraction(ctx context.Context, ws ids.WorkspaceID, u *zettelv1.UserInteraction) error {
	if followed := u.GetLinkFollowed(); followed != nil {
		return s.deps.Verbs.RecordLinkFollowed(ctx, ws, time.UnixMilli(followed.GetFollowedAtMs()))
	}
	return s.deps.Verbs.RecordInteraction(ctx, ws, interactionOf(u))
}
