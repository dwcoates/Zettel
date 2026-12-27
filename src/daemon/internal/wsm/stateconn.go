package wsm

import (
	"container/list"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"modernc.org/sqlite"
)

// A CONNECTION TO THE STATE DATABASE KNOWS WHAT IT HOLDS, so no operation has
// to ask SQLite: whether the Watcher's views stand on it (watcherservice.go),
// whether a read's transaction is open on it, and the statements it has
// prepared. All three live and die with the connection, whatever replaces it.

// sqliteConn is what the driver's connections answer.
type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.Pinger
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
	// NewRestore begins copying the database at srcURI over the connection's.
	NewRestore(srcURI string) (*sqlite.Backup, error)
}

// stateConn is one connection to the state database. database/sql gives it to
// one goroutine at a time.
type stateConn struct {
	sqliteConn
	// watcher is how the Watcher's views stand on the connection.
	watcher watcherStanding
	// reading is whether a read's transaction is open (beginRead).
	reading bool
	// openRows counts the results not closed yet.
	openRows int
	// spoiled makes the pool close the connection instead of keeping it: what
	// it holds could not be put right.
	spoiled bool
	stmts   stmtCache
}

// stateConnector opens the connections of one DSN.
type stateConnector struct {
	dsn string
	// sqlite opens the connections underneath.
	sqlite driver.Driver
}

// Connect implements driver.Connector.
func (c stateConnector) Connect(context.Context) (driver.Conn, error) {
	opened, err := c.sqlite.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	conn, ok := opened.(sqliteConn)
	if !ok {
		return nil, errors.Join(fmt.Errorf("wsm: the driver's connection %T lacks a part the state database uses", opened), opened.Close())
	}
	return &stateConn{sqliteConn: conn}, nil
}

// Driver implements driver.Connector.
func (c stateConnector) Driver() driver.Driver { return c.sqlite }

// openConns answers a pool of at most LIMIT connections on DSN, each kept once
// opened, with its views and its statements.
func openConns(dsn string, limit int) *sql.DB {
	conns := sql.OpenDB(stateConnector{dsn: dsn, sqlite: &sqlite.Driver{}})
	conns.SetMaxOpenConns(limit)
	conns.SetMaxIdleConns(limit)
	return conns
}

// onStateConn runs FN on the stateConn beneath CONN.
func onStateConn(conn *sql.Conn, fn func(*stateConn) error) error {
	return conn.Raw(func(driverConn any) error { return fn(driverConn.(*stateConn)) })
}

// IsValid implements driver.Validator: the pool closes a connection that
// answers false instead of keeping it. ONE STILL INSIDE A READ'S TRANSACTION IS
// CLOSED, and its transaction with it, so none can outlive its operation.
func (c *stateConn) IsValid() bool {
	return !c.spoiled && !c.reading && c.sqliteConn.IsValid()
}

// beginRead opens a read's transaction. SQLite takes its snapshot at the first
// statement that reads, not here.
func (c *stateConn) beginRead() error {
	if _, err := c.ExecContext(context.Background(), `BEGIN`, nil); err != nil {
		c.spoiled = true
		return err
	}
	c.reading = true
	return nil
}

// endRead ends the transaction beginRead opened, and answers how many results
// the read left open. A connection whose transaction would not end is spoiled.
func (c *stateConn) endRead() (leftOpen int, err error) {
	if _, err := c.ExecContext(context.Background(), `ROLLBACK`, nil); err != nil {
		c.spoiled = true
		return c.openRows, err
	}
	c.reading = false
	return c.openRows, nil
}

// statementsKept bounds the statements one connection keeps prepared. Parsing
// was most of a short read: with its statements kept, a read of one workspace
// went from 206us to 51us, and from 270us of CPU to 104us (measured 2026-12-24
// on a private copy of the live file, host load about 60). The memory of 128 of
// them was lost in the noise of a connection's own.
const statementsKept = 128

// keptPrefixes begin the statements worth keeping prepared: the ones the store
// runs again and again. Everything else, the layout's scripts above all, is
// parsed when it runs.
var keptPrefixes = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "WITH", "BEGIN", "ROLLBACK"}

// keptPrepared answers whether QUERY is one statement worth keeping prepared.
func keptPrepared(query string) bool {
	if strings.Contains(query, ";") {
		return false
	}
	query = strings.TrimSpace(query)
	for _, prefix := range keptPrefixes {
		if strings.HasPrefix(query, prefix) {
			return true
		}
	}
	return false
}

// preparedStmt is one statement a connection keeps.
type preparedStmt struct {
	query string
	stmt  sqliteStmt
	// running is whether a result of it is still open. A second run of its
	// text meanwhile is parsed on its own.
	running bool
}

