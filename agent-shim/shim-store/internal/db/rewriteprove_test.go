package db

import (
	"errors"
	"strings"
	"testing"
)

// proveAll compares the whole second file, and answers the first difference.
func proveAll(s *secondFile) error {
	s.proving = true
	for !s.proven() {
		if err := s.runPart(ctx(), s.proveRows); err != nil {
			return err
		}
	}
	return nil
}

// finishedCopy is a copy of a store with something in every rule's way, with
// its indexes built.
func finishedCopy(t *testing.T) (*DB, *secondFile) {
	t.Helper()
	d, _ := bloatedStore(t)
	mustExec(t, d, `INSERT INTO write_ledger (write_id, upsert_key, write_seq, applied_at_ms, source_file_id) VALUES ('needed', 'u-gone', 1, 1, 'file-9')`)
	s := openCopy(t, d, testRewritePolicy())
	copyAll(t, s)
	if err := s.buildIndexes(ctx()); err != nil {
		t.Fatalf("buildIndexes: %v", err)
	}
	return d, s
}

func TestTheComparisonFindsWhatDiffers(t *testing.T) {
	for _, tt := range []struct{ name, tamper, says string }{
		{"nothing", ``, ""},
		{"one value", `UPDATE main.entry SET write_seq = write_seq + 1000 WHERE write_id = 'w-file'`, "of entry says something else"},
		{"one byte of a frame", `UPDATE main.entry SET frame = frame || x'00' WHERE write_id = 'w-file'`, "of entry says something else"},
		{"one byte of a frame that stays a blob", `UPDATE main.entry SET frame = CAST(frame || x'00' AS BLOB) WHERE write_id = 'w-file'`, "of entry says something else"},
		{"a value turned to nothing", `UPDATE main.write_ledger SET source_file_id = NULL WHERE write_id = 'needed'`, "of write_ledger says something else"},
		{"a text in another case", `UPDATE main.cursor SET path = upper(path)`, "of cursor says something else"},
		{"a missing row", `DELETE FROM main.entry WHERE write_id = 'w-file'`, "of entry is missing from the second file"},
		{"a ledger row no rule leaves behind", `DELETE FROM main.write_ledger WHERE write_id = 'needed'`, "of write_ledger is missing from the second file, and no rule leaves it behind"},
		{"a row past the live one's last", `INSERT INTO main.cursor (rowid, file_id, path, offset, updated_at_ms) VALUES (900, 'extra', 'p', 0, 0)`, "row 900 of cursor is in the second file and not in the live one"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			_, s := finishedCopy(t)
			if tt.tamper != "" {
				result, err := s.conn.ExecContext(ctx(), tt.tamper)
				if err != nil {
					t.Fatalf("%s: %v", tt.tamper, err)
				}
				if rows, err := result.RowsAffected(); err != nil || rows == 0 {
					t.Fatalf("%s changed %d rows, %v: this proves nothing", tt.tamper, rows, err)
				}
			}

			// Act
			err := proveAll(s)

			// Assert
			if tt.says == "" {
				if err != nil {
					t.Fatalf("the comparison = %v, want no difference", err)
				}
				if s.report.LeftBehind != bloatRows || s.report.ComparedRows == 0 {
					t.Fatalf("report = %+v, want %d rows left behind", s.report, bloatRows)
				}
				return
			}
			if !errors.Is(err, errFilesDiffer) || !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the comparison = %v, want it to say %q", err, tt.says)
			}
		})
	}
}

// A row that changes once the comparison is past it is compared as it is
// copied, against the live file as it now is.
func TestARowThatChangesAfterItWasComparedIsComparedAgain(t *testing.T) {
	// Arrange: the copy loses a byte of every frame from here on.
	d, s := finishedCopy(t)
	if err := proveAll(s); err != nil {
		t.Fatalf("the comparison: %v", err)
	}
	s.forms = map[string]columnForm{"entry.frame": {written: "substr(%s, 2)", read: "%s"}}
	writeOne(t, d, "late")

	// Act
	err := s.runPart(ctx(), nil)

	// Assert
	if !errors.Is(err, errFilesDiffer) || !strings.Contains(err.Error(), "of entry says something else") {
		t.Fatalf("the part = %v, want it to find the damaged copy", err)
	}
}

func TestADamagedIndexIsFoundBeforeTheSwap(t *testing.T) {
	// Arrange: rows an index does not know.
	_, s := finishedCopy(t)
	for _, statement := range []string{
		`PRAGMA main.writable_schema=ON`,
		`UPDATE main.sqlite_schema SET rootpage = (SELECT rootpage FROM main.sqlite_schema WHERE name = 'cursor') WHERE name = 'write_ledger'`,
		`PRAGMA main.writable_schema=RESET`,
	} {
		if err := s.exec(ctx(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	// Act
	err := s.checkIntegrity(ctx())

	// Assert
	if err == nil {
		t.Fatal("integrity_check passed on a damaged file")
	}
}

func TestAColumnStoredInAnotherFormIsComparedByWhatItSays(t *testing.T) {
	// Arrange
	d, _ := bloatedStore(t)
	want := tableDump(t, d, "cursor")
	policy := testRewritePolicy()
	policy.forms = map[string]columnForm{
		"entry.frame": {written: "CAST(hex(%s) AS TEXT)", read: "CASE typeof(%[1]s) WHEN 'text' THEN unhex(%[1]s) ELSE %[1]s END"},
	}

	// Act: a whole rewrite, whose ledger rules read the frames in their new form.
	report := mustRewrite(t, d, policy)

	// Assert
	if report.LeftBehind != bloatRows {
		t.Errorf("%d rows were left behind, want %d", report.LeftBehind, bloatRows)
	}
	if kind := scalar[string](t, d, `SELECT typeof(frame) FROM entry LIMIT 1`); kind != "text" {
		t.Errorf("a frame is stored as %s, want the other form", kind)
	}
	if got := tableDump(t, d, "cursor"); len(got) != len(want) {
		t.Errorf("cursor holds %d rows, want %d", len(got), len(want))
	}
}
