package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"zettel/daemon/internal/dlog"
)

// STORED FEED ROWS ARE MOVED TO A NEWER FORM IN THE BACKGROUND, once no older
// build reads the file (alone.go), and never in a layout step: a step runs
// beside the daemons that still read the older form. The daemon goes on
// serving meanwhile, so the pass runs on a connection of its own (passstore.go)
// and holds the database's write lock for one row's replacement at a time: it
// reads, decodes, splits and compresses outside it.

// storedRowMovesDDL records each finished pass under the layout whose form it
// moved the rows to, so a later start reads one small row and is done.
const storedRowMovesDDL = `
CREATE TABLE stored_row_moves (
  layout      INTEGER PRIMARY KEY,
  finished_at INTEGER NOT NULL
);
`

// StoredRowMoves is how far this daemon's background moves of the stored rows
// have come (MoveStoredRows). Until they are over, much of the file's live data
// may be about to go.
type StoredRowMoves int32

const (
	// StoredRowsMoving says a move has not ended, or none has begun.
	StoredRowsMoving StoredRowMoves = iota
	// StoredRowsMoved says every move ended with every row in its newest form but
	// those it had to refuse, which no later pass of this daemon tries again.
	StoredRowsMoved
	// StoredRowMoveFailed says a move ended early; the next daemon goes on with
	// it.
	StoredRowMoveFailed
)

// StoredRowMoves answers how far this daemon's moves of the stored rows have
// come.
func (s *store) StoredRowMoves() StoredRowMoves { return StoredRowMoves(s.rowMoves.Load()) }

// MoveStoredRows makes EVERY background move of the stored rows, one after the
// other, and then notes how they ended (StoredRowMoves): a new move is made here,
// so that nothing that waits for the moves goes on before the last of them.
//
// A move that fails holds up no other. Each records how it ended.
func (s *store) MoveStoredRows(ctx context.Context) error {
	err := errors.Join(s.MoveMergeTestsRunOutputs(ctx), s.MoveRetiredLandingCards(ctx))
	ended := StoredRowsMoved
	if err != nil {
		ended = StoredRowMoveFailed
	}
	s.rowMoves.Store(int32(ended))
	return err
}

// rowMove is what a pass does to one stored row: leaves it, or replaces it
// with ROW and writes, in the same transaction, what BESIDE does. size is how
// many bytes the two write, as near as the pass's copies of the log need it.
type rowMove struct {
	changed bool
	row     []byte
	size    int
	beside  func(ctx context.Context, tx *sql.Tx) error
}

// moveDurableRows hands every stored feed row to EDIT and writes back each it
// changed, as the form LAYOUT introduced, under operation OP.
//
//   - A ROW REWRITTEN MEANWHILE IS NEVER LOST: the replacement is a
//     compare-and-set on the stored bytes that were read (replaceDurableRow),
//     and a row that lost it is read again.
//   - IT RESUMES WHERE IT STOPPED: a moved row reads back as one EDIT leaves
//     alone, so a pass cut short repeats no write.
//   - IT FINISHES ONCE. Every write since the statement is in the new form, so
//     once every row has been moved none is left and none appears.
//   - A ROW EDIT REFUSES is recorded at ERROR and left as it is; the others
//     are still moved, and the pass is not recorded as finished.
func (s *store) moveDurableRows(ctx context.Context, op string, layout int, edit func(key durableRowKey, raw []byte) (rowMove, error)) error {
	started := s.now()
	fields := dlog.Context{"layout": layout}
	if s.ReadOnly() {
		s.log.Error(op, "a read-only handle was asked to move stored feed rows; none is moved", withError(fields, ErrReadOnly))
		return fmt.Errorf("wsm: move stored feed rows to layout %d: %w", layout, ErrReadOnly)
	}
	finished := false
	err := s.read(ctx, op, fields, func(ctx context.Context) error {
		alone, err := readsOnlyFrom(ctx, s.q(ctx), layout)
		if err != nil {
			return err
		}
		if !alone {
			return fmt.Errorf("wsm: an older build can still read the stored feed rows; none is moved to layout %d", layout)
		}
		return s.q(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM stored_row_moves WHERE layout = ?)`, layout).Scan(&finished)
	})
	if err != nil {
		return err // recorded by the read
	}
	if finished {
		s.log.Debug(op, "the stored feed rows were all moved before", fields)
		return nil
	}
	pass, closePass, err := s.passStore(ctx, op, fields)
	if err != nil {
		return err // recorded by the open
	}
	defer closePass()
	var keys []durableRowKey
	if err := pass.read(ctx, op, fields, func(ctx context.Context) (err error) {
		keys, err = durableRowKeys(ctx, pass.q(ctx))
		return err
	}); err != nil {
		return err
	}
	moved, refused, err := pass.moveEachDurableRow(ctx, op, fields, keys, edit)
	if err != nil {
		// What failed recorded its cause.
		s.log.Info(op, "the move of the stored feed rows ended early; the next start goes on with it", withError(dlog.Merge(fields, dlog.Context{"moved": moved, "rows": len(keys)}), err))
		return err
	}
	fields["rows"], fields["moved"], fields["refused"], fields["took_ms"] = len(keys), moved, refused, s.now().Sub(started).Milliseconds()
	if refused > 0 {
		s.log.Info(op, "moved the stored feed rows but for those refused; the next start tries them again", fields)
		return nil
	}
	// THE FINISH IS THE DAEMON'S OWN WRITE, flushed with every move before it.
	if err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO stored_row_moves (layout, finished_at) VALUES (?, ?) ON CONFLICT (layout) DO NOTHING`, layout, s.now().UnixNano())
		return err
	}); err != nil {
		return err
	}
	s.log.Info(op, "moved every stored feed row to its newer form", fields)
	return nil
}

