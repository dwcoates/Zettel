package db

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	storev1 "zettel/proto/store/v1"
	"zettel/protohelpers/storewrite"
)

// keepaliveDeltas states the keep-alive lines as the wire carries them.
func keepaliveDeltas(deltas ...uint64) *storev1.CursorKeepalive {
	return &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Lines{
		Lines: &storev1.CursorKeepaliveLines{OffsetDeltas: deltas},
	}}
}

// keepaliveUnchanged states that the set last stated still holds.
func keepaliveUnchanged() *storev1.CursorKeepalive {
	return &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Unchanged{Unchanged: &storev1.CursorKeepaliveUnchanged{}}}
}

// advanceStating moves the one test cursor to offset with a statement about its
// keep-alive lines, or with none when statement is nil.
func advanceStating(t *testing.T, d *DB, offset int64, statement *storev1.CursorKeepalive) {
	t.Helper()
	cursor := cursorAt(offset, 2)
	cursor.Keepalive = statement
	if _, err := d.WriteBatch(ctx(), "test-sidecar", WriteBulk, &storev1.EntryBatch{CursorAdvance: cursor}, nil); err != nil {
		t.Fatalf("advance to %d: %v", offset, err)
	}
}

// advanceUnderTheBuildBefore moves the cursor as a store that does not know the
// keep-alive tables does: through the cursor's own row and nothing else.
func advanceUnderTheBuildBefore(t *testing.T, d *DB, offset int64) {
	t.Helper()
	if _, err := d.sql.Exec(`INSERT INTO cursor (file_id, path, offset, carry, updated_at_ms)
	  VALUES (?, '/t/a.jsonl', ?, NULL, ?)
	  ON CONFLICT(file_id) DO UPDATE SET
	    path = excluded.path, offset = excluded.offset,
	    carry = excluded.carry, updated_at_ms = excluded.updated_at_ms`, retireFileID, offset, testNow); err != nil {
		t.Fatalf("advance under the build before: %v", err)
	}
}

// servedKeepalive is what the store serves of the one test cursor's lines.
func servedKeepalive(t *testing.T, d *DB) *storev1.CursorKeepalive {
	t.Helper()
	cursors, err := d.Cursors(ctx(), nil)
	if err != nil {
		t.Fatalf("Cursors: %v", err)
	}
	if len(cursors) != 1 {
		t.Fatalf("cursors = %d, want the one", len(cursors))
	}
	return cursors[0].GetKeepalive()
}

func TestTheKeepaliveLinesAreServedOnlyWhileTheyAreComplete(t *testing.T) {
	tests := []struct {
		name string
		act  func(*testing.T, *DB)
		want []uint64
		// unset is a cursor served with no statement at all.
		unset bool
	}{
		{name: "a stated set", want: []uint64{10, 20},
			act: func(t *testing.T, d *DB) { advanceStating(t, d, 100, keepaliveDeltas(10, 20)) }},
		{name: "a stated empty set", want: nil,
			act: func(t *testing.T, d *DB) { advanceStating(t, d, 100, keepaliveDeltas()) }},
		{name: "an unchanged set is carried to the new offset", want: []uint64{10, 20},
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceStating(t, d, 200, keepaliveUnchanged())
			}},
		{name: "a new set replaces the one before", want: []uint64{10, 20, 90},
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceStating(t, d, 200, keepaliveDeltas(10, 20, 90))
			}},
		{name: "an advance that says neither", unset: true,
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceStating(t, d, 200, nil)
			}},
		{name: "unchanged after an advance that said neither", unset: true,
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceStating(t, d, 200, nil)
				advanceStating(t, d, 300, keepaliveUnchanged())
			}},
		{name: "a new set after an advance that said neither", want: []uint64{10, 240},
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10))
				advanceStating(t, d, 200, nil)
				advanceStating(t, d, 300, keepaliveDeltas(10, 240))
			}},
		{name: "unchanged when no set was ever stated", unset: true,
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, nil)
				advanceStating(t, d, 200, keepaliveUnchanged())
			}},
		{name: "unchanged as a file's first advance", unset: true,
			act: func(t *testing.T, d *DB) { advanceStating(t, d, 100, keepaliveUnchanged()) }},
		{name: "an advance by the store build before", unset: true,
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceUnderTheBuildBefore(t, d, 200)
			}},
		{name: "unchanged after an advance by the store build before", unset: true,
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceUnderTheBuildBefore(t, d, 200)
				advanceStating(t, d, 300, keepaliveUnchanged())
			}},
		{name: "a rotation to 0", want: nil,
			act: func(t *testing.T, d *DB) {
				advanceStating(t, d, 100, keepaliveDeltas(10, 20))
				advanceStating(t, d, 0, keepaliveDeltas())
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)

			// Act
			tc.act(t, d)
			served := servedKeepalive(t, d)

			// Assert
			if tc.unset {
				if served != nil {
					t.Fatalf("served = %v, want no statement", served)
				}
				return
			}
			if served.GetLines() == nil || !slices.Equal(served.GetLines().GetOffsetDeltas(), tc.want) {
				t.Fatalf("served = %v, want the lines %v", served, tc.want)
			}
		})
	}
}

