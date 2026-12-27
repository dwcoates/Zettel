package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// openCopy begins a copy of d, one row per part, and ends it with the test.
func openCopy(t *testing.T, d *DB, policy RewritePolicy) *secondFile {
	t.Helper()
	recorder := startRecording(t, d, 1000)
	s, err := d.createSecondFile(ctx(), policy.resolve(), recorder, &RewriteReport{})
	if err != nil {
		t.Fatalf("createSecondFile: %v", err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Errorf("closing the second file: %v", err)
		}
	})
	return s
}

func rowByRow() RewritePolicy { return RewritePolicy{PartTime: 1, chunkRows: 1} }

func mustPart(t *testing.T, s *secondFile) {
	t.Helper()
	if err := s.runPart(ctx(), s.copyRows); err != nil {
		t.Fatalf("a part of the copy: %v", err)
	}
}

func copyAll(t *testing.T, s *secondFile) {
	t.Helper()
	for !s.copied() {
		mustPart(t, s)
	}
}

// secondDump is every row of a table of the second file, as tableDump has the
// live one's.
func secondDump(t *testing.T, s *secondFile, table string) []string {
	t.Helper()
	pairs, err := queryPairs(ctx(), s.conn, `SELECT name, '' FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	rows, err := s.conn.QueryContext(ctx(), `SELECT rowid, * FROM main.`+table+` ORDER BY rowid`)
	if err != nil {
		t.Fatalf("reading %s: %v", table, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked below
	var out []string
	for rows.Next() {
		values, into := make([]any, len(pairs)+1), make([]any, len(pairs)+1)
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			t.Fatalf("scanning %s: %v", table, err)
		}
		out = append(out, fmt.Sprintf("%#v", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating %s: %v", table, err)
	}
	return out
}

// TestAChangeDuringTheCopyReachesTheSecondFile makes one kind of change after
// each part of a copy in turn, so it meets rows already copied, rows not yet
// copied, and a table half done.
func TestAChangeDuringTheCopyReachesTheSecondFile(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, d *DB)
	}{
		{"nothing", func(*testing.T, *DB) {}},
		{"a new row", func(t *testing.T, d *DB) { writeOne(t, d, "new") }},
		{"a row written again", func(t *testing.T, d *DB) { writeNumbered(t, d, "writer-c", 1, unitWrite("w-again", "said again")) }},
		{"a row deleted", func(t *testing.T, d *DB) { mustExec(t, d, `DELETE FROM cursor WHERE file_id = 'c1'`) }},
		{"a row replaced that others refer to", func(t *testing.T, d *DB) {
			mustExec(t, d, `BEGIN;
UPDATE cursor SET offset = 8 WHERE file_id = 'c3';
UPDATE cursor_keepalive_through SET through = 8 WHERE file_id = 'c3';
COMMIT`)
		}},
		{"a row deleted with those that refer to it", func(t *testing.T, d *DB) { mustExec(t, d, `DELETE FROM cursor WHERE file_id = 'c3'`) }},
		{"every row of a table deleted", func(t *testing.T, d *DB) { mustExec(t, d, `DELETE FROM cursor`) }},
		{"a row replaced", func(t *testing.T, d *DB) {
			mustExec(t, d, `INSERT OR REPLACE INTO cursor (file_id, path, offset, updated_at_ms) VALUES ('c1', 'elsewhere', 7, 7)`)
		}},
		{"a unique value moved between two rows", func(t *testing.T, d *DB) {
			mustExec(t, d, `BEGIN;
UPDATE cursor SET file_id = 'aside' WHERE file_id = 'c1';
UPDATE cursor SET file_id = 'c1' WHERE file_id = 'c2';
UPDATE cursor SET file_id = 'c2' WHERE file_id = 'aside';
COMMIT`)
		}},
		{"a unique value taken by a new row", func(t *testing.T, d *DB) {
			mustExec(t, d, `BEGIN;
UPDATE cursor SET file_id = 'moved-away' WHERE file_id = 'c2';
INSERT INTO cursor (file_id, path, offset, updated_at_ms) VALUES ('c2', 'taken', 1, 1);
COMMIT`)
		}},
		{"a write rolled back", func(t *testing.T, d *DB) { mustExec(t, d, `BEGIN; DELETE FROM cursor; ROLLBACK`) }},
		{"the last position given out and taken back", func(t *testing.T, d *DB) {
			writeOne(t, d, "gone")
			mustExec(t, d, `DELETE FROM entry WHERE write_id = 'w-gone'`)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for after := 0; ; after++ {
				// Arrange
				d, _ := newFileStore(t)
				mustExec(t, d, `INSERT INTO cursor (file_id, path, offset, updated_at_ms) VALUES ('c1', 'p1', 1, 1), ('c2', 'p2', 2, 2), ('c3', 'p3', 3, 3), ('c4', 'p4', 4, 4);
INSERT INTO cursor_keepalive (file_id, lines) VALUES ('c3', x'01'), ('c4', x'02');
INSERT INTO cursor_keepalive_through (file_id, through) VALUES ('c3', 3), ('c4', 4)`)
				writeNumbered(t, d, "writer-c", 0+1, unitWrite("w-first", ""))
				s := openCopy(t, d, rowByRow())
				for range after {
					mustPart(t, s)
				}
				done := s.copied()

				// Act
				if tt.name == "a row written again" {
					writeNumbered(t, d, "writer-c", 2, unitWrite("w-again", "said again"))
				} else {
					tt.change(t, d)
				}
				mustPart(t, s)
				copyAll(t, s)

				// Assert
				for _, table := range append([]string{"sqlite_sequence"}, schemaTables...) {
					want := tableDump(t, d, table)
					if table == ledgerTable {
						// A left-behind row is its own test's; what is there must be
						// the live row.
						for _, row := range secondDump(t, s, table) {
							if !slices.Contains(want, row) {
								t.Fatalf("after part %d the second ledger holds %s, which the live one lacks", after, row)
							}
						}
						continue
					}
					if got := secondDump(t, s, table); !slices.Equal(got, want) {
						t.Fatalf("after part %d, %s is %v in the second file, want %v", after, table, got, want)
					}
				}
				if done {
					return
				}
			}
		})
	}
}

// A ledger row was left behind because an entry named its write. Another write
// then takes the entry: the live ledger holds the id already, so the store
// writes nothing to it, and the copy has to fetch the row itself.
func TestALeftBehindRowComesBackWhenItsEntryNamesAnotherWrite(t *testing.T) {
	// Arrange: an unnumbered batch records its write as it lands.
	d, _ := newFileStore(t)
	if _, err := d.WriteBatch(ctx(), "test", WriteInteractive, batch(unitEntry("w-shown", bashOutput())), nil); err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
	mustExec(t, d, `UPDATE write_ledger SET applied_at_ms = ?`, testNow-2*lateResendAge.Milliseconds())
	s := openCopy(t, d, rowByRow())
	copyAll(t, s)
	held := func() bool {
		return slices.ContainsFunc(secondDump(t, s, ledgerTable), func(row string) bool { return strings.Contains(row, "w-shown") })
	}
	if held() {
		t.Fatal("the row of the write its entry names was copied")
	}
	ledger := tableDump(t, d, ledgerTable)

	// Act
	writeNumbered(t, d, "writer-1", 1, unitEntry("w-next", bashSuccess()))
	mustPart(t, s)

	// Assert
	if got := tableDump(t, d, ledgerTable); !slices.Equal(got, ledger) {
		t.Fatalf("the live ledger changed, so this proves nothing: %v", got)
	}
	if !held() {
		t.Fatal("the row did not come back, so its write could be applied a second time")
	}
	noted := scalarOn[int](t, s, `SELECT count(*) FROM temp.changed c JOIN main.write_ledger r ON r.rowid = c.id WHERE c.tbl = 'write_ledger' AND r.write_id = 'w-shown'`)
	if noted != 1 {
		t.Fatal("the row that came back is not among those compared as they are copied")
	}
}

// scalarOn reads one value of the second file.
func scalarOn[T any](t *testing.T, s *secondFile, query string) (value T) {
	t.Helper()
	if err := s.queryRow(ctx(), []any{&value}, query); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func TestAPartCopiesTheLastOfTheWALInTheSlotOnlyWhenLittleWaits(t *testing.T) {
	for _, tt := range []struct {
		name        string
		pages       int64
		checkpoints int
	}{
		{"what a part normally leaves", 1 << 20, 2},
		{"more than that", 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: checkpoints that copy nothing, so the written pages wait.
			d, _ := newFileStore(t)
			writeOne(t, d, "a")
			policy := rowByRow()
			policy.PartPages = tt.pages
			s := openCopy(t, d, policy)
			ran := 0
			d.runCheckpoint = func(context.Context) (int, int64, int64, error) { ran++; return 0, 0, 0, nil }

			// Act
			mustPart(t, s)

			// Assert
			if ran != tt.checkpoints {
				t.Fatalf("the part ran %d checkpoints, want %d", ran, tt.checkpoints)
			}
			if s.report.MostWaiting < 2 || s.report.LargestWAL == 0 {
				t.Fatalf("report = %+v, want the pages that waited and the WAL's size", s.report)
			}
		})
	}
}

func TestASchemaTheCopyCannotCarryIsRefused(t *testing.T) {
	for _, tt := range []struct{ name, ddl, says string }{
		{"a table without a rowid", `CREATE TABLE odd (k TEXT PRIMARY KEY) WITHOUT ROWID`, "table odd without a rowid"},
		{"a view", `CREATE VIEW odd AS SELECT 1`, "view odd"},
		{"a trigger", `CREATE TRIGGER odd AFTER DELETE ON cursor BEGIN SELECT 1; END`, "trigger odd"},
		{"a computed column", `CREATE TABLE odd (a INTEGER, b INTEGER AS (a + 1))`, "computes its column b"},
		{"a table that hides its rowid", `CREATE TABLE odd (rowid TEXT, _rowid_ TEXT, oid TEXT)`, "every name of its rowid"},
		{"SQLite's own statistics", `ANALYZE`, "table sqlite_stat1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, s := bloatedStore(t)
			mustExec(t, d, tt.ddl)

			// Act
			_, err := d.Rewrite(ctx(), testRewritePolicy())

			// Assert
			if !errors.Is(err, errSchemaNotCarried) || !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("Rewrite = %v, want a refusal naming %q", err, tt.says)
			}
			s.assertOnlyError(t, "the rewrite of the database failed", tt.says)
			if exists(t, d.path+rewriteSuffix) {
				t.Fatal("the second file is still there")
			}
		})
	}
}

func TestATableThisBuildDoesNotKnowIsCopied(t *testing.T) {
	for _, tt := range []struct{ name, ddl, insert string }{
		{"with a rowid of its own", `CREATE TABLE later (a TEXT, b BLOB)`, `INSERT INTO later (rowid, a, b) VALUES (5, 'x', x'00ff'), (9, NULL, 3.5)`},
		{"with a column named rowid", `CREATE TABLE later ("rowid" TEXT, "odd ""name" INTEGER)`, `INSERT INTO later VALUES ('x', 1), ('y', 2)`},
		{"with an integer key", `CREATE TABLE later (id INTEGER PRIMARY KEY, a TEXT)`, `INSERT INTO later VALUES (3, 'x'), (1099511627776, 'y')`},
		{"with a key of two columns", `CREATE TABLE later (a INTEGER, b INTEGER, PRIMARY KEY (a, b))`, `INSERT INTO later VALUES (3, 4), (1, 2)`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := bloatedStore(t)
			mustExec(t, d, tt.ddl)
			mustExec(t, d, `CREATE INDEX later_a ON later(1)`)
			mustExec(t, d, tt.insert)
			want := tableDump(t, d, "later")

			// Act
			mustRewrite(t, d, testRewritePolicy())

			// Assert
			if got := tableDump(t, d, "later"); !slices.Equal(got, want) {
				t.Fatalf("later = %v, want %v", got, want)
			}
			if !contains(indexNamesOf(t, d), "later_a") {
				t.Fatal("its index is gone")
			}
		})
	}
}

func TestAPartThatCannotGoOnEndsTheCopy(t *testing.T) {
	for _, tt := range []struct {
		name    string
		arrange func(t *testing.T, d *DB, s *secondFile)
		want    error
	}{
		{"the live schema changed", func(t *testing.T, d *DB, _ *secondFile) { mustExec(t, d, `CREATE TABLE meanwhile (a)`) }, errSchemaChanged},
		{"too many rows changed", func(t *testing.T, _ *DB, s *secondFile) { s.recorder.fail(errTooManyChanges) }, errTooManyChanges},
		{"the write connection was replaced", func(_ *testing.T, d *DB, _ *secondFile) {
			d.sql.SetMaxIdleConns(-1)
			d.sql.SetMaxIdleConns(1)
		}, errWriteConnectionReplaced},
		{"another connection wrote to the file", func(t *testing.T, d *DB, _ *secondFile) { writeElsewhere(t, d) }, errWrittenElsewhere},
		{"the WAL cannot be copied", func(_ *testing.T, d *DB, _ *secondFile) {
			d.runCheckpoint = func(context.Context) (int, int64, int64, error) { return 0, 0, 0, errNotATest }
		}, errNotATest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			writeOne(t, d, "a")
			s := openCopy(t, d, rowByRow())
			tt.arrange(t, d, s)

			// Act
			err := s.runPart(ctx(), s.copyRows)

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("the part = %v, want %v", err, tt.want)
			}
			// Neither the slot nor the checkpoint's lock is still held.
			d.runCheckpoint = nil
			writeOne(t, d, "after")
			if _, err := d.Checkpoint(ctx(), TriggerIdle); err != nil {
				t.Fatalf("a checkpoint after the failed part: %v", err)
			}
		})
	}
}

func TestAConclusionThatIsUndoneEndsTheCopy(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change string
		want   error
	}{
		{"its frame is another's", `UPDATE entry SET frame = (SELECT frame FROM entry WHERE upsert_key = 'activity:open') WHERE upsert_key = 'activity:done'`, errConclusionUndone},
		{"its entry is deleted", `DELETE FROM entry WHERE upsert_key = 'activity:done'`, errConclusionUndone},
		{"it is written again as it was", `UPDATE entry SET write_seq = write_seq + 1 WHERE upsert_key = 'activity:done'`, nil},
		{"an entry that never concluded is deleted", `DELETE FROM entry WHERE upsert_key = 'activity:open'`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := newFileStore(t)
			writeNumbered(t, d, "writer-1", 1,
				pageEntry("w-done", "activity:done", "agent-1", frameItem(activityFrame("agent-1", "done", proseSaying("said")))),
				pageEntry("w-open", "activity:open", "agent-1", frameItem(activityFrame("agent-1", "open", proseGrowing("so")))))
			s := openCopy(t, d, rowByRow())
			copyAll(t, s)
			mustExec(t, d, tt.change)

			// Act
			err := s.runPart(ctx(), nil)

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("the part = %v, want %v", err, tt.want)
			}
		})
	}
}
