package wsm

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// rowScanner is one row as a read decodes it: a single-row query's, or one of
// a many-row read's.
type rowScanner interface{ Scan(...any) error }

// rowsOf is THE ONE READ of one kind of row for several named workspaces: the
// query QUERY spells around the IN list of IDS, every row decoded with SCAN and
// kept under its workspace. It is one statement whatever IDS holds, and none for
// no workspace. It is all-or-nothing: a row that will not decode fails the read.
// A workspace with no row is absent from the answer, never filled in.
func rowsOf[T any](ctx context.Context, s *store, op string, fields dlog.Context, ids []WorkspaceID, query func(list string) string, scan func(rowScanner) (WorkspaceID, T, error)) (map[WorkspaceID]T, error) {
	out := make(map[WorkspaceID]T, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	type kept struct {
		id  WorkspaceID
		row T
	}
	err := s.read(ctx, op, fields, func(ctx context.Context) error {
		list, args := inList(ids)
		rows, err := sqlrows.ListRows(ctx, s.q(ctx), query(list), func(r interface{ Scan(...any) error }) (kept, error) {
			id, row, err := scan(r)
			return kept{id: id, row: row}, err
		}, args...)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out[r.id] = r.row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
