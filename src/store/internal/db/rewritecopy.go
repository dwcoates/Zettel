package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strings"
)

// rewritecopy.go: the second file, and the parts it is copied in.
//
// THE INVARIANT EVERY PART KEEPS: when it ends, the second file equals the live
// one at that part's snapshot, for the rows copied so far. The set of changed
// rows and the snapshot are taken in one hold of the write slot, so a row
// copied earlier either did not change since or is in the set. The second file
// is therefore never a mix of moments, and its unique indexes meet no clash the
// live file did not have.

const (
	// rewriteChunkRows is how many rows one statement of a part copies or
	// compares. The part reads its clock after each, so it bounds how far past
	// its time a part can run.
	rewriteChunkRows = 2000
	// rewriteCacheKiB is the second file's page cache: its unique indexes are
	// filled at random, as the write connection's are (WriteCacheKiB).
	rewriteCacheKiB = WriteCacheKiB
)

// errSchemaNotCarried refuses to rewrite a database whose schema the copy
// cannot carry. The store creates none like it.
var errSchemaNotCarried = errors.New("the copy cannot carry this database's schema")

// errSchemaChanged ends a rewrite when something changed the live schema.
var errSchemaChanged = errors.New("the live database's schema changed during the copy")

// columnForm is how the second file stores a column, when not as it is.
//
// `written` answers what is stored from the live value, and `read` what a value
// says, WHICHEVER FORM IT IS IN, each a SQL expression over one %s. The copy uses
// the first and the comparison the second, on both files, because the live one
// may hold some rows in the new form already. So a rewrite may store a row in
// another form and still be proven to say the same.
type columnForm struct{ written, read string }

// asItIs is the form of every column no rewrite changes.
var asItIs = columnForm{written: "%s", read: "%s"}

// rewriteTable is one table of the second file.
type rewriteTable struct {
	name    string
	columns []string
	// rowid is the name the table's rowid goes by: one no column of it takes.
	rowid string
	// rowidIsColumn is true when a column is the rowid itself (INTEGER PRIMARY
	// KEY), so naming both would set it twice.
	rowidIsColumn bool
	// through is the rowid the table is copied through, math.MinInt64 before
	// its first row and math.MaxInt64 once all of it is.
	through int64
	// provenThrough is the same for the comparison (rewriteprove.go).
	provenThrough int64
}

// secondFile is the compact copy while it is written.
type secondFile struct {
	d        *DB
	path     string
	recorder *changeRecorder
	policy   RewritePolicy
	pool     *sql.DB
	// conn is the one connection that writes the file. The live file is attached
	// to it read-only, as `live`.
	conn *sql.Conn
	// handle is the store's own descriptor on the file, for its flushes. It is
	// closed after conn, because closing a descriptor drops the locks SQLite
	// holds on the file through any other (see readWAL).
	handle *os.File
	// tables are in the order they are copied: the entries first and the ledger
	// last, because which ledger rows are left behind is read from the entries.
	tables []*rewriteTable
	// indexes are the statements of the indexes built after the tables.
	indexes []string
	// forms are the columns stored in another form, by "table.column", which a test
	// may set in place of rewriteForms.
	forms map[string]columnForm
	// cutoffMs is the instant before which a ledger row is old enough for
	// lateResendAge, fixed when the rewrite begins so that every part and the
	// comparison judge a row alike.
	cutoffMs int64
	// schema is the live schema's own counter when the copy began.
	schema int64
	// proving is true once the comparison has begun: from then on every changed
	// row is compared as it is copied.
	proving bool
	report  *RewriteReport
}

