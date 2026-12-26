package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"zettel/daemon/internal/dlog"
)

// Standing answers workspace ID's standing, reading its remote-control mode and
// its session's terminal in one transaction.
func (s *store) Standing(ctx context.Context, id WorkspaceID) (Standing, error) {
	const op = "daemon.wsm.standing"
	var out Standing
	err := s.read(ctx, op, dlog.Context{dlog.KeyWorkspaceID: string(id)}, func(ctx context.Context) error {
		q := s.q(ctx)
		remote, err := readRemoteControl(ctx, q, id)
		if err != nil {
			return err
		}
		var kind sql.NullString
		err = q.QueryRowContext(ctx, `SELECT terminal_kind FROM sessions WHERE workspace_id = ?`, id).Scan(&kind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if kind.Valid {
			if err := checkTerminalKind(id, TerminalKind(kind.String)); err != nil {
				return &DecodeError{Table: "sessions", Row: string(id), Field: "terminal_kind", Err: err}
			}
		}
		parked := kind.Valid && TerminalKind(kind.String) == TerminalParked
		switch {
		case parked && remote.On:
			err := fmt.Errorf("wsm: workspace %s is parked with remote control on: %w", id, ErrRemoteControlOn)
			s.log.Error(op, "the workspace's standing is both parked and in remote control", dlog.Context{
				dlog.KeyWorkspaceID: string(id), "invariant_violation": "a workspace never parks with remote control on", "cause": err.Error(),
			})
			return err
		case parked:
			out = StandingParked{}
		case remote.On:
			out = StandingLiveRemote{}
		default:
			out = StandingLiveOrdinary{}
		}
		return nil
	})
	return out, err
}
