package main

import (
	"context"
	"errors"
	"maps"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
	"zettel/logging/logsite"
)

// visibilityWriter is the write the roster's visibility sink makes.
type visibilityWriter interface {
	SetVisibilities(ctx context.Context, daemon wsm.InstanceID, changes map[wsm.WorkspaceID]wsm.Visibility) error
}

// rosterVisibility keeps one workspace's visibility durable, so a boot or a
// deploy reads it before it allocates anything (wsm.Workspace.Visibility). A
// failed write is recorded at ERROR; the roster already gates on the live
// value, and only the next boot reads the stale one.
func rosterVisibility(db visibilityWriter, daemon ids.InstanceID, log dlog.Logger) func(ws ids.WorkspaceID, v wsm.Visibility) error {
	return rosterWrite(log, "daemon.cmd.roster_visibilities", logsite.Msg("could not keep the workspace's visibility durable"),
		func(ctx context.Context, ws ids.WorkspaceID, v wsm.Visibility) error {
			return db.SetVisibilities(ctx, daemon, map[wsm.WorkspaceID]wsm.Visibility{ws: v})
		},
		func(v wsm.Visibility) dlog.Context { return dlog.Context{"visibility": v.String()} })
}

// rosterVisibilities keeps the visibility of every workspace in the changes it
// is given durable, IN ONE TRANSACTION: a daemon that takes a whole roster up
// hands over every workspace's at once, and one write of each held the state
// database's writing connection once per workspace. It answers each workspace
// whose write failed with why.
//
// A WORKSPACE FORGOTTEN BEFORE THE WRITE RAN UNDOES ALL OF IT
// (wsm.ErrNotFound), and says nothing of the others, so each change is then
// written by itself, as a change alone is (rosterVisibility). Any other failure
// is the store's, for all of them, and is recorded once. A workspace another
// daemon serves keeps that daemon's fact, the others written (rosterWrite).
func rosterVisibilities(db visibilityWriter, daemon ids.InstanceID, log dlog.Logger) func(changes map[ids.WorkspaceID]wsm.Visibility) map[ids.WorkspaceID]error {
	one := rosterVisibility(db, daemon, log)
	return func(changes map[ids.WorkspaceID]wsm.Visibility) map[ids.WorkspaceID]error {
		failed := make(map[ids.WorkspaceID]error)
		if len(changes) > 1 {
			err := db.SetVisibilities(context.Background(), daemon, changes)
			var elsewhere *wsm.ServingError
			if err == nil || errors.As(err, &elsewhere) {
				return nil
			}
			if !errors.Is(err, wsm.ErrNotFound) {
				log.Error("daemon.cmd.roster_visibilities", "could not keep the workspaces' visibilities durable", dlog.Context{
					"workspaces": slices.Sorted(maps.Keys(changes)), "cause": err.Error(),
				})
				for ws := range changes {
					failed[ws] = err
				}
				return failed
			}
		}
		for ws, v := range changes {
			if err := one(ws, v); err != nil {
				failed[ws] = err
			}
		}
		return failed
	}
}