// quoted is a name as SQL spells it.
func quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// createSecondFile makes the second file and its connection, and attaches the
// live file to it.
func (d *DB) createSecondFile(ctx context.Context, policy RewritePolicy, recorder *changeRecorder, report *RewriteReport) (*secondFile, error) {
	var pageSize, autoVacuum int64
	var encoding string
	for _, pragma := range []struct {
		sql  string
		into any
	}{{"PRAGMA page_size", &pageSize}, {"PRAGMA auto_vacuum", &autoVacuum}, {"PRAGMA encoding", &encoding}} {
		if err := d.read.queryRow(ctx, []any{pragma.into}, pragma.sql); err != nil {
			return nil, storagef(err, "reading the live database's %s", pragma.sql)
		}
	}
	s := &secondFile{d: d, path: d.path + rewriteSuffix, recorder: recorder, policy: policy, report: report,
		forms: policy.forms, cutoffMs: d.now() - lateResendAge.Milliseconds()}
	// NO JOURNAL AND NO FLUSHES. Until the swap the file is worth nothing: any
	// error deletes it, and the swap flushes it whole.
	dsn := "file:" + s.path + "?" + url.Values{"_pragma": {
		fmt.Sprintf("page_size(%d)", pageSize),
		fmt.Sprintf("auto_vacuum(%d)", autoVacuum),
		fmt.Sprintf("encoding('%s')", encoding),
		"journal_mode(OFF)",
		"synchronous(OFF)",
		// Rows are carried one by one, as they stand. A cascade here would take rows
		// whose own change was never noted.
		"foreign_keys(OFF)",
		fmt.Sprintf("cache_size(-%d)", rewriteCacheKiB),
	}}.Encode()
	var err error
	if s.pool, err = openPool(dsn, 1, fmt.Sprintf("the second file %q", s.path)); err != nil {
		return nil, err
	}
	if s.conn, err = s.pool.Conn(ctx); err != nil {
		return nil, errors.Join(storagef(err, "reaching the second file"), s.close())
	}
	if err := s.start(ctx); err != nil {
		return nil, errors.Join(err, s.close())
	}
	return s, nil
}

// start attaches the live file and creates its tables in the second one.
func (s *secondFile) start(ctx context.Context) error {
	if err := s.attach(ctx); err != nil {
		return err
	}
	for _, statement := range []string{
		`CREATE TEMP TABLE changed (tbl TEXT NOT NULL, id INTEGER NOT NULL, PRIMARY KEY (tbl, id)) WITHOUT ROWID`,
		`CREATE TEMP TABLE named (write_id TEXT PRIMARY KEY) WITHOUT ROWID`,
	} {
		if err := s.exec(ctx, statement); err != nil {
			return err
		}
	}
	if err := s.carrySchema(ctx); err != nil {
		return err
	}
	var err error
	if s.handle, err = os.Open(s.path); err != nil {
		return storagef(err, "opening the second file to flush it")
	}
	return nil
}

func (s *secondFile) attach(ctx context.Context) error {
	return s.exec(ctx, `ATTACH DATABASE ? AS live`, "file:"+s.d.path+"?mode=ro")
}

// detach lets go of the live file, so it can leave WAL mode.
func (s *secondFile) detach(ctx context.Context) error { return s.exec(ctx, `DETACH DATABASE live`) }

// close ends the second file's connection and then the descriptor on it.
func (s *secondFile) close() error {
	var errs []error
	if s.conn != nil {
		errs = append(errs, s.conn.Close())
		s.conn = nil
	}
	if s.pool != nil {
		errs = append(errs, s.pool.Close())
		s.pool = nil
	}
	if s.handle != nil {
		errs = append(errs, s.handle.Close())
		s.handle = nil
	}
	if err := errors.Join(errs...); err != nil {
		return storagef(err, "closing the second file")
	}
	return nil
}

// exec runs one statement on the second file. Any failure ends the rewrite:
// with no journal, a statement that fails halfway cannot be undone.
func (s *secondFile) exec(ctx context.Context, statement string, args ...any) error {
	if _, err := s.conn.ExecContext(ctx, statement, args...); err != nil {
		return storagef(err, "writing the second file (%s)", firstLine(statement))
	}
	return nil
}

func (s *secondFile) queryRow(ctx context.Context, into []any, query string, args ...any) error {
	if err := s.conn.QueryRowContext(ctx, query, args...).Scan(into...); err != nil {
		return storagef(err, "reading the second file (%s)", firstLine(query))
	}
	return nil
}

// firstLine is a statement's first line, which names it without its values.
func firstLine(statement string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(statement), "\n")
	return line
}

