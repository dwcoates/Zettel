package db

import (
	"context"
	"database/sql"

	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-store/internal/logging"
)

// cursorkeepalive.go: where the keep-alive lines of a cursor's file begin
// (store.v1 CursorKeepalive), and up to which offset that is known.
//
// A SET IS SERVED ONLY WHILE IT IS COMPLETE. `through` is the offset it is
// complete to, and it equals the cursor's own offset exactly then. An advance
// that states a new set puts `through` at the new offset. One that states
// "unchanged" moves it there only from the offset the cursor had, so a set that
// was already incomplete can never be declared complete again. An advance that
// states nothing leaves it behind. A store that does not know these tables
// leaves it behind too, which is what makes a rollback safe.
//
// THE LINES SIT APART FROM `through`, so an ordinary advance, which adds no
// keep-alive, writes one small row and never the lines.
//
// BOTH ROWS GO WITH THE CURSOR'S, by the foreign keys, under every build: each
// one opens its connections with foreign keys on.

const (
	cursorKeepaliveTable        = "cursor_keepalive"
	cursorKeepaliveThroughTable = "cursor_keepalive_through"
)

// cursorKeepaliveDDL creates the lines' table. `lines` is the serialized
// store.v1 CursorKeepaliveLines.
const cursorKeepaliveDDL = `CREATE TABLE IF NOT EXISTS cursor_keepalive (
  file_id TEXT PRIMARY KEY REFERENCES cursor(file_id) ON DELETE CASCADE,
  lines   BLOB NOT NULL
)`

// cursorKeepaliveThroughDDL creates the table of the offsets. It refers to the
// lines' table, so no offset can stand without the set it describes.
const cursorKeepaliveThroughDDL = `CREATE TABLE IF NOT EXISTS cursor_keepalive_through (
  file_id TEXT    PRIMARY KEY REFERENCES cursor_keepalive(file_id) ON DELETE CASCADE,
  through INTEGER NOT NULL
) WITHOUT ROWID`

// The statements over the two tables, at package scope so the suite EXPLAINs
// the production text.
const (
	// carryCursorKeepaliveSQL binds (new offset, file id, file id). It runs
	// before the cursor moves.
	carryCursorKeepaliveSQL = `UPDATE cursor_keepalive_through SET through = ?
	  WHERE file_id = ? AND through = (SELECT offset FROM cursor WHERE file_id = ?)`
	// upsertCursorKeepaliveSQL writes nothing for a set the store already holds:
	// a reader states its set whole on its first advance after every start.
	upsertCursorKeepaliveSQL = `INSERT INTO cursor_keepalive (file_id, lines) VALUES (?, ?)
	  ON CONFLICT(file_id) DO UPDATE SET lines = excluded.lines WHERE lines IS NOT excluded.lines`
	upsertCursorKeepaliveThroughSQL = `INSERT INTO cursor_keepalive_through (file_id, through) VALUES (?, ?)
	  ON CONFLICT(file_id) DO UPDATE SET through = excluded.through`
)

// carryCursorKeepalive makes an unchanged set complete to the offset the cursor
// is about to take, if it was complete to the offset the cursor has now.
func (d *DB) carryCursorKeepalive(ctx context.Context, tx *sql.Tx, c *storev1.CursorState) error {
	if c.GetKeepalive().GetUnchanged() == nil {
		return nil
	}
	result, err := tx.ExecContext(ctx, carryCursorKeepaliveSQL, c.GetOffset(), c.GetFileId(), c.GetFileId())
	if err != nil {
		return storagef(err, "carrying the keep-alive lines of cursor file_id=%q", c.GetFileId())
	}
	carried, err := result.RowsAffected()
	if err != nil {
		return storagef(err, "counting the carried keep-alive lines of cursor file_id=%q", c.GetFileId())
	}
	offset := c.GetOffset()
	d.log.LogVerbose(logging.Fields{
		Operation: "store.db.write-batch", Table: cursorKeepaliveThroughTable, FileID: c.GetFileId(), Path: c.GetPath(), Offset: &offset,
	}, "unchanged keep-alive lines complete_set_held={complete_set_held}", logging.Values{"complete_set_held": carried == 1})
	return nil
}

// storeCursorKeepalive records a newly stated set as complete to the cursor's
// offset. It runs after the cursor's row exists, which the lines' row refers to.
func storeCursorKeepalive(ctx context.Context, tx *sql.Tx, c *storev1.CursorState) error {
	lines := c.GetKeepalive().GetLines()
	if lines == nil {
		return nil
	}
	encoded, err := proto.Marshal(lines)
	if err != nil {
		return storagef(err, "encoding the keep-alive lines of cursor file_id=%q", c.GetFileId())
	}
	if _, err := tx.ExecContext(ctx, upsertCursorKeepaliveSQL, c.GetFileId(), encoded); err != nil {
		return storagef(err, "recording the keep-alive lines of cursor file_id=%q", c.GetFileId())
	}
	if _, err := tx.ExecContext(ctx, upsertCursorKeepaliveThroughSQL, c.GetFileId(), c.GetOffset()); err != nil {
		return storagef(err, "recording the offset the keep-alive lines of cursor file_id=%q are complete to", c.GetFileId())
	}
	return nil
}

// servedCursorKeepalive is a complete set as GetSidecarCursors serves it.
func servedCursorKeepalive(encoded []byte) (*storev1.CursorKeepalive, error) {
	lines := &storev1.CursorKeepaliveLines{}
	if err := proto.Unmarshal(encoded, lines); err != nil {
		return nil, err
	}
	return &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Lines{Lines: lines}}, nil
}
