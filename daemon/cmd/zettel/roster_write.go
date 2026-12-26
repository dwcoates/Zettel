package main

import (
	"context"
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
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
// is gone (wsm.ErrNotFound): no daemon will restore that workspace, so nothing
// is lost. It is recorded at INFO with the same fields.
//
// A WORKSPACE ANOTHER DAEMON SERVES KEEPS THAT DAEMON'S FACT
// (*wsm.ServingError), which the store recorded as it refused this one.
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
		var elsewhere *wsm.ServingError
		if errors.As(err, &elsewhere) {
			return nil
		}
		ctx := fields(v)
		ctx[dlog.KeyWorkspaceID], ctx["cause"] = string(ws), err.Error()
		if errors.Is(err, wsm.ErrNotFound) {
			log.Info(op, "the workspace was forgotten before its change was kept durable; no daemon restores it, so nothing is lost", ctx)
			return nil
		}
		log.Log(dlog.LevelError, op, message, ctx)
		return err
	}
}
