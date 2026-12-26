package main

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/state/workspacestate"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
	"zettel/logging/clock"
)

// acceptHandedBound bounds an older daemon's announcement of a move to the
// newest daemon: a loopback unary answered from one state-database read and
// an in-memory insert. Its worst is an announcement made while the newest
// daemon is still busy with its own takeover: measured 2026-12-24T03:33, three
// minutes after a deploy with three test runs going, one took 85ms from the
// call to the workspace armed, 44ms of it in the handler. The bound is about
// two and a half times that. One that fires
// fails the move, which stays served where it is and is offered again.
const acceptHandedBound = 210 * time.Millisecond

// announceHanded tells the daemon at ADDRESS that OUTGOING is about to move
// WS there (rollout.Deps.AnnounceHanded), bounded by acceptHandedBound. Its
// not_newest refusal is deployapi.ErrNotNewest; any other refusal or failure is
// an error naming it.
func announceHanded(ctx context.Context, address string, ws workspacestate.Workspace, outgoing ids.InstanceID, expected deployapi.Participants) error {
	ctx, cancel := clock.System{}.WithTimeout(ctx, acceptHandedBound)
	defer cancel()
	return sendHanded(ctx, address, ws, outgoing, expected)
}

// sendHanded is announceHanded's call and its answer's reading, under
// whatever bound CTX carries.
func sendHanded(ctx context.Context, address string, ws workspacestate.Workspace, outgoing ids.InstanceID, expected deployapi.Participants) error {
	client := newDaemonClient(address)
	resp, err := client.AcceptHandedWorkspace(ctx, connect.NewRequest(&zettelv1.AcceptHandedWorkspaceRequest{
		Workspace:      ws.Ref(),
		OutgoingDaemon: string(outgoing),
		ExpectedHost:   expected.Host,
		ExpectedWeb:    expected.Web,
	}))
	if err != nil {
		return fmt.Errorf("announce the move of %s to %s (bound %s): %w", ws.ID, address, acceptHandedBound, err)
	}
	if refused := resp.Msg.GetError(); refused != nil {
		if refused.GetNotNewest() != nil {
			return deployapi.ErrNotNewest
		}
		return fmt.Errorf("the daemon at %s refused the move of %s: %v", address, ws.ID, refused)
	}
	return nil
}