// carrySchema reads the live schema, refuses one the copy cannot carry, and
// creates every table in the second file. The indexes wait for the rows.
func (s *secondFile) carrySchema(ctx context.Context) error {
	if err := s.queryRow(ctx, []any{&s.schema}, `PRAGMA live.schema_version`); err != nil {
		return err
	}
	var refused sql.NullString
	if err := s.queryRow(ctx, []any{&refused}, `SELECT group_concat(what, ', ') FROM (
    SELECT type || ' ' || name AS what FROM live.sqlite_schema WHERE type NOT IN ('table', 'index')
    UNION ALL SELECT 'table ' || name FROM live.sqlite_schema WHERE type = 'table' AND name LIKE 'sqlite_%' AND name <> 'sqlite_sequence'
    UNION ALL SELECT l.type || ' ' || l.name || CASE l.wr WHEN 1 THEN ' without a rowid' ELSE '' END
      FROM pragma_table_list l WHERE l.schema = 'live' AND l.name NOT LIKE 'sqlite_%' AND (l.type <> 'table' OR l.wr = 1))`); err != nil {
		return err
	}
	if refused.Valid {
		return storagef(errSchemaNotCarried, "it holds %s", refused.String)
	}
	tables, err := queryPairs(ctx, s.conn, `SELECT name, sql FROM live.sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
    ORDER BY name = 'entry' DESC, name = 'write_ledger', name`)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if err := s.exec(ctx, table[1]); err != nil {
			return err
		}
		carried, err := s.describe(ctx, table[0])
		if err != nil {
			return err
		}
		s.tables = append(s.tables, carried)
	}
	indexes, err := queryPairs(ctx, s.conn, `SELECT name, sql FROM live.sqlite_schema WHERE type = 'index' AND sql IS NOT NULL ORDER BY name`)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if contains(retiredIndexes, index[0]) {
			continue
		}
		statement := index[1]
		if reformed, ok := reformedIndexes[index[0]]; ok {
			statement = reformed
		}
		s.indexes = append(s.indexes, statement)
	}
	return nil
}

// queryPairs reads rows of two texts.
func queryPairs(ctx context.Context, conn *sql.Conn, query string, args ...any) ([][2]string, error) {
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, storagef(err, "reading the live schema")
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked below
	var pairs [][2]string
	for rows.Next() {
		var pair [2]string
		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			return nil, storagef(err, "reading the live schema")
		}
		pairs = append(pairs, pair)
	}
	if err := rows.Err(); err != nil {
		return nil, storagef(err, "reading the live schema")
	}
	return pairs, nil
}

// describe reads one table's columns and how its rowid is named.
func (s *secondFile) describe(ctx context.Context, name string) (*rewriteTable, error) {
	table := &rewriteTable{name: name, through: math.MinInt64, provenThrough: math.MinInt64}
	// A column is the rowid itself when it is the whole primary key and declared
	// INTEGER. A generated column is computed, never copied.
	columns, err := queryPairs(ctx, s.conn, `SELECT name,
      CASE WHEN hidden <> 0 THEN 'computed'
           WHEN pk = 1 AND upper(type) = 'INTEGER' AND (SELECT count(*) FROM pragma_table_xinfo(?1, 'live') WHERE pk > 0) = 1 THEN 'rowid'
           ELSE '' END
    FROM pragma_table_xinfo(?1, 'live') ORDER BY cid`, name)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, column := range columns {
		if column[1] == "computed" {
			return nil, storagef(errSchemaNotCarried, "table %s computes its column %s", name, column[0])
		}
		table.rowidIsColumn = table.rowidIsColumn || column[1] == "rowid"
		table.columns = append(table.columns, column[0])
		taken[strings.ToLower(column[0])] = true
	}
	for _, alias := range []string{"rowid", "_rowid_", "oid"} {
		if !taken[alias] {
			table.rowid = alias
			return table, nil
		}
	}
	return nil, storagef(errSchemaNotCarried, "table %s names columns after every name of its rowid", name)
}

// form is how a column is stored in the second file.
func (s *secondFile) form(table, column string) columnForm {
	forms := s.forms
	if forms == nil {
		forms = rewriteForms
	}
	if form, ok := forms[table+"."+column]; ok {
		return form
	}
	return asItIs
}

