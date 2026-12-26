package main

import (
	"context"
	"errors"
	"maps"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
)

// rosterWrite is the one shape of a roster sink that keeps a change durable:
// it writes each change through WRITE and records a write that fails at ERROR
// under OP with MESSAGE, naming the workspace, the cause, and the change's own
// FIELDS. A failed write changes nothing the roster draws, which already reads
// the live value; only the next daemon's restore misses it.
//
// A WORKSPACE FORGOTTEN BEFORE ITS WRITE RAN IS NO FAILURE. The writes are made
// off the roster's callers (rosterWrites), so a change the roster reported just
// before the workspace was forgotten reaches the state database after its row
// is gone (state.ErrNotFound): no daemon will restore that workspace, so nothing
// is lost. It is recorded at INFO with the same fields.
//
// A WORKSPACE ANOTHER DAEMON SERVES KEEPS THAT DAEMON'S FACT
// (*sessionstate.ServingError), which the store recorded as it refused this one.
//
// Only a write that failed answers an error: for either of the two above there
// is nothing left to write.
func rosterWrite[V any](
	log dlog.Logger,
	op string,
	message logsite.Message,
	write func(ctx context.Context, ws ids.WorkspaceID, v V) error,
	fields func(v V) dlog.Context,
) func(ws ids.WorkspaceID, v V) error {
	return func(ws ids.WorkspaceID, v V) error {
		err := write(context.Background(), ws, v)
		if err == nil {
			return nil
		}
		var elsewhere *sessionstate.ServingError
		if errors.As(err, &elsewhere) {
			return nil
		}
		ctx := fields(v)
		ctx[dlog.KeyWorkspaceID], ctx["cause"] = string(ws), err.Error()
		if errors.Is(err, state.ErrNotFound) {
			log.Info(op, "the workspace was forgotten before its change was kept durable; no daemon restores it, so nothing is lost", ctx)
			return nil
		}
		log.Log(dlog.LevelError, op, message, ctx)
		return err
	}
}

// rosterWriteTogether is the shape of a roster sink that keeps the changes of
// many workspaces durable IN ONE TRANSACTION, through WRITE: a daemon that takes
// a whole roster up hands over every workspace's at once, and one write of each
// held the state database's writing connection once per workspace. It answers
// each workspace whose write failed with why. A change alone is ONE's to write
// (rosterWrite).
//
// A WORKSPACE FORGOTTEN BEFORE THE WRITE RAN UNDOES ALL OF IT
// (state.ErrNotFound), and says nothing of the others, so each change is then
// written by itself, through ONE. Any other failure is the store's, for all of
// them, and is recorded once at ERROR under OP with MESSAGE. A workspace another
// daemon serves keeps that daemon's fact, the others written.
func rosterWriteTogether[V any](
	log dlog.Logger,
	op string,
	message logsite.Message,
	write func(ctx context.Context, changes map[ids.WorkspaceID]V) error,
	one func(ws ids.WorkspaceID, v V) error,
) func(changes map[ids.WorkspaceID]V) map[ids.WorkspaceID]error {
	return func(changes map[ids.WorkspaceID]V) map[ids.WorkspaceID]error {
		failed := make(map[ids.WorkspaceID]error)
		if len(changes) > 1 {
			err := write(context.Background(), changes)
			var elsewhere *sessionstate.ServingError
			if err == nil || errors.As(err, &elsewhere) {
				return nil
			}
			if !errors.Is(err, state.ErrNotFound) {
				log.Log(dlog.LevelError, op, message, dlog.Context{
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
