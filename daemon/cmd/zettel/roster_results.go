package main

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/rowvalues"
	"zettel/logging/logsite"
)

// resultWriter is the one write the roster's result sink makes.
type resultWriter interface {
	SetResult(ctx context.Context, id ids.WorkspaceID, daemon ids.InstanceID, result *rowvalues.TurnResult) error
}

// rosterResults is the roster's result sink: it keeps each workspace's last
// turn result durable, so a daemon that did not see a turn end -- a successor
// after a handover, a restart -- draws the row as it stood. A write that fails
// is recorded at ERROR; the roster already draws the result it reported, and
// only the next daemon's restore misses it.
func rosterResults(db resultWriter, daemon ids.InstanceID, log dlog.Logger) func(ws ids.WorkspaceID, result *rowvalues.TurnResult) error {
	return rosterWrite(log, "daemon.cmd.roster_results", logsite.Msg("could not keep the workspace's last turn result durable"),
		func(ctx context.Context, ws ids.WorkspaceID, result *rowvalues.TurnResult) error {
			return db.SetResult(ctx, ws, daemon, result)
		},
		func(result *rowvalues.TurnResult) dlog.Context {
			ctx := dlog.Context{"cleared": result == nil}
			if result != nil {
				ctx["end"] = string(result.End)
			}
			return ctx
		})
}