// insertFrom is the statement that copies rows of a table from the live file:
// its head up to the live alias `l`, which the caller follows with a condition.
func (s *secondFile) insertFrom(table *rewriteTable) string {
	var into, from []string
	if !table.rowidIsColumn {
		into, from = append(into, table.rowid), append(from, "l."+table.rowid)
	}
	for _, column := range table.columns {
		into = append(into, quoted(column))
		from = append(from, fmt.Sprintf(s.form(table.name, column).written, "l."+quoted(column)))
	}
	return fmt.Sprintf("INSERT INTO main.%s (%s)\n SELECT %s FROM live.%s l", quoted(table.name), strings.Join(into, ", "), strings.Join(from, ", "), quoted(table.name))
}

// leftBehind is the condition under which a ledger row, aliased `l`, is not
// copied, judged against the second file's own entries: they are at the part's
// snapshot, and every entry is there before the first ledger row.
func (s *secondFile) leftBehind() string {
	return ledgerLeftBehind("main", fmt.Sprintf(s.form("entry", "frame").read, "e.frame"), s.cutoffMs)
}

// kept is the condition a copied row of a table meets, with its AND.
func (s *secondFile) kept(table *rewriteTable) string {
	if table.name != ledgerTable {
		return ""
	}
	return " AND NOT " + s.leftBehind()
}

// openPart takes the changed rows and opens the snapshot the part reads the
// live file at. THE CALLER HOLDS THE WRITE SLOT, which is what makes the two one
// moment.
func (s *secondFile) openPart(ctx context.Context) (changedRows, error) {
	if err := s.d.stillRecorded(ctx, s.recorder); err != nil {
		return nil, err
	}
	changed, err := s.recorder.take()
	if err != nil {
		return nil, err
	}
	if err := s.exec(ctx, `BEGIN`); err != nil {
		return nil, err
	}
	// The snapshot is taken by the transaction's first read of the live file.
	var schema int64
	if err := s.queryRow(ctx, []any{new(int64)}, `SELECT count(*) FROM live.sqlite_schema`); err != nil {
		return nil, err
	}
	if err := s.queryRow(ctx, []any{&schema}, `PRAGMA live.schema_version`); err != nil {
		return nil, err
	}
	if schema != s.schema {
		return nil, errSchemaChanged
	}
	return changed, nil
}

// finishPart brings the changed rows up to date, runs the part's own work
// under the same snapshot, and lets the snapshot go.
func (s *secondFile) finishPart(ctx context.Context, changed changedRows, work func(context.Context) error) error {
	if err := s.apply(ctx, changed); err != nil {
		return err
	}
	if work != nil {
		if err := work(ctx); err != nil {
			return err
		}
	}
	return s.exec(ctx, `COMMIT`)
}

// part runs one part of the copy: its checkpoint, its hold of the write slot,
// and its work. It answers how many rows had changed since the part before.
//
// THE CHECKPOINTS ARE WHAT BOUND THE WAL. SQLite starts its log again only when
// all of it is in the file and no reader still reads from it. One checkpoint
// runs before the slot is taken and a short one inside it, so the snapshot reads
// the file alone and the next writer may start the log again while the part is
// still copying. The one inside is skipped when more is waiting than a part
// normally leaves, because every write would wait for it.
func (s *secondFile) part(ctx context.Context, work func(context.Context) error) (int, error) {
	changed, err := s.beginPart(ctx)
	if err != nil {
		return 0, err
	}
	return changed.count(), s.finishPart(ctx, changed, work)
}

func (s *secondFile) beginPart(ctx context.Context) (changedRows, error) {
	d := s.d
	unlock := d.lockCheckpoints()
	defer unlock()
	if err := d.copyWaiting(ctx); err != nil {
		return nil, err
	}
	if err := d.acquireSlot(ctx, WriteBulk); err != nil {
		return nil, err
	}
	held := d.mono()
	defer func() {
		d.writes.release()
		s.report.notePart(d.mono().Sub(held))
	}()
	index, err := d.readWAL()
	if err != nil {
		return nil, storagef(err, "reading the WAL-index for a part of the rewrite")
	}
	waiting := index.pending()
	s.report.noteWAL(waiting, d.path)
	if waiting > 0 && waiting <= s.policy.PartPages {
		if _, _, _, err := d.runPass(ctx); err != nil {
			return nil, storagef(err, "copying the last of the WAL for a part of the rewrite")
		}
	}
	return s.openPart(ctx)
}

