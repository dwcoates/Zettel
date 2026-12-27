package wsm

import (
	"cmp"
	"context"
	"database/sql"
	"flag"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/goldenfile"
)

// freshSchemaRegenerate rewrites freshschema.sql from schemaDDL, run anywhere
// in the repository.
const freshSchemaRegenerate = `go -C "$(git rev-parse --show-toplevel)/daemon" test ./internal/wsm -run '^TestTheFreshSchemaIsWhatTheReplayProduces$' -update`

// freshSchemaHeader opens the snapshot. A comment between statements is no
// part of any of them, so SQLite stores none of it.
const freshSchemaHeader = `-- GENERATED from schemaDDL (schemareplay_test.go). DO NOT EDIT, and never
-- resolve a merge conflict here by hand: take either side, then regenerate with
--
--   ` + freshSchemaRegenerate + `
--
-- Every object of a fresh wsm.db as its final CREATE statement, in the order
-- the file holds them.
`

var update = flag.Bool("update", false, "rewrite freshschema.sql from the schema's replay")

// schemaObject is one row of sqlite_master. SQL is empty for an index SQLite
// makes itself.
type schemaObject struct{ Type, Name, Table, SQL string }

// fileContents is what a script leaves in a file: its objects in order, every
// table's rows with their rowids, and what a pragma stores in the header.
type fileContents struct {
	Objects []schemaObject
	// Rows holds one INSERT statement per row, by table, in row order.
	Rows map[string][]string
	// Pragmas holds one statement per header number that is set.
	Pragmas []string
	// Rowids holds each table's rowids, in row order. A gap in the rowids of
	// a table without an INTEGER PRIMARY KEY is compared, never carried.
	Rowids map[string]string
	// Format is the file's own format, which a script run inside a
	// transaction may not be able to set, so it is compared, never carried.
	Format string
}

// creationValues are the seeded values a file takes at its own creation, as
// "table.column" and the expression the seeding step computes it with. The
// snapshot carries the expression, and so does every comparison.
//
// A STEP THAT SEEDS ONE UNDECLARED FAILS: an INSERT that reads a clock or a
// random number is refused by undeclaredSeeds, however coarse its value, and
// any other value that differs between replays never equals the snapshot.
var creationValues = map[string]string{
	"merge_landings_recording.began_at": recordingBeganAtSQL,
}

// headerPragmas are the numbers a script can store in the file's header.
var headerPragmas = []string{"user_version", "application_id"}

var (
	triggerStatement = regexp.MustCompile(`(?is)CREATE TRIGGER.*?\bEND;`)
	seedStatement    = regexp.MustCompile(`(?i)\bINSERT\b[^;]*;`)
	creationRead     = regexp.MustCompile(`(?i)'now'|\bCURRENT_(TIME|DATE|TIMESTAMP)\b|\brandom(blob)?\s*\(|\b(date|time|datetime|julianday|unixepoch)\s*\(\s*\)`)
)

// undeclaredSeeds answers every INSERT of SCRIPT, outside a trigger's body,
// that reads a clock or a random number creationValues does not declare. A
// coarse one, such as a date, reads the same at two replays of one day, so
// comparing replays would not see it.
func undeclaredSeeds(script string) []string {
	for _, expression := range creationValues {
		script = strings.ReplaceAll(script, expression, "")
	}
	var out []string
	for _, statement := range seedStatement.FindAllString(triggerStatement.ReplaceAllString(script, ""), -1) {
		if creationRead.MatchString(statement) {
			out = append(out, statement)
		}
	}
	return out
}

