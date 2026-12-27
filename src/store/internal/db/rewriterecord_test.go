package db

import (
	"errors"
	"testing"
)

// startRecording records changes on a store until the test ends.
func startRecording(t *testing.T, d *DB, bound int) *changeRecorder {
	t.Helper()
	recorder, err := d.recordChanges(ctx(), bound)
	if err != nil {
		t.Fatalf("recordChanges: %v", err)
	}
	t.Cleanup(func() {
		if err := d.stopRecording(ctx(), recorder); err != nil {
			t.Errorf("stopRecording: %v", err)
		}
	})
	return recorder
}

func TestTheRecorderNotesTheRowOfEveryKindOfWrite(t *testing.T) {
	const big = int64(1) << 40
	for _, tt := range []struct {
		name  string
		write string
		want  []int64
	}{
		{"an insert past 32 bits", `INSERT INTO cursor (rowid, file_id, path, offset, updated_at_ms) VALUES (1099511627777, 'new', 'p', 0, 0)`, []int64{big + 1}},
		{"an update of a row past 32 bits", `UPDATE cursor SET offset = 9 WHERE file_id = 'big'`, []int64{big}},
		{"a delete", `DELETE FROM cursor WHERE file_id = 'one'`, []int64{1}},
		{"a delete of every row", `DELETE FROM cursor`, []int64{1, 2, big}},
		{"a changed key", `UPDATE cursor SET file_id = 'renamed' WHERE file_id = 'two'`, []int64{2}},
		{"a replace, with the row it removes", `INSERT OR REPLACE INTO cursor (rowid, file_id, path, offset, updated_at_ms) VALUES (7, 'one', 'p', 0, 0)`, []int64{1, 7}},
		{"a write rolled back", `BEGIN; DELETE FROM cursor WHERE file_id = 'one'; ROLLBACK`, []int64{1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			mustExec(t, d, `INSERT INTO cursor (rowid, file_id, path, offset, updated_at_ms) VALUES (1, 'one', 'p', 0, 0), (2, 'two', 'p', 0, 0), (?, 'big', 'p', 0, 0)`, big)
			recorder := startRecording(t, d, 100)

			// Act
			mustExec(t, d, tt.write)

			// Assert
			changed, err := recorder.take()
			if err != nil {
				t.Fatalf("take: %v", err)
			}
			if changed.count() != len(tt.want) {
				t.Fatalf("changed = %v, want the rows %v of cursor", changed, tt.want)
			}
			for _, rowid := range tt.want {
				if _, noted := changed["cursor"][rowid]; !noted {
					t.Errorf("row %d is not noted: %v", rowid, changed)
				}
			}
		})
	}
}

// A row a foreign key takes along is a change like any other: the second file is
// written without foreign keys.
func TestTheRecorderNotesTheRowsACascadeDeletes(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	mustExec(t, d, `INSERT INTO cursor (rowid, file_id, path, offset, updated_at_ms) VALUES (1, 'one', 'p', 0, 0);
INSERT INTO cursor_keepalive (rowid, file_id, lines) VALUES (5, 'one', x'01');
INSERT INTO cursor_keepalive_through (rowid, file_id, through) VALUES (9, 'one', 0)`)
	recorder := startRecording(t, d, 100)

	// Act
	mustExec(t, d, `DELETE FROM cursor WHERE file_id = 'one'`)

	// Assert
	changed, err := recorder.take()
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	for table, rowid := range map[string]int64{"cursor": 1, cursorKeepaliveTable: 5, cursorKeepaliveThroughTable: 9} {
		if _, noted := changed[table][rowid]; !noted {
			t.Errorf("row %d of %s is not noted: %v", rowid, table, changed)
		}
	}
}

func TestTakingTheChangesStartsANewSet(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	recorder := startRecording(t, d, 100)
	writeOne(t, d, "a")
	if _, err := recorder.take(); err != nil {
		t.Fatalf("take: %v", err)
	}

	// Act
	changed, err := recorder.take()

	// Assert
	if err != nil || changed.count() != 0 {
		t.Fatalf("the second take = %v, %v; want nothing", changed, err)
	}
}

