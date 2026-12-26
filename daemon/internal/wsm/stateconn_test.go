package wsm

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
)

// driverOf is a driver whose every open answers fn.
type driverOf func(dsn string) (driver.Conn, error)

func (fn driverOf) Open(dsn string) (driver.Conn, error) { return fn(dsn) }

// bareConn is a driver's connection with none of the optional parts.
type bareConn struct {
	driver.Conn
	closed bool
}

func (c *bareConn) Close() error { c.closed = true; return nil }

// watchedConn is a real SQLite connection that says which statements it was
// asked to prepare, and hands each through wrap when that is set.
type watchedConn struct {
	sqliteConn
	prepares []string
	wrap     func(driver.Stmt) driver.Stmt
	closeErr error
}

func (c *watchedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.prepares = append(c.prepares, query)
	stmt, err := c.sqliteConn.PrepareContext(ctx, query)
	if err != nil || c.wrap == nil {
		return stmt, err
	}
	return c.wrap(stmt), nil
}

func (c *watchedConn) Close() error { return errors.Join(c.sqliteConn.Close(), c.closeErr) }

// stubbornStmt is a statement, and the results of it, that close with an error.
type stubbornStmt struct {
	sqliteStmt
	closeErr, rowsCloseErr error
}

func (s stubbornStmt) Close() error { return errors.Join(s.sqliteStmt.Close(), s.closeErr) }

func (s stubbornStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := s.sqliteStmt.QueryContext(ctx, args)
	return stubbornRows{rows, s.rowsCloseErr}, err
}

type stubbornRows struct {
	driver.Rows
	closeErr error
}

func (r stubbornRows) Close() error { return errors.Join(r.Rows.Close(), r.closeErr) }

// openStateConn opens one stateConn, over a watched connection, on a fresh
// file holding the table t (n INTEGER PRIMARY KEY) with the one row 1.
func openStateConn(t *testing.T) (*stateConn, *watchedConn) {
	t.Helper()
	var under *watchedConn
	connector := stateConnector{dsn: "file:" + filepath.Join(t.TempDir(), "t.db"), sqlite: driverOf(func(dsn string) (driver.Conn, error) {
		opened, err := (&sqlite.Driver{}).Open(dsn)
		if err != nil {
			return nil, err
		}
		under = &watchedConn{sqliteConn: opened.(sqliteConn)}
		return under, nil
	})}
	opened, err := connector.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	c := opened.(*stateConn)
	t.Cleanup(func() { under.sqliteConn.Close() })
	execOn(t, c, `CREATE TABLE t (n INTEGER PRIMARY KEY); INSERT INTO t VALUES (1);`)
	return c, under
}

func execOn(t *testing.T, c *stateConn, query string) {
	t.Helper()
	if _, err := c.ExecContext(context.Background(), query, nil); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// open runs QUERY on C and answers its open result.
func open(t *testing.T, c *stateConn, query string) driver.Rows {
	t.Helper()
	rows, err := c.QueryContext(context.Background(), query, nil)
	if err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return rows
}

// firstOf reads the first row of ROWS, as text.
func firstOf(t *testing.T, rows driver.Rows) string {
	t.Helper()
	row := make([]driver.Value, len(rows.Columns()))
	if err := rows.Next(row); err != nil {
		t.Fatalf("Next: %v", err)
	}
	return strings.Trim(fmt.Sprint(row), "[]")
}

// run runs QUERY on C and closes its result.
func run(t *testing.T, c *stateConn, query string) {
	t.Helper()
	if err := open(t, c, query).Close(); err != nil {
		t.Fatalf("close the result of %q: %v", query, err)
	}
}

func TestAConnectionTheDriverCannotGiveIsAnError(t *testing.T) {
	refused := errors.New("refused")
	bare := &bareConn{}
	tests := []struct {
		name string
		open driverOf
		want string
	}{
		{name: "the driver refuses", open: func(string) (driver.Conn, error) { return nil, refused }, want: "refused"},
		{name: "the driver's connection lacks a part", open: func(string) (driver.Conn, error) { return bare, nil }, want: "lacks a part the state database uses"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			conn, err := stateConnector{sqlite: tt.open}.Connect(context.Background())

			// Assert
			if conn != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Connect = %v, %v; want an error saying %q", conn, err, tt.want)
			}
		})
	}
	if !bare.closed {
		t.Fatal("the connection that could not be used was left open")
	}
}