// refuseWritesOfTheLines makes any write of a stored set of lines fail the
// transaction it is made in.
func refuseWritesOfTheLines(t *testing.T, d *DB) {
	t.Helper()
	for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
		if _, err := d.sql.Exec(`CREATE TRIGGER lines_after_` + event + ` AFTER ` + event + ` ON cursor_keepalive
		  BEGIN SELECT RAISE(ABORT, 'the lines were written'); END`); err != nil {
			t.Fatalf("creating the %s trigger: %v", event, err)
		}
	}
}

func TestAnAdvanceThatAddsNoLineLeavesTheLinesRowUnwritten(t *testing.T) {
	tests := []struct {
		name      string
		statement *storev1.CursorKeepalive
	}{
		{name: "an advance that says unchanged", statement: keepaliveUnchanged()},
		{name: "an advance that states the held set again", statement: keepaliveDeltas(10, 20)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			advanceStating(t, d, 100, keepaliveDeltas(10, 20))
			refuseWritesOfTheLines(t, d)

			// Act: a write of the lines would fail this advance.
			advanceStating(t, d, 200, tc.statement)

			// Assert
			if got := servedKeepalive(t, d).GetLines().GetOffsetDeltas(); !slices.Equal(got, []uint64{10, 20}) {
				t.Fatalf("served = %v, want the set carried to the new offset", got)
			}
		})
	}
}

func TestTheKeepaliveRowsGoWithTheCursors(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	advanceStating(t, d, 100, keepaliveDeltas(10, 20))

	// Act
	if _, err := d.sql.Exec(`DELETE FROM cursor WHERE file_id = ?`, retireFileID); err != nil {
		t.Fatalf("deleting the cursor: %v", err)
	}

	// Assert
	for _, table := range []string{cursorKeepaliveTable, cursorKeepaliveThroughTable} {
		if got := scalar[int](t, d, `SELECT COUNT(*) FROM `+table); got != 0 {
			t.Errorf("%s rows = %d, want none", table, got)
		}
	}
}