func TestAChangeTheRecorderCannotKeepEndsTheRecordingAndNoWrite(t *testing.T) {
	for _, tt := range []struct {
		name  string
		bound int
		write string
		want  error
	}{
		{"more rows than the bound", 2, `INSERT INTO cursor (file_id, path, offset, updated_at_ms) VALUES ('a', 'p', 0, 0), ('b', 'p', 0, 0), ('c', 'p', 0, 0)`, errTooManyChanges},
		{"a row that moves", 100, `UPDATE cursor SET rowid = 50 WHERE file_id = 'one'`, errRowidMoved},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			mustExec(t, d, `INSERT INTO cursor (file_id, path, offset, updated_at_ms) VALUES ('one', 'p', 0, 0)`)
			recorder := startRecording(t, d, tt.bound)

			// Act: mustExec fails the test when the write fails.
			mustExec(t, d, tt.write)
			writeOne(t, d, "after")
			_, err := recorder.take()

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("take = %v, want %v", err, tt.want)
			}
			if recorder.rows != nil {
				t.Fatalf("the ended recording still holds %d rows", recorder.rows.count())
			}
		})
	}
}

func TestAWriteToATemporaryTableIsNoChangeOfTheFile(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	mustExec(t, d, `CREATE TEMP TABLE scratch (x)`)
	recorder := startRecording(t, d, 100)

	// Act
	mustExec(t, d, `INSERT INTO temp.scratch VALUES (1)`)

	// Assert
	if changed, err := recorder.take(); err != nil || changed.count() != 0 {
		t.Fatalf("take = %v, %v; want nothing", changed, err)
	}
}

func TestAReplacedWriteConnectionIsNoticed(t *testing.T) {
	// Arrange
	d, _ := newFileStore(t)
	recorder := startRecording(t, d, 100)
	if err := d.stillRecorded(ctx(), recorder); err != nil {
		t.Fatalf("stillRecorded before the change: %v", err)
	}

	// Act: database/sql drops its idle connection and opens another.
	d.sql.SetMaxIdleConns(-1)
	d.sql.SetMaxIdleConns(1)

	// Assert
	if err := d.stillRecorded(ctx(), recorder); !errors.Is(err, errWriteConnectionReplaced) {
		t.Fatalf("stillRecorded = %v, want errWriteConnectionReplaced", err)
	}
}

func TestStoppedRecordingNotesNothingMore(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	recorder := startRecording(t, d, 100)

	// Act
	if err := d.stopRecording(ctx(), recorder); err != nil {
		t.Fatalf("stopRecording: %v", err)
	}
	writeOne(t, d, "after")

	// Assert
	if changed, err := recorder.take(); err != nil || changed.count() != 0 {
		t.Fatalf("take = %v, %v; want nothing", changed, err)
	}
}

// writeElsewhere commits one row from a connection of its own, as a shell would.
func writeElsewhere(t *testing.T, d *DB) {
	t.Helper()
	pool, err := openPool("file:"+d.path+"?_pragma=busy_timeout(5000)", 1, "an outside writer")
	if err != nil {
		t.Fatalf("openPool: %v", err)
	}
	_, err = pool.Exec(`INSERT INTO cursor (file_id, path, offset, updated_at_ms) VALUES ('elsewhere', 'p', 0, 0)`)
	if err := errors.Join(err, pool.Close()); err != nil {
		t.Fatalf("the outside writer: %v", err)
	}
}

func TestOnlyAnotherConnectionsWriteEndsTheRecording(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(t *testing.T, d *DB)
		want error
	}{
		{"another connection's write", writeElsewhere, errWrittenElsewhere},
		{"the store's own write", func(t *testing.T, d *DB) { writeOne(t, d, "own") }, nil},
		{"the store's own write rolled back", func(t *testing.T, d *DB) { mustExec(t, d, `BEGIN; DELETE FROM entry; ROLLBACK`) }, nil},
		{"a checkpoint, and a write that starts the log again", func(t *testing.T, d *DB) {
			writeOne(t, d, "before")
			if result, err := d.Checkpoint(ctx(), TriggerIdle); err != nil || result.Copied == 0 {
				t.Fatalf("Checkpoint = %+v, %v", result, err)
			}
			writeOne(t, d, "after")
		}, nil},
		{"another connection's read", func(t *testing.T, d *DB) { outsider(t, d) }, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			recorder := startRecording(t, d, 100)

			// Act
			tt.do(t, d)

			// Assert
			if err := d.stillRecorded(ctx(), recorder); !errors.Is(err, tt.want) {
				t.Fatalf("stillRecorded = %v, want %v", err, tt.want)
			}
		})
	}
}