func TestAConnectionIsKeptOnlyWithNothingLeftOnIt(t *testing.T) {
	begin := func(t *testing.T, c *stateConn) {
		if err := c.beginRead(); err != nil {
			t.Fatalf("beginRead: %v", err)
		}
	}
	tests := []struct {
		name  string
		leave func(t *testing.T, c *stateConn)
		want  bool
	}{
		{name: "nothing ran on it", leave: func(*testing.T, *stateConn) {}, want: true},
		{name: "inside a read's transaction", leave: begin},
		{name: "a read's transaction ended", want: true, leave: func(t *testing.T, c *stateConn) {
			begin(t, c)
			if _, err := c.endRead(); err != nil {
				t.Fatalf("endRead: %v", err)
			}
		}},
		{name: "a transaction that would not begin", leave: func(t *testing.T, c *stateConn) {
			execOn(t, c, `BEGIN`)
			if err := c.beginRead(); err == nil {
				t.Fatal("a second transaction began inside the first")
			}
		}},
		{name: "a transaction that would not end", leave: func(t *testing.T, c *stateConn) {
			begin(t, c)
			execOn(t, c, `ROLLBACK`)
			if _, err := c.endRead(); err == nil {
				t.Fatal("no transaction ended without an error")
			}
		}},
		{name: "closed underneath", leave: func(t *testing.T, c *stateConn) {
			if err := c.sqliteConn.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, _ := openStateConn(t)

			// Act
			tt.leave(t, c)

			// Assert
			if got := c.IsValid(); got != tt.want {
				t.Fatalf("IsValid = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEndReadCountsTheResultsLeftOpen(t *testing.T) {
	// Arrange: of three results, one is closed.
	c, _ := openStateConn(t)
	if err := c.beginRead(); err != nil {
		t.Fatalf("beginRead: %v", err)
	}
	run(t, c, `SELECT n FROM t`)
	left := []driver.Rows{open(t, c, `SELECT n FROM t`), open(t, c, `SELECT n + 1 FROM t`)}

	// Act
	leftOpen, err := c.endRead()

	// Assert
	if err != nil || leftOpen != len(left) {
		t.Fatalf("endRead = %d, %v; want %d", leftOpen, err, len(left))
	}
}

func TestOnlyAStatementRunAgainAndAgainIsKept(t *testing.T) {
	tests := []struct {
		query string
		want  bool
	}{
		{query: "SELECT 1", want: true},
		{query: "\n\t\tSELECT 1", want: true},
		{query: "INSERT INTO t VALUES (?)", want: true},
		{query: "UPDATE t SET n = 1", want: true},
		{query: "DELETE FROM t", want: true},
		{query: "WITH a AS (SELECT 1) SELECT * FROM a", want: true},
		{query: "BEGIN", want: true},
		{query: "ROLLBACK", want: true},
		{query: "SELECT 1; SELECT 2"},
		{query: "CREATE TABLE u (n)"},
		{query: "PRAGMA data_version"},
		{query: "ATTACH DATABASE ? AS watcher"},
		{query: ""},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			// Act
			got := keptPrepared(tt.query)

			// Assert
			if got != tt.want {
				t.Fatalf("keptPrepared(%q) = %v, want %v", tt.query, got, tt.want)
			}
		})
	}
}

func TestAStatementRunAgainIsPreparedOnce(t *testing.T) {
	// Arrange
	c, under := openStateConn(t)

	// Act
	for range 3 {
		run(t, c, `SELECT n FROM t`)
		execOn(t, c, `UPDATE t SET n = n`)
	}

	// Assert
	if got := strings.Join(under.prepares, ", "); got != `SELECT n FROM t, UPDATE t SET n = n` {
		t.Fatalf("prepared %s; want each once", got)
	}
}

func TestAKeptStatementFollowsAChangeOfTheSchema(t *testing.T) {
	// Arrange
	c, _ := openStateConn(t)
	run(t, c, `SELECT * FROM t`)
	execOn(t, c, `ALTER TABLE t ADD COLUMN word TEXT NOT NULL DEFAULT 'later'`)

	// Act
	rows := open(t, c, `SELECT * FROM t`)
	defer rows.Close()

	// Assert
	if got := firstOf(t, rows); len(rows.Columns()) != 2 || !strings.Contains(got, "later") {
		t.Fatalf("the kept statement answered %v %q, want the new column", rows.Columns(), got)
	}
}

func TestAStatementWhoseResultIsOpenIsNotSharedWithItsNextRun(t *testing.T) {
	// Arrange
	c, under := openStateConn(t)
	execOn(t, c, `INSERT INTO t VALUES (2)`)
	first := open(t, c, `SELECT n FROM t ORDER BY n`)
	defer first.Close()
	firstRow := firstOf(t, first)

	// Act
	second := open(t, c, `SELECT n FROM t ORDER BY n`)
	defer second.Close()

	// Assert
	if got := []string{firstRow, firstOf(t, second), firstOf(t, first)}; got[0] != "1" || got[1] != "1" || got[2] != "2" {
		t.Fatalf("the first result, the second, and the first again = %v; want 1, 1 and 2", got)
	}
	if kept := c.stmts.recent.Len(); kept != 2 || len(under.prepares) != 2 {
		t.Fatalf("%d statements kept of %v, want the INSERT and the one SELECT", kept, under.prepares)
	}
}

func TestTheLeastRecentlyRunStatementGoesFirst(t *testing.T) {
	numbered := func(i int) string { return fmt.Sprintf("SELECT n + %d FROM t", i) }
	tests := []struct {
		name string
		// before runs with every place taken, by the statements 0 to statementsKept-1.
		before   func(t *testing.T, c *stateConn)
		wantGone int
	}{
		{name: "the first one run", before: func(*testing.T, *stateConn) {}, wantGone: 0},
		{name: "not the first, run again since", before: func(t *testing.T, c *stateConn) { run(t, c, numbered(0)) }, wantGone: 1},
		{name: "not one still running", wantGone: 1, before: func(t *testing.T, c *stateConn) {
			rows := open(t, c, numbered(0))
			t.Cleanup(func() { rows.Close() })
			for i := 1; i < statementsKept; i++ {
				run(t, c, numbered(i))
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, _ := openStateConn(t)
			for i := range statementsKept {
				run(t, c, numbered(i))
			}
			tt.before(t, c)

			// Act
			run(t, c, numbered(statementsKept))

			// Assert
			if kept := c.stmts.recent.Len(); kept != statementsKept || len(c.stmts.byQuery) != statementsKept {
				t.Fatalf("%d statements kept, %d by their text; want %d", kept, len(c.stmts.byQuery), statementsKept)
			}
			for i := range statementsKept + 1 {
				if _, kept := c.stmts.byQuery[numbered(i)]; kept == (i == tt.wantGone) {
					t.Fatalf("statement %d is kept: %v; want only %d gone", i, kept, tt.wantGone)
				}
			}
		})
	}
}

func TestAStatementWhoseRunFailedIsDropped(t *testing.T) {
	const insert = `INSERT INTO t VALUES (?)`
	broken := errors.New("the result would not close")
	arg := func(n int64) []driver.NamedValue { return []driver.NamedValue{{Ordinal: 1, Value: n}} }
	tests := []struct {
		name  string
		query string
		wrap  func(driver.Stmt) driver.Stmt
		fail  func(c *stateConn) error
	}{
		{name: "an execution", query: insert, fail: func(c *stateConn) error {
			_, err := c.ExecContext(context.Background(), insert, arg(1))
			return err
		}},
		{name: "a query", query: insert, fail: func(c *stateConn) error {
			_, err := c.QueryContext(context.Background(), insert, arg(1))
			return err
		}},
		{name: "a result that would not close", query: `SELECT n FROM t`,
			wrap: func(s driver.Stmt) driver.Stmt { return stubbornStmt{sqliteStmt: s.(sqliteStmt), rowsCloseErr: broken} },
			fail: func(c *stateConn) error {
				rows, err := c.QueryContext(context.Background(), `SELECT n FROM t`, nil)
				if err != nil {
					return err
				}
				return rows.Close()
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, under := openStateConn(t)
			under.wrap = tt.wrap

			// Act
			err := tt.fail(c)

			// Assert
			if err == nil {
				t.Fatal("the run did not fail")
			}
			if _, kept := c.stmts.byQuery[tt.query]; kept {
				t.Fatal("the statement is still kept")
			}
			if c.openRows != 0 {
				t.Fatalf("%d results counted open, want none", c.openRows)
			}
			if _, err := c.ExecContext(context.Background(), insert, arg(2)); err != nil {
				t.Fatalf("the next run = %v, want it to stand on its own", err)
			}
		})
	}
}

func TestAStatementThatCannotBePreparedIsAnError(t *testing.T) {
	tests := []struct {
		name  string
		query string
		wrap  func(driver.Stmt) driver.Stmt
		want  string
	}{
		{name: "SQLite refuses it", query: `SELECT n FROM nowhere`, want: "no such table"},
		{name: "the driver's statement lacks a part", query: `SELECT n FROM t`, want: "lacks a part the state database uses",
			wrap: func(s driver.Stmt) driver.Stmt { return struct{ driver.Stmt }{s} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, under := openStateConn(t)
			under.wrap = tt.wrap

			// Act
			_, queryErr := c.QueryContext(context.Background(), tt.query, nil)
			_, execErr := c.ExecContext(context.Background(), tt.query, nil)

			// Assert
			for _, err := range []error{queryErr, execErr} {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("query = %v, exec = %v; want both to say %q", queryErr, execErr, tt.want)
				}
			}
			if kept := c.stmts.recent.Len(); kept != 0 || c.openRows != 0 {
				t.Fatalf("%d statements kept and %d results open, want none", kept, c.openRows)
			}
		})
	}
}

func TestAStatementThatWillNotCloseIsAnError(t *testing.T) {
	broken := errors.New("the statement would not close")
	stubborn := func(s driver.Stmt) driver.Stmt { return stubbornStmt{sqliteStmt: s.(sqliteStmt), closeErr: broken} }
	tests := []struct {
		name string
		act  func(t *testing.T, c *stateConn) error
	}{
		{name: "dropped to make room", act: func(t *testing.T, c *stateConn) error {
			for i := range statementsKept {
				run(t, c, fmt.Sprintf("SELECT n + %d FROM t", i))
			}
			_, err := c.QueryContext(context.Background(), `SELECT n FROM t`, nil)
			return err
		}},
		{name: "dropped after a failed run", act: func(_ *testing.T, c *stateConn) error {
			_, err := c.ExecContext(context.Background(), `INSERT INTO t VALUES (1)`, nil)
			return err
		}},
		{name: "closed with its connection", act: func(t *testing.T, c *stateConn) error {
			run(t, c, `SELECT n FROM t`)
			return c.Close()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, under := openStateConn(t)
			under.wrap = stubborn

			// Act
			err := tt.act(t, c)

			// Assert
			if !errors.Is(err, broken) {
				t.Fatalf("err = %v, want the statement's own", err)
			}
		})
	}
}

func TestClosingAConnectionClosesItsStatementsAndSaysWhyItCouldNot(t *testing.T) {
	// Arrange
	c, under := openStateConn(t)
	under.closeErr = errors.New("the connection would not close")
	run(t, c, `SELECT n FROM t`)
	run(t, c, `SELECT n + 1 FROM t`)

	// Act
	err := c.Close()

	// Assert
	if !errors.Is(err, under.closeErr) {
		t.Fatalf("Close = %v, want the connection's own error", err)
	}
	if kept := c.stmts.recent.Len(); kept != 0 || len(c.stmts.byQuery) != 0 {
		t.Fatalf("%d statements kept by a closed connection", kept)
	}
}
