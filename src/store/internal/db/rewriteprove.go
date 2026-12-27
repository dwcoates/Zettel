package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
)

// rewriteprove.go: the second file is proven before it replaces the only copy
// of the conversations.
//
// EVERY ROW IS COMPARED, in parts, each with a snapshot of its own. A part first
// brings the changed rows up to date, so the two files are at one moment, and
// then compares the next rows. A row that changes after it was compared is
// compared again as it is copied (proveChanged), in the swap's own last part
// too, so no row reaches the new file unproven.
//
// WHAT A ROW SAYS IS COMPARED, NOT HOW IT IS STORED (columnForm).

// errFilesDiffer ends a rewrite whose second file does not say what the live
// one says.
var errFilesDiffer = errors.New("the second file does not match the live one")

// checkIntegrity runs SQLite's own check of the second file, which also sets
// every index against its table. No snapshot of the live file is held.
func (s *secondFile) checkIntegrity(ctx context.Context) error {
	var verdict string
	if err := s.queryRow(ctx, []any{&verdict}, `PRAGMA main.integrity_check(1)`); err != nil {
		return err
	}
	if verdict != "ok" {
		return storagef(errFilesDiffer, "SQLite's integrity_check says: %s", verdict)
	}
	return nil
}

// same is the condition under which the live row `l` and the second file's row
// `r` say the same, column by column. IS holds a NULL equal to a NULL, and the
// binary collation holds texts equal only byte for byte.
func (s *secondFile) same(table *rewriteTable) string {
	columns := make([]string, 0, len(table.columns))
	for _, column := range table.columns {
		live, second := "l."+quoted(column), "r."+quoted(column)
		same := fmt.Sprintf("%s IS %s COLLATE BINARY", live, second)
		// Two values that are the same bytes say the same, so neither is read back.
		if read := s.form(table.name, column).read; read != asItIs.read {
			same = fmt.Sprintf("(%s OR (%s) IS (%s) COLLATE BINARY)", same, fmt.Sprintf(read, live), fmt.Sprintf(read, second))
		}
		columns = append(columns, same)
	}
	return strings.Join(columns, " AND ")
}

// proveRows compares on, table by table in rowid order, until the part's time
// is up or every row is compared.
func (s *secondFile) proveRows(ctx context.Context) error {
	until := s.d.mono().Add(s.policy.PartTime)
	for _, table := range s.tables {
		for table.provenThrough != math.MaxInt64 {
			end, more, err := s.chunkEnd(ctx, table, table.provenThrough)
			if err != nil {
				return err
			}
			if !more {
				// The last range has no end, so a row the second file holds past
				// the live one's last is found too.
				end = math.MaxInt64
			}
			if err := s.proveRange(ctx, table, table.provenThrough, end); err != nil {
				return err
			}
			table.provenThrough = end
			if !s.d.mono().Before(until) {
				return nil
			}
		}
	}
	return nil
}

// proven reports whether every row of every table is.
func (s *secondFile) proven() bool {
	for _, table := range s.tables {
		if table.provenThrough != math.MaxInt64 {
			return false
		}
	}
	return true
}

// proveRange compares the rows of one range of rowids, (after, through].
func (s *secondFile) proveRange(ctx context.Context, table *rewriteTable, after, through int64) error {
	return s.prove(ctx, table, "%s > ? AND %[1]s <= ?", after, through)
}

// proveChanged compares the rows of temp.changed, which have just been copied.
func (s *secondFile) proveChanged(ctx context.Context, table *rewriteTable) error {
	return s.prove(ctx, table, "%s IN (SELECT id FROM temp.changed WHERE tbl = ?)", table.name)
}

// prove compares the rows of a table that meet WHICH, a condition over a rowid.
// It asks three questions, each answered by the first row that fails it:
//
//   - does a row both files hold differ?
//   - does the live file hold a row the second lacks, that no rule leaves
//     behind? For the ledger this is the check of the rules, and it is timed on
//     its own.
//   - does the second file hold a row the live one lacks?
func (s *secondFile) prove(ctx context.Context, table *rewriteTable, which string, args ...any) error {
	started := s.d.mono()
	live, second := fmt.Sprintf(which, "l."+table.rowid), fmt.Sprintf(which, "r."+table.rowid)
	name, rowid := quoted(table.name), table.rowid
	differs := fmt.Sprintf(`SELECT count(*), min(CASE WHEN %[3]s THEN NULL ELSE l.%[2]s END)
 FROM live.%[1]s l JOIN main.%[1]s r ON r.%[2]s = l.%[2]s WHERE %[4]s`, name, rowid, s.same(table), live)
	var compared int64
	if err := s.firstFault(ctx, table, "says something else in the second file", &compared, differs, args); err != nil {
		return err
	}
	extra := fmt.Sprintf(`SELECT count(*), min(r.%[2]s) FROM main.%[1]s r
 WHERE %[3]s AND NOT EXISTS (SELECT 1 FROM live.%[1]s l WHERE l.%[2]s = r.%[2]s)`, name, rowid, second)
	var none int64
	if err := s.firstFault(ctx, table, "is in the second file and not in the live one", &none, extra, args); err != nil {
		return err
	}
	missingFrom := s.d.mono()
	s.report.ComparedRows += compared
	s.report.CompareTime += missingFrom.Sub(started)

	allowed := "0"
	if table.name == ledgerTable {
		allowed = s.leftBehind()
	}
	missing := fmt.Sprintf(`SELECT count(*), min(CASE WHEN %[3]s THEN NULL ELSE l.%[2]s END) FROM live.%[1]s l
 WHERE %[4]s AND NOT EXISTS (SELECT 1 FROM main.%[1]s r WHERE r.%[2]s = l.%[2]s)`, name, rowid, allowed, live)
	var left int64
	if err := s.firstFault(ctx, table, "is missing from the second file, and no rule leaves it behind", &left, missing, args); err != nil {
		return err
	}
	s.report.LeftBehind += left
	s.report.LeftBehindTime += s.d.mono().Sub(missingFrom)
	return nil
}

// firstFault runs a query answering a count and the first rowid at fault, and
// fails on a fault.
func (s *secondFile) firstFault(ctx context.Context, table *rewriteTable, fault string, count *int64, query string, args []any) error {
	var rowid sql.NullInt64
	if err := s.queryRow(ctx, []any{count, &rowid}, query, args...); err != nil {
		return err
	}
	if rowid.Valid {
		return storagef(errFilesDiffer, "row %d of %s %s", rowid.Int64, table.name, fault)
	}
	return nil
}