func TestAFailedAdvanceLeavesTheKeepaliveLinesAsTheyWere(t *testing.T) {
	// Arrange: the lines are the last thing the transaction writes.
	d, s := newStore(t)
	advanceStating(t, d, 100, keepaliveDeltas(10, 20))
	refuseWritesOfTheLines(t, d)
	cursor := cursorAt(200, 2)
	cursor.Keepalive = keepaliveDeltas(10, 20, 90)

	// Act
	_, err := d.WriteBatch(ctx(), "test-sidecar", WriteBulk, &storev1.EntryBatch{CursorAdvance: cursor}, nil)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("error = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "recording the keep-alive lines of cursor")
	if got := scalar[int64](t, d, `SELECT offset FROM cursor`); got != 100 {
		t.Errorf("offset = %d, want it where it was", got)
	}
	if got := servedKeepalive(t, d).GetLines().GetOffsetDeltas(); !slices.Equal(got, []uint64{10, 20}) {
		t.Errorf("served = %v, want the set as it was", got)
	}
}

// dropTable makes every statement over TABLE fail.
func dropTable(t *testing.T, d *DB, table string) {
	t.Helper()
	if _, err := d.sql.Exec(`DROP TABLE ` + table); err != nil {
		t.Fatalf("dropping %s: %v", table, err)
	}
}

func TestAFailureToRecordTheKeepaliveOffsetFailsTheAdvance(t *testing.T) {
	tests := []struct {
		name      string
		statement *storev1.CursorKeepalive
		logged    string
	}{
		{name: "carrying an unchanged set", statement: keepaliveUnchanged(), logged: "carrying the keep-alive lines of cursor"},
		{name: "a new set", statement: keepaliveDeltas(10), logged: "recording the offset the keep-alive lines of cursor"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, s := newStore(t)
			advanceStating(t, d, 100, nil)
			dropTable(t, d, cursorKeepaliveThroughTable)
			cursor := cursorAt(200, 2)
			cursor.Keepalive = tc.statement

			// Act
			_, err := d.WriteBatch(ctx(), "test-sidecar", WriteBulk, &storev1.EntryBatch{CursorAdvance: cursor}, nil)

			// Assert
			if !errors.Is(err, ErrStorage) {
				t.Fatalf("error = %v, want a storage failure", err)
			}
			s.assertLogged(t, "error", tc.logged)
			if got := scalar[int64](t, d, `SELECT offset FROM cursor`); got != 100 {
				t.Errorf("offset = %d, want it where it was", got)
			}
		})
	}
}

func TestStoredKeepaliveLinesThatDoNotDecodeFailTheRead(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	advanceStating(t, d, 100, keepaliveDeltas(10))
	if _, err := d.sql.Exec(`UPDATE cursor_keepalive SET lines = X'FF'`); err != nil {
		t.Fatalf("damaging the lines: %v", err)
	}

	// Act
	_, err := d.Cursors(ctx(), nil)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("error = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "decoding the keep-alive lines of cursor")
}

func TestAnImpossibleKeepaliveStatementIsRefused(t *testing.T) {
	tests := []struct {
		name      string
		statement *storev1.CursorKeepalive
		wantField string
	}{
		{name: "neither arm", statement: &storev1.CursorKeepalive{}, wantField: "cursor_advance.keepalive.statement"},
		{name: "a line at the cursor's offset", statement: keepaliveDeltas(100), wantField: "cursor_advance.keepalive.lines.offset_deltas"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			cursor := cursorAt(100, 2)
			cursor.Keepalive = tc.statement

			// Act
			_, err := d.WriteBatch(ctx(), "test-sidecar", WriteBulk, &storev1.EntryBatch{CursorAdvance: cursor}, nil)

			// Assert
			if got := RefusalSite(err); got != storewrite.SiteCursorKeepaliveInvalid {
				t.Errorf("site = %q (error: %v), want %q", got, err, storewrite.SiteCursorKeepaliveInvalid)
			}
			if got := RefusalField(err); got != tc.wantField {
				t.Errorf("field = %q, want %q", got, tc.wantField)
			}
			if got := scalar[int](t, d, `SELECT COUNT(*) FROM cursor`); got != 0 {
				t.Errorf("cursor rows = %d, want none", got)
			}
		})
	}
}

func TestACursorStoredBeforeTheKeepaliveTablesIsServedWithoutLines(t *testing.T) {
	// Arrange: the database of the build before, which holds neither table.
	path := filepath.Join(t.TempDir(), "store.db")
	opts := Options{Now: func() int64 { return testNow }, unsynced: true}
	_, log := newSink(t)
	before, err := OpenWithOptions(path, log, opts)
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	dropTable(t, before, cursorKeepaliveThroughTable)
	dropTable(t, before, cursorKeepaliveTable)
	advanceUnderTheBuildBefore(t, before, 100)
	if err := before.Close(); err != nil {
		t.Fatalf("closing the build before: %v", err)
	}

	// Act
	d, err := OpenWithOptions(path, log, opts)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	t.Cleanup(func() { d.Close() }) //nolint:errcheck // best-effort test teardown

	// Assert
	if served := servedKeepalive(t, d); served != nil {
		t.Fatalf("served = %v, want no statement", served)
	}
}