// apply makes every changed row that is already copied say what the part's
// snapshot says.
//
// EVERY CHANGED ROW IS REMOVED BEFORE ANY IS INSERTED. Row by row, a unique
// value that moved from one row to another could clash with the copy of the row
// it left, though the live file never held it twice.
func (s *secondFile) apply(ctx context.Context, changed changedRows) error {
	if changed.count() > 0 {
		if err := s.applyRows(ctx, changed); err != nil {
			return err
		}
	}
	// SQLite does not report its own writes to sqlite_sequence, and a position
	// must never be given out twice, so it is copied whole in every part.
	if err := s.exec(ctx, `DELETE FROM main.sqlite_sequence`); err != nil {
		return err
	}
	return s.exec(ctx, `INSERT INTO main.sqlite_sequence (name, seq) SELECT name, seq FROM live.sqlite_sequence`)
}

func (s *secondFile) applyRows(ctx context.Context, changed changedRows) error {
	for _, statement := range []string{`DELETE FROM temp.changed`, `DELETE FROM temp.named`} {
		if err := s.exec(ctx, statement); err != nil {
			return err
		}
	}
	insert, err := s.conn.PrepareContext(ctx, `INSERT INTO temp.changed (tbl, id) VALUES (?, ?)`)
	if err != nil {
		return storagef(err, "noting the changed rows")
	}
	defer insert.Close() //nolint:errcheck // the statement of a file that is deleted on any failure
	for table, rows := range changed {
		for id := range rows {
			if _, err := insert.ExecContext(ctx, table, id); err != nil {
				return storagef(err, "noting the changed rows")
			}
		}
	}
	// THE IDS THE ENTRIES NAMED UNTIL NOW. A ledger row may have been left behind
	// because one of these entries named its id. Displacing that id writes
	// nothing to a ledger that holds it already, so no change is noted for the
	// row, and only the entry's change says that it is needed again.
	if err := s.exec(ctx, fmt.Sprintf(`INSERT OR IGNORE INTO temp.named (write_id)
 SELECT write_id FROM main.entry WHERE plane = %d AND rowid IN (SELECT id FROM temp.changed WHERE tbl = 'entry')`, planeStream)); err != nil {
		return err
	}
	if err := s.conclusionsStand(ctx); err != nil {
		return err
	}
	for _, table := range s.tables {
		if err := s.exec(ctx, fmt.Sprintf(`DELETE FROM main.%s WHERE %s IN (SELECT id FROM temp.changed WHERE tbl = ?)`,
			quoted(table.name), table.rowid), table.name); err != nil {
			return err
		}
	}
	for _, table := range s.tables {
		if err := s.exec(ctx, s.insertFrom(table)+fmt.Sprintf(` WHERE l.%[1]s IN (SELECT id FROM temp.changed WHERE tbl = ?) AND l.%[1]s <= ?`, table.rowid)+s.kept(table),
			table.name, table.through); err != nil {
			return err
		}
		if table.name == ledgerTable {
			if err := s.exec(ctx, s.insertFrom(table)+fmt.Sprintf(` WHERE l.write_id IN (SELECT write_id FROM temp.named) AND l.%[1]s <= ?
   AND NOT EXISTS (SELECT 1 FROM main.write_ledger r WHERE r.%[1]s = l.%[1]s)`, table.rowid)+s.kept(table), table.through); err != nil {
				return err
			}
			// Copied like a changed row, so compared like one (proveChanged).
			if err := s.exec(ctx, fmt.Sprintf(`INSERT OR IGNORE INTO temp.changed (tbl, id)
 SELECT ?, r.%s FROM main.write_ledger r WHERE r.write_id IN (SELECT write_id FROM temp.named)`, table.rowid), table.name); err != nil {
				return err
			}
		}
		if s.proving {
			if err := s.proveChanged(ctx, table); err != nil {
				return err
			}
		}
	}
	return nil
}