// contentsOf reads everything the database behind DB holds.
func contentsOf(ctx context.Context, db *sql.DB) (fileContents, error) {
	out := fileContents{Rows: map[string][]string{}, Rowids: map[string]string{}}
	rows, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, coalesce(sql, '') FROM sqlite_master ORDER BY rowid`)
	if err != nil {
		return out, fmt.Errorf("read sqlite_master: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var o schemaObject
		if err := rows.Scan(&o.Type, &o.Name, &o.Table, &o.SQL); err != nil {
			return out, fmt.Errorf("scan sqlite_master: %w", err)
		}
		out.Objects = append(out.Objects, o)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read sqlite_master: %w", err)
	}
	for _, o := range out.Objects {
		if o.Type != "table" {
			continue
		}
		inserts, err := rowInserts(ctx, db, o.Name)
		if err != nil {
			return out, err
		}
		if len(inserts) != 0 {
			out.Rows[o.Name] = inserts
		}
		var hasRowids bool
		if err := db.QueryRowContext(ctx, `SELECT wr = 0 FROM pragma_table_list WHERE schema = 'main' AND name = ?`, o.Name).Scan(&hasRowids); err != nil {
			return out, fmt.Errorf("read whether %s has rowids: %w", o.Name, err)
		}
		if !hasRowids {
			continue
		}
		var rowids string
		if err := db.QueryRowContext(ctx, `SELECT coalesce(group_concat(rowid), '') FROM "`+o.Name+`"`).Scan(&rowids); err != nil {
			return out, fmt.Errorf("read the rowids of %s: %w", o.Name, err)
		}
		out.Rowids[o.Name] = rowids
	}
	for _, name := range headerPragmas {
		var n int64
		if err := db.QueryRowContext(ctx, `PRAGMA `+name).Scan(&n); err != nil {
			return out, fmt.Errorf("read %s: %w", name, err)
		}
		if n != 0 {
			out.Pragmas = append(out.Pragmas, fmt.Sprintf("PRAGMA %s = %d", name, n))
		}
	}
	for _, name := range []string{"encoding", "auto_vacuum", "page_size", "default_cache_size"} {
		var value string
		if err := db.QueryRowContext(ctx, `PRAGMA `+name).Scan(&value); err != nil {
			return out, fmt.Errorf("read %s: %w", name, err)
		}
		out.Format += name + " " + value + "; "
	}
	return out, nil
}

// rowInserts answers one INSERT statement per row of TABLE, in row order.
func rowInserts(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	columns, err := columnsOf(ctx, db, table)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(columns))
	values := make([]string, len(columns))
	for i, column := range columns {
		names[i] = `"` + column + `"`
		// quote() stops at a NUL, so a text holding one is spelled by its bytes.
		values[i] = strings.ReplaceAll(`CASE WHEN typeof("?") = 'text' AND instr("?", char(0))
			THEN 'CAST(x''' || hex("?") || ''' AS TEXT)' ELSE quote("?") END`, "?", column)
		if expression, ok := creationValues[table+"."+column]; ok {
			values[i] = `'` + strings.ReplaceAll(expression, `'`, `''`) + `'`
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT `+strings.Join(values, ` || ', ' || `)+` FROM "`+table+`"`)
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", table, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			return nil, fmt.Errorf("scan a row of %s: %w", table, err)
		}
		out = append(out, `INSERT INTO "`+table+`" (`+strings.Join(names, ", ")+`) VALUES (`+row+`)`)
	}
	return out, rows.Err()
}

// columnsOf answers the columns of TABLE a statement may write, in order.
func columnsOf(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_xinfo(?) WHERE hidden = 0 ORDER BY cid`, table)
	if err != nil {
		return nil, fmt.Errorf("read the columns of %s: %w", table, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan a column of %s: %w", table, err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// createdBy runs SCRIPT on a new database and answers what it holds.
func createdBy(t *testing.T, script string) (fileContents, error) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "created.db")+"?_pragma=foreign_keys(1)&_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatalf("open a new database: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), script); err != nil {
		return fileContents{}, fmt.Errorf("run the script: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fileContents{}, fmt.Errorf("commit the script: %w", err)
	}
	return contentsOf(t.Context(), db)
}

// snapshotOf renders the script that creates WANT directly. A table's rows
// follow its CREATE at once, before any trigger on it exists, so none fires.
func snapshotOf(want fileContents) string {
	var b strings.Builder
	statement := func(sql string) { b.WriteString(sql + ";\n") }
	b.WriteString(freshSchemaHeader)
	for _, o := range want.Objects {
		// SQLite makes these itself: an automatic index, and the table that
		// numbers AUTOINCREMENT rows.
		if o.SQL == "" || o.Name == "sqlite_sequence" {
			continue
		}
		fmt.Fprintf(&b, "\n-- %s %s\n", o.Type, o.Name)
		statement(o.SQL)
		for _, insert := range want.Rows[o.Name] {
			statement(insert)
		}
	}
	// THE NUMBERING IS WRITTEN LAST, over what the rows above advanced it to.
	if sequence := want.Rows["sqlite_sequence"]; len(sequence) != 0 {
		b.WriteString("\n-- the numbering of the AUTOINCREMENT tables\n")
		statement(`DELETE FROM sqlite_sequence`)
		for _, insert := range sequence {
			statement(insert)
		}
	}
	if len(want.Pragmas) != 0 {
		b.WriteString("\n-- the numbers in the file's header\n")
		for _, pragma := range want.Pragmas {
			statement(pragma)
		}
	}
	return b.String()
}

// contentsDiff names the first way GOT is not WANT, or answers "".
func contentsDiff(got, want fileContents) string {
	for i := range max(len(got.Objects), len(want.Objects)) {
		switch {
		case i >= len(got.Objects):
			return fmt.Sprintf("object %d is missing: want %+v", i, want.Objects[i])
		case i >= len(want.Objects):
			return fmt.Sprintf("object %d is unexpected: %+v", i, got.Objects[i])
		case got.Objects[i] != want.Objects[i]:
			return fmt.Sprintf("object %d is %+v\nwant %+v", i, got.Objects[i], want.Objects[i])
		}
	}
	// The objects are equal, so both hold the same tables.
	for _, o := range want.Objects {
		if g, w := got.Rows[o.Name], want.Rows[o.Name]; !slices.Equal(g, w) {
			return fmt.Sprintf("the rows of %s are %q\nwant %q", o.Name, g, w)
		}
		if g, w := got.Rowids[o.Name], want.Rowids[o.Name]; g != w {
			return fmt.Sprintf("the rowids of %s are %s, want %s", o.Name, g, w)
		}
	}
	if !slices.Equal(got.Pragmas, want.Pragmas) {
		return fmt.Sprintf("the header's numbers are %q, want %q", got.Pragmas, want.Pragmas)
	}
	if got.Format != want.Format {
		return fmt.Sprintf("the file's format is %s, want %s", got.Format, want.Format)
	}
	return ""
}

// TestTheFreshSchemaIsWhatTheReplayProduces holds the committed snapshot to
// the replay, and regenerates it when run with -update. A snapshot that would
// not create exactly the replayed file is never written.
func TestTheFreshSchemaIsWhatTheReplayProduces(t *testing.T) {
	// Arrange
	if seeds := undeclaredSeeds(schemaDDL); len(seeds) != 0 {
		t.Fatalf("schemaDDL seeds rows with a value read at the file's creation; declare its expression in creationValues: %q", seeds)
	}
	replayed, err := createdBy(t, schemaDDL)
	if err != nil {
		t.Fatalf("replay schemaDDL: %v", err)
	}

	// Act
	snapshot := snapshotOf(replayed)

	// Assert
	created, err := createdBy(t, snapshot)
	if err != nil {
		t.Fatalf("the snapshot of the replay does not run, so snapshotOf cannot carry what the replay leaves in a file; teach it to: %v", err)
	}
	if diff := contentsDiff(created, replayed); diff != "" {
		t.Fatalf("snapshotOf cannot carry what the replay leaves in a file; teach it to: %s", diff)
	}
	for cell, expression := range creationValues {
		if !strings.Contains(snapshot, expression) {
			t.Errorf("creationValues declares %s, which no seeded row holds; remove it", cell)
		}
	}
	goldenfile.Check(t, "freshschema.sql", []byte(snapshot), *update)
	if t.Failed() {
		t.Logf("regenerate it with:\n%s\nA snapshot stale again at the next run holds a value that differs at every replay: declare it in creationValues.", freshSchemaRegenerate)
	}
}

// TestAFreshFileHoldsWhatTheReplayProduces holds the file Open creates, not
// the snapshot's text, to the replay, the vacuum mode and the layout stamp the
// creation itself writes.
func TestAFreshFileHoldsWhatTheReplayProduces(t *testing.T) {
	// Arrange
	want, err := createdBy(t, `PRAGMA auto_vacuum = INCREMENTAL;`+schemaDDL+fmt.Sprintf(`INSERT INTO layout (id, version, alone_through) VALUES (1, %d, %d);`, LayoutVersion, LayoutVersion))
	if err != nil {
		t.Fatalf("replay schemaDDL: %v", err)
	}

	// Act
	s, _ := fileStore(t)

	// Assert
	got, err := contentsOf(t.Context(), s.db())
	if err != nil {
		t.Fatalf("read the fresh file: %v", err)
	}
	if diff := contentsDiff(got, want); diff != "" {
		t.Fatalf("a fresh file is not what schemaDDL's replay produces: %s\nregenerate freshschema.sql with:\n%s", diff, freshSchemaRegenerate)
	}
}

// TestAFileCarriedForwardHoldsWhatAFreshOneDoes holds the two lists a layout
// step is written in to each other: a layout-3 file carried through every
// migration has every object and column of a fresh file, no other, and the same
// seeded rows. A step missing from schemaDDL regenerates into a snapshot that
// matches it, so only this comparison sees that new databases lack the step.
func TestAFileCarriedForwardHoldsWhatAFreshOneDoes(t *testing.T) {
	// Arrange
	fresh, _ := fileStore(t)
	want := shapeOf(t, fresh)
	path := layout3Fixture(t)

	// Act
	handle, err := openForward(t, path)
	if err != nil {
		t.Fatalf("carry the layout-3 file forward: %v", err)
	}
	t.Cleanup(func() { handle.Close() })

	// Assert
	got := shapeOf(t, handle.(*store))
	for part := range want {
		if !got[part] {
			t.Errorf("a file carried forward lacks what a fresh one holds: %s", part)
		}
	}
	for part := range got {
		if !want[part] {
			t.Errorf("a fresh file lacks what one carried forward holds, so a step is missing from schemaDDL: %s", part)
		}
	}
}

// fixtureTables hold the layout-3 fixture's own rows, and the layout's stamp,
// which records the route a file took; every other row of a fresh or a
// carried file was seeded by a step.
var fixtureTables = []string{"layout", "repositories", "workspaces"}

// shapeOf answers what a file holds whatever route made it: each object, each
// column, and each row a step seeds. A table's text and its columns' order
// differ between the routes, so neither is part of it.
func shapeOf(t *testing.T, s *store) map[string]bool {
	t.Helper()
	contents, err := contentsOf(t.Context(), s.db())
	if err != nil {
		t.Fatalf("read the file: %v", err)
	}
	out := map[string]bool{}
	for _, o := range contents.Objects {
		out[o.Type+" "+o.Name+" on "+o.Table] = true
		if o.Type != "table" {
			continue
		}
		columns, err := columnsOf(t.Context(), s.db(), o.Name)
		if err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			out["column "+o.Name+"."+column] = true
		}
		if slices.Contains(fixtureTables, o.Name) {
			continue
		}
		for _, row := range contents.Rows[o.Name] {
			out[row] = true
		}
	}
	return out
}

func TestUndeclaredSeeds(t *testing.T) {
	tests := []struct {
		name, script string
		want         int
	}{
		{name: "a constant row", script: `INSERT INTO a VALUES ('known now', 1);`},
		{name: "a declared expression", script: `INSERT INTO a VALUES (` + recordingBeganAtSQL + `);`},
		{name: "a coarse clock", script: `INSERT INTO a VALUES (date('now'));`, want: 1},
		{name: "a clock with no argument", script: `INSERT INTO a VALUES (unixepoch());`, want: 1},
		{name: "a clock keyword", script: `insert into a VALUES (current_date);`, want: 1},
		{name: "a random number", script: `INSERT INTO a VALUES (hex(randomblob(4)));`, want: 1},
		{name: "an update of rows a fresh file lacks", script: `UPDATE a SET x = date('now');`},
		{name: "a trigger's own insert, run when it fires", script: `CREATE TRIGGER t AFTER INSERT ON a BEGIN INSERT INTO b VALUES (date('now')); END;`},
		{name: "each undeclared insert beside a trigger", script: `CREATE TRIGGER t AFTER INSERT ON a BEGIN DELETE FROM b; END; INSERT INTO a VALUES (random()); INSERT INTO a VALUES (CURRENT_TIMESTAMP);`, want: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := undeclaredSeeds(tc.script)

			// Assert
			if len(got) != tc.want {
				t.Fatalf("undeclaredSeeds = %q, want %d of them", got, tc.want)
			}
		})
	}
}

// TestAFreshFilesLandingRecordingBeginsAtItsCreation pins the one seeded value
// a file takes at its creation: a frozen one would claim the daemon recorded
// landings since the snapshot was generated.
func TestAFreshFilesLandingRecordingBeginsAtItsCreation(t *testing.T) {
	// Arrange: SQLite's clock counts whole milliseconds, and its Julian day
	// rounds within one.
	before := time.Now().Add(-2 * time.Millisecond)

	// Act
	s, _ := fileStore(t)

	// Assert
	began := time.Unix(0, scalar[int64](t, s, `SELECT began_at FROM merge_landings_recording`))
	if after := time.Now().Add(2 * time.Millisecond); began.Before(before) || began.After(after) {
		t.Fatalf("the recording began at %v, want the file's creation, between %v and %v", began, before, after)
	}
}

// TestASnapshotCreatesTheReplayedFile covers what a future step may leave in
// a fresh file beside its objects.
func TestASnapshotCreatesTheReplayedFile(t *testing.T) {
	tests := []struct {
		name, replay string
		// holds is a statement the snapshot must carry.
		holds string
	}{
		{name: "an altered table takes its final text",
			replay: `CREATE TABLE a (x INTEGER); ALTER TABLE a ADD COLUMN y TEXT;`, holds: `CREATE TABLE a (x INTEGER, y TEXT);`},
		{name: "a renamed table takes its last name",
			replay: `CREATE TABLE a (x INTEGER); ALTER TABLE a RENAME TO b;`, holds: `CREATE TABLE "b" (x INTEGER);`},
		{name: "objects keep the file's order with an automatic index and a drop among them",
			replay: `CREATE TABLE gone (x); CREATE TABLE a (x TEXT PRIMARY KEY); CREATE TABLE b (y); CREATE INDEX a_x ON a(x); DROP TABLE gone; CREATE VIEW v AS SELECT x FROM a;`,
			holds:  `CREATE VIEW v AS SELECT x FROM a;`},
		{name: "a comment inside a table stays in its text",
			replay: "CREATE TABLE a (\n  -- why; it is\n  x INTEGER\n);", holds: "CREATE TABLE a (\n  -- why; it is\n  x INTEGER\n);"},
		{name: "seeded rows of every storage class, a NULL and a quote",
			replay: `CREATE TABLE a (x, y); INSERT INTO a VALUES (2, 'it''s; here'), (1.5, NULL), (x'00ff', 'z');`,
			holds:  `INSERT INTO "a" ("x", "y") VALUES (2, 'it''s; here');`},
		{name: "rows seeded without firing a trigger again",
			replay: `CREATE TABLE a (x INTEGER); CREATE TRIGGER bump AFTER INSERT ON a BEGIN UPDATE a SET x = x + 1; END; INSERT INTO a VALUES (1);`,
			holds:  `INSERT INTO "a" ("x") VALUES (2);`},
		{name: "rows of a table without a rowid",
			replay: `CREATE TABLE a (x TEXT PRIMARY KEY) WITHOUT ROWID; INSERT INTO a VALUES ('b'), ('a');`,
			holds:  `INSERT INTO "a" ("x") VALUES ('a');`},
		{name: "a seeded text holding a NUL",
			replay: `CREATE TABLE a (x); INSERT INTO a VALUES ('p' || char(0) || 'q');`,
			holds:  `INSERT INTO "a" ("x") VALUES (CAST(x'700071' AS TEXT));`},
		{name: "a numbering past every row that stands",
			replay: `CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT); INSERT INTO a VALUES (1), (9); DELETE FROM a WHERE id = 9;`,
			holds:  `INSERT INTO "sqlite_sequence" ("name", "seq") VALUES ('a', 9);`},
		{name: "a numbering with no row left",
			replay: `CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT); INSERT INTO a VALUES (4); DELETE FROM a;`,
			holds:  `INSERT INTO "sqlite_sequence" ("name", "seq") VALUES ('a', 4);`},
		{name: "the header's user version",
			replay: `CREATE TABLE a (x); PRAGMA user_version = 7;`, holds: `PRAGMA user_version = 7;`},
		{name: "the header's application id",
			replay: `CREATE TABLE a (x); PRAGMA application_id = 42;`, holds: `PRAGMA application_id = 42;`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			replayed, err := createdBy(t, tc.replay)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}

			// Act
			snapshot := snapshotOf(replayed)

			// Assert
			created, err := createdBy(t, snapshot)
			if err != nil {
				t.Fatalf("run the snapshot: %v\n%s", err, snapshot)
			}
			if diff := contentsDiff(created, replayed); diff != "" {
				t.Fatalf("the snapshot creates another file: %s", diff)
			}
			if !strings.Contains(snapshot, tc.holds+"\n") {
				t.Fatalf("the snapshot lacks %q:\n%s", tc.holds, snapshot)
			}
		})
	}
}

// TestContentsDiffNamesEveryDifference proves the comparison the two tests
// above rest on sees each part of a file.
func TestContentsDiffNamesEveryDifference(t *testing.T) {
	const base = `CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT, x); CREATE TABLE b (y); INSERT INTO a (x) VALUES (1);`
	tests := []struct {
		name, script string
		// base is what script is compared with, when not the shared one.
		base, want string
	}{
		{name: "the same script", script: base},
		{name: "a missing object", script: `CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT, x); INSERT INTO a (x) VALUES (1);`, want: "is missing"},
		{name: "an extra object", script: base + `CREATE INDEX b_y ON b(y);`, want: "is unexpected"},
		{name: "another order", script: `CREATE TABLE b (y); CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT, x); INSERT INTO a (x) VALUES (1);`, want: "object 0"},
		{name: "another spelling", script: strings.Replace(base, "b (y)", "b ( y)", 1), want: "CREATE TABLE b ( y)"},
		{name: "another row", script: base + `UPDATE a SET x = 2;`, want: "the rows of a"},
		{name: "another numbering", script: base + `UPDATE sqlite_sequence SET seq = 5;`, want: "the rows of sqlite_sequence"},
		{name: "another rowid", script: base + `INSERT INTO b (rowid, y) VALUES (2, 'r');`,
			base: base + `INSERT INTO b (rowid, y) VALUES (1, 'r');`, want: "the rowids of b"},
		{name: "another text past a NUL", script: base + `UPDATE a SET x = 'p' || char(0) || 'q';`,
			base: base + `UPDATE a SET x = 'p' || char(0) || 'r';`, want: "the rows of a"},
		{name: "another encoding", script: `PRAGMA encoding = 'UTF-16le';` + base, want: "the file's format"},
		{name: "another vacuum mode", script: `PRAGMA auto_vacuum = 1;` + base, want: "the file's format"},
		{name: "another default cache size", script: base + `PRAGMA default_cache_size = 77;`, want: "the file's format"},
		{name: "another user version", script: base + `PRAGMA user_version = 3;`, want: "the header's numbers"},
		{name: "another application id", script: base + `PRAGMA application_id = 3;`, want: "the header's numbers"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			want, err := createdBy(t, cmp.Or(tc.base, base))
			if err != nil {
				t.Fatalf("create the base: %v", err)
			}
			got, err := createdBy(t, tc.script)
			if err != nil {
				t.Fatalf("create the other: %v", err)
			}

			// Act
			diff := contentsDiff(got, want)

			// Assert
			if (tc.want == "") != (diff == "") || !strings.Contains(diff, tc.want) {
				t.Fatalf("contentsDiff = %q, want it to name %q", diff, tc.want)
			}
		})
	}
}