// sqliteStmt is what the driver's statements answer.
type sqliteStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

// stmtCache is the statements a connection keeps prepared, by their text, the
// least recently run dropped first. SQLite parses one again by itself when the
// schema it was parsed against has changed.
type stmtCache struct {
	byQuery map[string]*list.Element
	// recent holds the *preparedStmt of each, the last run first.
	recent list.List
}

// prepared answers the kept statement of QUERY, marked as running, preparing it
// first when it is not kept yet. It answers nil when QUERY must run on its own.
func (c *stateConn) prepared(ctx context.Context, query string) (*preparedStmt, error) {
	if kept, ok := c.stmts.byQuery[query]; ok {
		p := kept.Value.(*preparedStmt)
		if p.running {
			return nil, nil
		}
		c.stmts.recent.MoveToFront(kept)
		p.running = true
		return p, nil
	}
	if !keptPrepared(query) {
		return nil, nil
	}
	opened, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	stmt, ok := opened.(sqliteStmt)
	if !ok {
		return nil, errors.Join(fmt.Errorf("wsm: the driver's statement %T lacks a part the state database uses", opened), opened.Close())
	}
	p := &preparedStmt{query: query, stmt: stmt, running: true}
	if c.stmts.byQuery == nil {
		c.stmts.byQuery = map[string]*list.Element{}
	}
	c.stmts.byQuery[query] = c.stmts.recent.PushFront(p)
	if err := c.trimStatements(); err != nil {
		p.running = false
		return nil, err
	}
	return p, nil
}

// trimStatements drops the least recently run statements past statementsKept,
// passing over the ones still running.
func (c *stateConn) trimStatements() error {
	var errs []error
	for oldest := c.stmts.recent.Back(); oldest != nil && c.stmts.recent.Len() > statementsKept; {
		next := oldest.Prev()
		if p := oldest.Value.(*preparedStmt); !p.running {
			errs = append(errs, c.drop(p))
		}
		oldest = next
	}
	return errors.Join(errs...)
}

// drop closes P and keeps it no longer.
func (c *stateConn) drop(p *preparedStmt) error {
	c.stmts.recent.Remove(c.stmts.byQuery[p.query])
	delete(c.stmts.byQuery, p.query)
	return p.stmt.Close()
}

// ran gives P back after a run that ended ERR. A STATEMENT WHOSE RUN FAILED IS
// DROPPED: the driver leaves what it was bound to in place on some failures.
func (c *stateConn) ran(p *preparedStmt, err error) error {
	p.running = false
	if err == nil {
		return nil
	}
	if dropErr := c.drop(p); dropErr != nil {
		return errors.Join(err, dropErr)
	}
	return err
}

// ExecContext implements driver.ExecerContext on the kept statements.
func (c *stateConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	p, err := c.prepared(ctx, query)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return c.sqliteConn.ExecContext(ctx, query, args)
	}
	res, err := p.stmt.ExecContext(ctx, args)
	if err := c.ran(p, err); err != nil {
		return nil, err
	}
	return res, nil
}

// QueryContext implements driver.QueryerContext on the kept statements.
func (c *stateConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	p, err := c.prepared(ctx, query)
	if err != nil {
		return nil, err
	}
	var rows driver.Rows
	if p == nil {
		rows, err = c.sqliteConn.QueryContext(ctx, query, args)
	} else if rows, err = p.stmt.QueryContext(ctx, args); err != nil {
		err = c.ran(p, err)
	}
	if err != nil {
		return nil, err
	}
	c.openRows++
	return &stateRows{Rows: rows, conn: c, stmt: p}, nil
}

// Close implements driver.Conn, the kept statements first. database/sql closes a
// connection only once every result of it is closed, so none of them is running.
func (c *stateConn) Close() error {
	var errs []error
	for kept := c.stmts.recent.Front(); kept != nil; kept = kept.Next() {
		errs = append(errs, kept.Value.(*preparedStmt).stmt.Close())
	}
	c.stmts = stmtCache{}
	return errors.Join(append(errs, c.sqliteConn.Close())...)
}

// stateRows is the result of one query on a stateConn.
type stateRows struct {
	driver.Rows
	conn *stateConn
	// stmt is the kept statement the rows come from, nil for one parsed for
	// this query alone.
	stmt *preparedStmt
}

// Close implements driver.Rows.
func (r *stateRows) Close() error {
	err := r.Rows.Close()
	r.conn.openRows--
	if r.stmt != nil {
		return r.conn.ran(r.stmt, err)
	}
	return err
}
