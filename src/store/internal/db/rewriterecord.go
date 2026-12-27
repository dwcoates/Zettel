package db

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// rewriterecord.go: which rows of the live file changed while it is copied.
//
// SQLite's pre-update hook, on the one write connection, reports every row a
// statement is about to insert, change or delete. The recorder notes its table
// and rowid and nothing else: the copy reads the row itself, in a snapshot. So
// noting too much is harmless, and a write that is rolled back stays noted.
//
// NOTHING HERE FAILS A WRITE. A change the recorder cannot follow, and a set
// that reaches its bound, end the rewrite at its next part; the write goes on.

// errTooManyChanges ends a rewrite whose set of changed rows reached its bound.
var errTooManyChanges = errors.New("the rows changed during the copy reached the bound on how many are remembered")

// errRowidMoved ends a rewrite when a statement changed a row's own rowid. The
// driver hands the hook the new rowid cut to 32 bits, so the row's new place is
// not known. No statement of the store moves one.
var errRowidMoved = errors.New("a write moved a row to another rowid, which the copy cannot follow")

// errWriteConnectionReplaced ends a rewrite whose hook is gone: database/sql
// put another connection in the place of the one the hook was set on.
var errWriteConnectionReplaced = errors.New("the write connection is no longer the one whose changes are recorded")

// errWrittenElsewhere ends a rewrite when another connection committed to the
// live file. The hook sees the store's own writes alone, so what the other one
// changed is not known.
var errWrittenElsewhere = errors.New("another connection, such as a shell, wrote to the database during the copy")

// changedRows are rowids by table.
type changedRows map[string]map[int64]struct{}

// count is how many rows the set holds.
func (c changedRows) count() int {
	var n int
	for _, rows := range c {
		n += len(rows)
	}
	return n
}

// changeRecorder is the set of rows changed since it was last taken.
type changeRecorder struct {
	bound int
	// conn is the driver connection the hook was set on.
	conn any
	// version is the write connection's data version, which SQLite moves when
	// another connection commits and not for its own commits.
	version int64

	mu     sync.Mutex
	rows   changedRows
	held   int
	failed error
}

// note is the hook. It runs inside the write that is about to change the row.
func (r *changeRecorder) note(change sqlite.SQLitePreUpdateData) {
	// A connection's temporary tables are no part of the file.
	if change.DatabaseName != "main" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != nil {
		return
	}
	if change.Op == sqlite3.SQLITE_UPDATE && int32(change.OldRowID) != int32(change.NewRowID) {
		r.fail(fmt.Errorf("%w: table %s, rowid %d", errRowidMoved, change.TableName, change.OldRowID))
		return
	}
	rows := r.rows[change.TableName]
	if rows == nil {
		rows = map[int64]struct{}{}
		r.rows[change.TableName] = rows
	}
	// OldRowID is the row's own rowid for an insert too.
	if _, noted := rows[change.OldRowID]; noted {
		return
	}
	if r.held >= r.bound {
		r.fail(fmt.Errorf("%w: %d", errTooManyChanges, r.bound))
		return
	}
	rows[change.OldRowID] = struct{}{}
	r.held++
}

// fail ends the recording and lets go of the set. The caller holds mu.
func (r *changeRecorder) fail(err error) {
	r.failed, r.rows, r.held = err, nil, 0
}

// take answers the rows changed since the last take and starts a new set. The
// caller holds the write slot, so no write is half noted.
func (r *changeRecorder) take() (changedRows, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != nil {
		return nil, r.failed
	}
	taken := r.rows
	r.rows, r.held = changedRows{}, 0
	return taken, nil
}

// onWriteConnection runs f on the one write connection's driver connection. The
// caller holds the write slot, so the connection is free.
func (d *DB) onWriteConnection(ctx context.Context, f func(driverConn any) error) error {
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return err
	}
	return errors.Join(conn.Raw(f), conn.Close())
}

// preUpdateHooker is the driver connection's own way to set the hook.
type preUpdateHooker interface {
	RegisterPreUpdateHook(sqlite.PreUpdateHookFn)
}

// recordChanges sets the hook and answers the recorder it feeds.
func (d *DB) recordChanges(ctx context.Context, bound int) (*changeRecorder, error) {
	if err := d.acquireSlot(ctx, WriteBulk); err != nil {
		return nil, err
	}
	defer d.writes.release()
	recorder := &changeRecorder{bound: bound, rows: changedRows{}}
	err := d.onWriteConnection(ctx, func(driverConn any) error {
		hooker, ok := driverConn.(preUpdateHooker)
		if !ok {
			return fmt.Errorf("the driver connection %T has no pre-update hook", driverConn)
		}
		recorder.conn = driverConn
		hooker.RegisterPreUpdateHook(recorder.note)
		return nil
	})
	if err != nil {
		return nil, storagef(err, "recording the rows that change during the rewrite")
	}
	if recorder.version, err = d.dataVersion(ctx); err != nil {
		return nil, errors.Join(err, d.onWriteConnection(ctx, unhook))
	}
	return recorder, nil
}

// dataVersion reads the write connection's data version. The caller holds the
// write slot.
func (d *DB) dataVersion(ctx context.Context) (version int64, err error) {
	if err := d.sql.QueryRowContext(ctx, `PRAGMA main.data_version`).Scan(&version); err != nil {
		return 0, storagef(err, "reading whether another connection wrote to the database")
	}
	return version, nil
}

// stillRecorded fails when the recorder may have missed a change since it began:
// the write connection is another than the one the hook was set on, or another
// connection has written to the file. The caller holds the write slot.
func (d *DB) stillRecorded(ctx context.Context, recorder *changeRecorder) error {
	if err := d.onWriteConnection(ctx, func(driverConn any) error {
		if driverConn != recorder.conn {
			return errWriteConnectionReplaced
		}
		return nil
	}); err != nil {
		return err
	}
	version, err := d.dataVersion(ctx)
	if err != nil {
		return err
	}
	if version != recorder.version {
		return errWrittenElsewhere
	}
	return nil
}

// unhook takes the recorder's hook off the connection it was set on.
func unhook(driverConn any) error {
	driverConn.(preUpdateHooker).RegisterPreUpdateHook(nil)
	return nil
}

// stopRecording takes the hook off the write connection, unless a swap has put
// another in its place and taken it off itself.
func (d *DB) stopRecording(ctx context.Context, recorder *changeRecorder) error {
	if err := d.acquireSlot(ctx, WriteBulk); err != nil {
		return err
	}
	defer d.writes.release()
	return d.onWriteConnection(ctx, func(driverConn any) error {
		if driverConn != recorder.conn {
			return nil
		}
		return unhook(driverConn)
	})
}
