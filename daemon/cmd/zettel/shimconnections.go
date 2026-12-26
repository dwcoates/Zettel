package main

import (
	"context"

	"zettel/daemon/internal/boot"
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/revision"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/workspace"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"
)

// Each component names a shim connection by the calls it makes of one, so a
// connection that passes between two of them is read here under the other's
// interface. Every connection in the daemon is one the shim supervisor made
// (shimclient.Client), which answers them all.

// The build fails where the supervisor's connection stops answering one of them.
var (
	_ workspace.ShimClient  = shimclient.Client(nil)
	_ rollout.ShimClient    = shimclient.Client(nil)
	_ sessionwatcher.Client = shimclient.Client(nil)
	_ revision.Shim         = shimclient.Client(nil)
	_ boot.ShimClient       = shimclient.Client(nil)
)

// connectionAs reads one connection as another component asks it. No connection
// stays no connection.
func connectionAs[T any](connection any) T {
	if connection == nil {
		var none T
		return none
	}
	return connection.(T)
}

// fleetSupervisor is the shim supervisor as the fleet asks it.
type fleetSupervisor struct{ shimclient.Supervisor }

// Spawn starts a shim (workspace.Supervisor).
func (s fleetSupervisor) Spawn(ctx context.Context, spec workspace.ShimSpec) (workspace.ShimClient, error) {
	return s.Supervisor.Spawn(ctx, shimclient.Spec(spec))
}

// Adopt dials a running shim (workspace.Supervisor).
func (s fleetSupervisor) Adopt(ctx context.Context, ws ids.WorkspaceID, workspaceDir, udsPath string) (workspace.ShimClient, error) {
	return s.Supervisor.Adopt(ctx, ws, workspaceDir, udsPath)
}

// bootSupervisor is the shim supervisor as the boot sequence asks it.
type bootSupervisor struct{ shimclient.Supervisor }

// Adopt dials a running shim (boot.Supervisor).
func (s bootSupervisor) Adopt(ctx context.Context, ws ids.WorkspaceID, workspaceDir, udsPath string) (boot.ShimClient, error) {
	return s.Supervisor.Adopt(ctx, ws, workspaceDir, udsPath)
}

// installAdopted hands the fleet each connection the boot sequence adopted.
func installAdopted(fleet *workspace.Fleet) boot.AdoptFunc {
	return func(ctx context.Context, ws ids.WorkspaceID, client boot.ShimClient) error {
		return fleet.Install(ctx, ws, connectionAs[workspace.ShimClient](client))
	}
}

// revisionShims is the fleet as a revision asks it.
type revisionShims struct{ fleet *workspace.Fleet }

// Client answers the workspace's live shim (revision.Shims).
func (s revisionShims) Client(ws ids.WorkspaceID) (revision.Shim, bool) {
	client, live := s.fleet.Client(ws)
	return connectionAs[revision.Shim](client), live
}

// rolloutFleet is the fleet as the rollout asks it (rollout.ShimFleet): the
// fleet's own methods, with the connections they pass read as the rollout's.
type rolloutFleet struct{ *workspace.Fleet }

// Client answers the workspace's live connection.
func (f rolloutFleet) Client(ws ids.WorkspaceID) (rollout.ShimClient, bool) {
	client, live := f.Fleet.Client(ws)
	return connectionAs[rollout.ShimClient](client), live
}

// Prelaunch starts the replacement shim.
func (f rolloutFleet) Prelaunch(ctx context.Context, ws ids.WorkspaceID) (rollout.ShimClient, error) {
	client, err := f.Fleet.Prelaunch(ctx, ws)
	return connectionAs[rollout.ShimClient](client), err
}

// Install makes the replacement the workspace's shim.
func (f rolloutFleet) Install(ctx context.Context, ws ids.WorkspaceID, c rollout.ShimClient) error {
	return f.Fleet.Install(ctx, ws, connectionAs[workspace.ShimClient](c))
}

// TakeUp moves the workspace's running session onto the replacement.
func (f rolloutFleet) TakeUp(ctx context.Context, ws ids.WorkspaceID, c rollout.ShimClient, detached *shimv1.DetachedSession) error {
	return f.Fleet.TakeUp(ctx, ws, connectionAs[workspace.ShimClient](c), detached)
}

// Adopt takes the workspace's running shim.
func (f rolloutFleet) Adopt(ctx context.Context, ws ids.WorkspaceID) (rollout.ShimClient, error) {
	client, err := f.Fleet.Adopt(ctx, ws)
	return connectionAs[rollout.ShimClient](client), err
}

// Resume resumes the workspace's session on the replacement.
func (f rolloutFleet) Resume(ctx context.Context, ws ids.WorkspaceID, c rollout.ShimClient) (deployapi.Resumed, error) {
	return f.Fleet.Resume(ctx, ws, connectionAs[workspace.ShimClient](c))
}

// AdoptParked takes the running shim of a workspace parked at its cold gate.
func (f rolloutFleet) AdoptParked(ctx context.Context, ws ids.WorkspaceID, cold *conversationv1.SessionCold) (rollout.ShimClient, error) {
	client, err := f.Fleet.AdoptParked(ctx, ws, cold)
	return connectionAs[rollout.ShimClient](client), err
}
