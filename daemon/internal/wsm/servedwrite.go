package wsm

import (
	"context"
	"database/sql"
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

// WHAT A ROSTER DERIVES ABOUT A WORKSPACE IS ITS SERVING DAEMON'S TO WRITE: its
// last turn result, its viewed fact, its status change instant and its
// visibility. A handover runs two daemons, each deriving every workspace's
// facts for the roster it serves, and only the one that serves the workspace
// hears its session. Written by both, the daemon a workspace had left put what
// it still held over what the one it went to had just recorded.
//
// THE ROW ITSELF SAYS WHO MAY. Each of these writes reads the serving row in
// its own transaction, so no order of a write and a transfer lets the wrong
// daemon's through. A workspace no daemon serves takes any daemon's: between a
// release and the claim behind it, what is written is what the next daemon
// takes up.

// writeServed runs WRITE for each of IDS that DAEMON serves or no daemon does,
// all in one transaction. One that another daemon serves is left as it stands,
// recorded at INFO and answered as a *ServingError (joined, for several): that
// daemon's own fact stands there. An unknown workspace is ErrNotFound, and
// nothing is written.
//
// An empty DAEMON serves nothing, which is what a handle promoted from
// read-only is until it claims its first workspace.
func (s *store) writeServed(ctx context.Context, op string, fields dlog.Context, daemon InstanceID, ids []WorkspaceID, write func(ctx context.Context, tx *sql.Tx, id WorkspaceID) error) error {
	var elsewhere []*ServingError
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		elsewhere = nil
		for _, id := range ids {
			holder, err := servingHolder(ctx, tx, id)
			if err != nil {
				return err
			}
			if holder != "" && holder != daemon {
				elsewhere = append(elsewhere, &ServingError{Workspace: id, Holder: holder, Claimant: daemon})
				continue
			}
			if err := write(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	refusals := make([]error, len(elsewhere))
	for i, refusal := range elsewhere {
		s.log.Info(op, "another daemon serves the workspace, so its own fact stands and this daemon's was not written",
			dlog.Merge(fields, dlog.Context{
				dlog.KeyWorkspaceID: string(refusal.Workspace), "holder": string(refusal.Holder), "instance": string(daemon),
			}))
		refusals[i] = refusal
	}
	return errors.Join(refusals...)
}

// factWriter says which daemon a write of one workspace's fact is made as.
//
// IT IS A VALUE, NOT A FUNCTION THAT WRITES: an operation's name is followed to
// its spelling through plain calls alone
// (TestEveryStateOperationNameIsWrittenInTheSource).
type factWriter struct {
	// servingOnly refuses the write while a daemon other than daemon serves
	// the workspace (writeServed).
	servingOnly bool
	daemon      InstanceID
}

// anyDaemon writes a fact whichever daemon serves the workspace.
var anyDaemon = factWriter{}

// servingDaemon writes a fact as DAEMON, and only while no other daemon serves
// the workspace.
func servingDaemon(daemon InstanceID) factWriter {
	return factWriter{servingOnly: true, daemon: daemon}
}

// setServedFact is writeServed for one fact of one workspace, refusing a write
// that names no daemon.
func (s *store) setServedFact(ctx context.Context, op string, fields dlog.Context, daemon InstanceID, id WorkspaceID, write func(ctx context.Context, tx *sql.Tx, id WorkspaceID) error) error {
	if err := s.requireInstance(op, fields, daemon, logsite.Msg("refused a write of what a roster derived with no instance")); err != nil {
		return err
	}
	return s.writeServed(ctx, op, fields, daemon, []WorkspaceID{id}, write)
}

// servingHolder reads the instance the serving row of ID names, empty when no
// daemon serves it, and ErrNotFound for a workspace the record does not hold.
func servingHolder(ctx context.Context, q rowQuerier, id WorkspaceID) (InstanceID, error) {
	var instance sql.NullString
	if err := scanWorkspaceRow(ctx, q, id, "serving_instance", &instance); err != nil {
		return "", err
	}
	return InstanceID(instance.String), nil
}