// moveEachDurableRow moves the rows at KEYS one by one, answering how many it
// moved and how many EDIT refused. It ends at the first that could not be read
// or written.
func (s *store) moveEachDurableRow(ctx context.Context, op string, fields dlog.Context, keys []durableRowKey, edit func(key durableRowKey, raw []byte) (rowMove, error)) (moved, refused int, err error) {
	uncopied := 0
	for _, key := range keys {
		written, err := s.moveDurableRow(ctx, op, key, edit)
		var refusal *rowRefusedError
		switch {
		case errors.As(err, &refusal):
			refused++
			s.log.Error(op, "a stored feed row could not be moved and is left as it is", withError(dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: key.workspace, "row": key.row}), refusal.err))
		case err != nil:
			return moved, refused, err
		case written > 0:
			moved++
			if uncopied += written; uncopied < copyLogAt {
				continue
			}
			if err := s.copyLog(ctx, op, fields); err != nil {
				return moved, refused, err
			}
			uncopied = 0
		}
	}
	return moved, refused, nil
}

// besideRowBytes is what one row's transaction writes besides the row and its
// output: the pages of the tables and indexes it touches.
const besideRowBytes = 16 * 4096

// rowRefusedError is a stored row EDIT could not carry to the newer form.
type rowRefusedError struct{ err error }

func (e *rowRefusedError) Error() string {
	return "wsm: the stored feed row cannot be moved: " + e.err.Error()
}
func (e *rowRefusedError) Unwrap() error { return e.err }

// moveDurableRow moves the one row at KEY, answering how many bytes that wrote,
// 0 for a row that was not moved: one deleted meanwhile, or that EDIT leaves
// alone.
//
// THE READ IS REPEATED ONLY FOR A ROW SOMETHING ELSE JUST WROTE, and what
// writes it now writes the newer form, so the second read finds nothing to
// move.
func (s *store) moveDurableRow(ctx context.Context, op string, key durableRowKey, edit func(key durableRowKey, raw []byte) (rowMove, error)) (written int, err error) {
	fields := dlog.Context{dlog.KeyWorkspaceID: key.workspace, "row": key.row}
	for {
		var raw []byte
		found := false
		err := s.read(ctx, op, fields, func(ctx context.Context) error {
			err := s.q(ctx).QueryRowContext(ctx, `SELECT row FROM durable_feed_rows WHERE workspace_id = ? AND row_id = ?`, key.workspace, key.row).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			found = err == nil
			return err
		})
		if err != nil || !found {
			return 0, err
		}
		move, err := edit(key, raw)
		if err != nil {
			return 0, &rowRefusedError{err: err}
		}
		if !move.changed {
			return 0, nil
		}
		replaced := false
		err = s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			if replaced, err = replaceDurableRow(ctx, tx, key, raw, move.row); err != nil || !replaced {
				return err
			}
			return move.beside(ctx, tx)
		})
		if err != nil {
			return 0, err
		}
		if replaced {
			return move.size + besideRowBytes, nil
		}
		s.log.Debug(op, "a stored feed row was rewritten while it was being moved; it is read again", fields)
	}
}