// errConclusionUndone ends a rewrite when an entry whose text had concluded no
// longer says so. Ledger rows were left behind because it had, and nothing says
// which. The store says a conclusion again after any write over it
// (concludedAfter), so no commit of its own undoes one.
var errConclusionUndone = errors.New("a concluded text is no longer concluded, so ledger rows left behind for it may be needed")

// conclusionsStand checks that every changed entry whose text the second file
// holds as concluded is concluded in the live file still.
func (s *secondFile) conclusionsStand(ctx context.Context) error {
	frame := fmt.Sprintf(s.form("entry", "frame").read, "r.frame")
	var undone sql.NullInt64
	if err := s.queryRow(ctx, []any{&undone}, fmt.Sprintf(`SELECT min(r.rowid) FROM main.entry r
 WHERE r.rowid IN (SELECT id FROM temp.changed WHERE tbl = 'entry') AND %[1]s(%[2]s)
   AND NOT EXISTS (SELECT 1 FROM live.entry l WHERE l.rowid = r.rowid AND l.upsert_key = r.upsert_key AND %[1]s(l.frame))`,
		concludedTextFunction, frame)); err != nil {
		return err
	}
	if undone.Valid {
		return storagef(errConclusionUndone, "entry %d", undone.Int64)
	}
	return nil
}

// chunkEnd is the last rowid of the live table's next chunk after AFTER, and
// false when no row is left.
func (s *secondFile) chunkEnd(ctx context.Context, table *rewriteTable, after int64) (int64, bool, error) {
	var end sql.NullInt64
	err := s.queryRow(ctx, []any{&end}, fmt.Sprintf(`SELECT max(id) FROM (SELECT %[1]s AS id FROM live.%[2]s WHERE %[1]s > ? ORDER BY %[1]s LIMIT ?)`,
		table.rowid, quoted(table.name)), after, s.policy.chunkRows)
	return end.Int64, end.Valid, err
}

// copyRows copies on, table by table in rowid order, until the part's time is
// up or every row is copied.
func (s *secondFile) copyRows(ctx context.Context) error {
	until := s.d.mono().Add(s.policy.PartTime)
	for _, table := range s.tables {
		for table.through != math.MaxInt64 {
			end, more, err := s.chunkEnd(ctx, table, table.through)
			if err != nil {
				return err
			}
			if !more {
				// From here a new row of the table is in the changed set, like
				// any other change to it.
				table.through = math.MaxInt64
				break
			}
			if err := s.exec(ctx, s.insertFrom(table)+fmt.Sprintf(` WHERE l.%[1]s > ? AND l.%[1]s <= ?`, table.rowid)+s.kept(table), table.through, end); err != nil {
				return err
			}
			table.through = end
			if !s.d.mono().Before(until) {
				return nil
			}
		}
	}
	return nil
}

// copied reports whether every table is.
func (s *secondFile) copied() bool {
	for _, table := range s.tables {
		if table.through != math.MaxInt64 {
			return false
		}
	}
	return true
}

// buildIndexes makes every index but the retired ones, from rows that are all
// there, which costs far less than keeping them while the rows arrive. No
// snapshot of the live file is held.
func (s *secondFile) buildIndexes(ctx context.Context) error {
	for _, index := range s.indexes {
		if err := s.exec(ctx, index); err != nil {
			return err
		}
	}
	return nil
}

// databaseBytes is how large a connection's main database is, whether its pages
// are in the file yet or still in its WAL.
const databaseBytes = `SELECT page_count * page_size FROM pragma_page_count, pragma_page_size`

// bytes is how large the second file is.
func (s *secondFile) bytes(ctx context.Context) (int64, error) {
	var bytes int64
	err := s.queryRow(ctx, []any{&bytes}, databaseBytes)
	return bytes, err
}

// flush makes the second file survive a power cut.
func (s *secondFile) flush() error {
	if err := s.d.files.flush(s.handle); err != nil {
		return storagef(err, "flushing the second file")
	}
	return nil
}
