package main

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/logging/logsite"
)

// visibilityWriter is the write the roster's visibility sink makes.
type visibilityWriter interface {
	SetVisibilities(ctx context.Context, daemon ids.InstanceID, changes map[ids.WorkspaceID]visibilitystate.Visibility) error
}

// rosterVisibility keeps one workspace's visibility durable, so a boot or a
// deploy reads it before it allocates anything (workspacestate.Workspace.Visibility). A
// failed write is recorded at ERROR; the roster already gates on the live
// value, and only the next boot reads the stale one.
func rosterVisibility(db visibilityWriter, daemon ids.InstanceID, log dlog.Logger) func(ws ids.WorkspaceID, v visibilitystate.Visibility) error {
	return rosterWrite(log, "daemon.cmd.roster_visibilities", logsite.Msg("could not keep the workspace's visibility durable"),
		func(ctx context.Context, ws ids.WorkspaceID, v visibilitystate.Visibility) error {
			return db.SetVisibilities(ctx, daemon, map[ids.WorkspaceID]visibilitystate.Visibility{ws: v})
		},
		func(v visibilitystate.Visibility) dlog.Context { return dlog.Context{"visibility": v.String()} })
}

// rosterVisibilities keeps the visibility of every workspace in the changes it
// is given durable in one transaction (rosterWriteTogether), and answers each
// workspace whose write failed with why.
func rosterVisibilities(db visibilityWriter, daemon ids.InstanceID, log dlog.Logger) func(changes map[ids.WorkspaceID]visibilitystate.Visibility) map[ids.WorkspaceID]error {
	return rosterWriteTogether(log, "daemon.cmd.roster_visibilities", logsite.Msg("could not keep the workspaces' visibilities durable"),
		func(ctx context.Context, changes map[ids.WorkspaceID]visibilitystate.Visibility) error {
			return db.SetVisibilities(ctx, daemon, changes)
		},
		rosterVisibility(db, daemon, log))
}
