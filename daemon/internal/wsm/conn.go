package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ratewindow"
)

// WRITES HAVE ONE CONNECTION, AND READS HAVE THEIR OWN. Every write of the daemon
// queues for the writer's connection, which is what makes a SELECT-then-write
// free of races. A read takes one of a few query-only connections (readConns),
// and in the write-ahead log's mode it waits for no write and no write waits for
// it. Until 2026-12-24 the two shared one connection, and on 2026-10-24's
// handovers the successor's adoption burst starved it: registrations waited out
// Emacs's 10s budget behind it.
//
// EVERY OPERATION TAKES ITS CONNECTION EXPLICITLY, so the store knows how long
// each one waited for it and held it, and says so when either runs past its
// budget.
//
// WHAT READS RELY ON:
//
//   - One state. A read runs in ONE transaction, however many statements it
//     makes (inReadTransaction), so all of them see the database as it stood at
//     the first.
//   - Its own writes. A write returns once its commit is in the log's index,
//     which every connection of the process maps, and a read's transaction begins
//     after the read is asked for and looks the index up at its first statement.
//     So a read that begins after a write returned sees that write. This needs
//     no connection to be left inside an older transaction, which stateConn's
//     IsValid holds.
//   - The database's own connection where only that one answers rightly
//     (readOnWriter).
//
// A handle with one connection reads on it: an in-memory database, whose
// connections would lock each other out, a background pass (passStore), and any
// handle until its layout is settled (openReaders).

// readConns is how many connections reads have at most; one opens when a read
// finds the others taken.
//
// FOUR, measured 2026-12-24 on a private copy of the live file (312 workspaces),
// 16 goroutines reading one workspace 49 times for each listing of the roster,
// which takes about 25ms, on a 16-core host at load 60: 571 reads a second on
// one connection, 724 on two, 716 on three, 1,291 on four, 1,174 on six and 890
// on eight, each spending more CPU per read past four. The daemon's own reads
// kept less than a tenth of one connection busy, so what the others buy is that
// long reads run beside short ones: three listings at once still leave one.
//
// A connection holds about 1 MB once it has read the schema and a few rows, and
// about 5 MB with its page cache full.
const readConns = 4

// ConnectionRole says whose connection an operation ran on.
type ConnectionRole string

// The roles.
const (
	// ConnectionReader is one of the reads' own connections.
	ConnectionReader ConnectionRole = "reader"
	// ConnectionWriter is the one connection writes queue for.
	ConnectionWriter ConnectionRole = "writer"
)

// connHoldBudget is how long one operation may hold the connection before its
// release is recorded with its caller. The goal set on 2026-12-23 is that no
// hold passes 50ms (250ms until then); a healthy read or write holds it for
// milliseconds. The metrics count every hold, over the budget or not
// (OperationMeter).
const connHoldBudget = 50 * time.Millisecond

// connHoldEvery bounds the hold records to one per interval. The next one
// written counts the holds past budget it stands for and names the longest.
const connHoldEvery = time.Second

// connWaitBudget is how long one operation may wait for the connection before
// the wait is recorded with what held the connection meanwhile. A tenth of
// Emacs's 10s unary budget: a request makes several store calls in turn.
const connWaitBudget = time.Second

// connPressureEvery bounds the pressure records to one per interval: a starved
// connection has every waiter past its budget at once, and one record naming
// the holders says what each of theirs would.
const connPressureEvery = time.Second

// connHoldsKept is how many recent holds the pressure record draws on.
const connHoldsKept = 4096

// connHoldersNamed is how many of the heaviest holders a pressure record names.
const connHoldersNamed = 8

// connCallersNamed is how many of the heaviest callers a pressure record
// names.
const connCallersNamed = 8

// callerFramesNamed is how many frames past the store a hold's caller names
// (callStack.outsideStore).
const callerFramesNamed = 4

// callFramesKept is how many frames of an operation's stack are kept: the
// store's own frames and callerFramesNamed past them.
const callFramesKept = 24

// wsmFunctionPrefix is the qualified-name prefix of this package's functions,
// which a hold's caller is found past (callStack.outsideStore).
const wsmFunctionPrefix = "zettel/daemon/internal/wsm."

// The connection's operations.
const (
	opConnHold     = "daemon.wsm.conn_hold"
	opConnPressure = "daemon.wsm.conn_pressure"
)

// connKey carries the connection an operation holds, so a store call nested
// inside it runs on that connection, and in its transaction: one nested in a
// write sees what the write has written, and would otherwise queue for a second
// connection its pool may never give it.
type connKey struct{}

// connQuerier is what an operation runs its statements on: the connection it
// holds, or the pool when it holds none. *sql.DB and *sql.Conn are both one.
type connQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// q answers the connection ctx's operation holds, or the writer's outside one.
func (s *store) q(ctx context.Context) connQuerier {
	if conn, ok := ctx.Value(connKey{}).(*sql.Conn); ok {
		return conn
	}
	return s.db()
}

// holdsConn answers whether ctx's operation holds a connection.
func holdsConn(ctx context.Context) bool {
	_, held := ctx.Value(connKey{}).(*sql.Conn)
	return held
}

// connPool is the connections an operation takes one of, and their accounting.
type connPool struct {
	conns *sql.DB
	use   *connUse
}

// writer answers the pool of the one connection writes queue for, on HANDLES.
func (s *store) writer(handles *handleState) connPool {
	return connPool{conns: handles.db, use: &s.conns}
}

// reader answers the pool reads take a connection from, on HANDLES.
func (s *store) reader(handles *handleState) connPool {
	if handles.readers == nil {
		return s.writer(handles)
	}
	return connPool{conns: handles.readers, use: &s.readerConns}
}

// withConn runs fn holding one connection of pool, and accounts for the wait and
// the hold. A call nested in an operation that already holds one runs on it,
// unaccounted: its time is its outer operation's. acquired reports whether the
// connection was taken; when it was not, err is why.
func (s *store) withConn(ctx context.Context, pool connPool, kind OperationKind, op string, fields dlog.Context, fn func(context.Context) error) (acquired bool, err error) {
	if holdsConn(ctx) {
		return true, fn(ctx)
	}
	return s.takeConn(ctx, pool, s.now(), kind, op, fields, fn)
}

// takeConn is withConn for an operation that holds no connection and whose wait
// began at ASKED: a write waits for its turn before it waits here (write).
//
// THE CONNECTION IS GIVEN BACK HOWEVER FN ENDS, a panic included.
func (s *store) takeConn(ctx context.Context, pool connPool, asked time.Time, kind OperationKind, op string, fields dlog.Context, fn func(context.Context) error) (acquired bool, err error) {
	caller := captureStack()
	conn, err := pool.conns.Conn(ctx)
	if err != nil {
		if !s.apart {
			pool.use.abandon(kind, op, s.now().Sub(asked))
		}
		return false, err
	}
	// THE HOLD BEGINS HERE: the Watcher's views below are declared on the
	// connection, so their time is time every other operation waits, and an
	// operation whose views fail still held it.
	taken := s.now()
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			s.log.Error(op, "could not return the state database's connection to its pool", withError(fields, closeErr))
			err = errors.Join(err, closeErr)
		}
		// Nothing waits for the connection of a background pass (passStore), so
		// neither its holds nor its waits are the daemon's.
		if !s.apart {
			pool.use.note(s.log, kind, op, caller, fields, asked, taken, s.now())
		}
	}()
	// THE WATCHER'S VIEWS ARE THE CONNECTION'S, declared before any
	// transaction begins on it (watcherservice.go).
	// A caller that gave up mid-declaration is its own cancellation, which
	// pool.conns.Conn above does not record either; the caller sees the error.
	if err := s.ensureWatcherViews(ctx, conn); err != nil {
		if ctx.Err() == nil {
			s.log.Error(op, "could not give the connection the Watcher's views", withError(fields, err))
		}
		return true, err
	}
	return true, fn(context.WithValue(ctx, connKey{}, conn))
}

// inReadTransaction runs fn, a read that holds its connection, in one read
// transaction on that connection.
//
// THE TRANSACTION ENDS WITH THE READ, WHATEVER FN DOES: one left open would keep
// the write-ahead log from starting over, and show every later read on the
// connection an old state.
//
//   - It ends when fn returns, fails or panics, and does not end with fn's
//     context, so it is one transaction for as long as fn runs.
//   - Results fn left open are closed, being bound to the context fn was given,
//     which ends here, and the connection is given back only once each is closed (sql.Conn.Close).
//   - A connection whose transaction would not end is closed, not kept
//     (stateConn.IsValid), which ends it. That is recorded and not answered: what
//     fn read stands.
func (s *store) inReadTransaction(ctx context.Context, op string, fields dlog.Context, fn func(context.Context) error) error {
	conn := ctx.Value(connKey{}).(*sql.Conn)
	if err := onStateConn(conn, (*stateConn).beginRead); err != nil {
		return fmt.Errorf("wsm: begin the read's transaction: %w", err)
	}
	ctx, closeResults := context.WithCancel(ctx)
	// Last, so the results fn left open are counted before they are closed.
	defer closeResults()
	defer func() {
		leftOpen := 0
		err := onStateConn(conn, func(c *stateConn) (err error) {
			leftOpen, err = c.endRead()
			return err
		})
		if err != nil {
			s.log.Error(op, "could not end the read's transaction, so its connection is closed", withError(fields, fmt.Errorf("wsm: end the read's transaction: %w", err)))
		}
		if leftOpen > 0 {
			s.log.Error(op, "the read left results open, which were closed with it", dlog.Merge(fields, dlog.Context{"results": leftOpen}))
		}
	}()
	return fn(ctx)
}

// callStack is where a store call came from: the return addresses alone.
//
// CAPTURED ON EVERY OPERATION, NAMED ONLY FOR A RECORD. Naming the frames is
// most of a walk's cost: measured 2026-12-23 twenty frames deep, a named caller
// cost 1.4 to 2.4us and six allocations, its addresses alone 0.5 to 1.0us and
// none. The addresses are kept for every hold, not only one past its budget,
// because a pressure record names the callers of the short holds that starved a
// waiter together (outsideStore).
type callStack struct {
	pcs [callFramesKept]uintptr
	n   int
}

// captureStack answers its caller's stack, innermost frame first.
func captureStack() callStack {
	var c callStack
	c.n = runtime.Callers(2, c.pcs[:])
	return c
}

// outsideStore names the functions outside this package that made the
// store call being accounted: the first callerFramesNamed frames past every
// wsm frame on the stack, innermost first, joined by "<-".
//
// A HOLD NAMES ITS CALLER, NOT ONLY ITS OPERATION. On the 2026-11-23 15:35
// handover the pressure records named `daemon.wsm.workspace` 2,372 times in
// one second, and that read has dozens of callers across the daemon: which
// one repeated it could not be read from the logs. Four frames, because the
// nearest callers are often shared helpers (the server's registry read is a
// closure inside a generic read inside readRegistry, three frames deep)
// whose own caller is the one that repeats: two named only the helpers on
// the 19:29 handover.
func (c callStack) outsideStore() string {
	return c.past(func(function string) bool { return strings.HasPrefix(function, wsmFunctionPrefix) })
}

// past names the first callerFramesNamed frames past the leading run of frames
// INSIDE reports true for, innermost first, joined by "<-", each without its
// "zettel/daemon/internal/" prefix.
func (c callStack) past(inside func(function string) bool) string {
	frames := runtime.CallersFrames(c.pcs[:c.n])
	var named []string
	for len(named) < callerFramesNamed {
		frame, more := frames.Next()
		if frame.Function != "" && (len(named) > 0 || !inside(frame.Function)) {
			named = append(named, strings.TrimPrefix(frame.Function, "zettel/daemon/internal/"))
		}
		if !more {
			break
		}
	}
	if len(named) == 0 {
		return "unknown"
	}
	return strings.Join(named, "<-")
}

// connUse is the accounting of the operations' use of the connections of one
// role.
type connUse struct {
	// role is whose connections they are. Set once at open.
	role ConnectionRole
	// meter counts every wait and hold (WithOperationMeter); nil counts
	// none. Set once at open.
	meter OperationMeter

	mu sync.Mutex
	// holds is a ring of the most recent holds, grown to connHoldsKept; next
	// is where the next one goes.
	holds []connHold
	next  int
	// overBudget admits one hold record per connHoldEvery, and counts the
	// holds past budget it absorbed since; longestAbsorbed is the longest of
	// those.
	overBudget      ratewindow.Window
	longestAbsorbed connHold
	// pressure admits one pressure record per connPressureEvery, and counts
	// the waits past budget it absorbed since.
	pressure ratewindow.Window
}

// connHold is one operation's hold of the connection.
type connHold struct {
	op string
	// caller is where the call came from, named only for a record
	// (callStack.outsideStore).
	caller   callStack
	released time.Time
	held     time.Duration
}

// abandon accounts a wait that ended without the connection: its caller gave
// up, or the pool closed. It is time a caller waited, and no run of the
// operation.
func (u *connUse) abandon(kind OperationKind, op string, waited time.Duration) {
	if u.meter != nil {
		u.meter.ObserveStateWait(op, OperationUse{Kind: kind, Conn: u.role}, waited)
	}
}

// note accounts one operation's use, made by CALLER: asked when it asked for
// the connection, taken when it got it, released when it gave it back.
func (u *connUse) note(log dlog.Logger, kind OperationKind, op string, caller callStack, fields dlog.Context, asked, taken, released time.Time) {
	waited, held := taken.Sub(asked), released.Sub(taken)
	if u.meter != nil {
		u.meter.ObserveStateWait(op, OperationUse{Kind: kind, Conn: u.role}, waited)
		u.meter.ObserveStateHold(op, OperationUse{Kind: kind, Conn: u.role}, held)
	}
	over, starved := u.keep(connHold{op: op, caller: caller, released: released, held: held}, asked, taken)
	// THE RECORDS ARE BUILT AND WRITTEN OUTSIDE THE LOCK every operation takes.
	if over.admitted {
		record := dlog.Context{
			"operation": op, "connection": string(u.role), "caller": caller.outsideStore(), "held_ms": held.Milliseconds(), "waited_ms": waited.Milliseconds(),
			"budget_ms": connHoldBudget.Milliseconds(), "holds_past_budget_since_last": over.absorbed,
		}
		if over.absorbed > 0 {
			record["longest_since_last_operation"] = over.longest.op
			record["longest_since_last_caller"] = over.longest.caller.outsideStore()
			record["longest_since_last_held_ms"] = over.longest.held.Milliseconds()
			record["longest_since_last_released_ms_ago"] = released.Sub(over.longest.released).Milliseconds()
		}
		if u.role == ConnectionReader {
			log.Info(opConnHold, "a read held one of the state database's read connections past its budget; the write-ahead log could not start over meanwhile",
				dlog.Merge(fields, record))
		} else {
			log.Info(opConnHold, "an operation held the state database's writing connection past its budget; every write waited behind it",
				dlog.Merge(fields, record))
		}
	}
	if starved.admitted {
		holders, total := heaviestHolders(starved.meanwhile)
		log.With(fields).Info(opConnPressure, "an operation waited past its budget for one of the state database's {connection} connections; the operations named held them meanwhile",
			dlog.Context{
				"operation": op, "connection": string(u.role), "caller": caller.outsideStore(), "waited_ms": waited.Milliseconds(), "budget_ms": connWaitBudget.Milliseconds(),
				"holds_meanwhile": len(starved.meanwhile), "held_meanwhile_ms": total.Milliseconds(), "holders": holders,
				"callers":                      heaviestCallers(starved.meanwhile),
				"waits_past_budget_since_last": starved.absorbed,
			})
	}
}

// overBudgetHold is what a hold record says beside the hold itself.
type overBudgetHold struct {
	admitted bool
	// absorbed counts the holds past budget no record was written for since
	// the last one, and longest is the longest of them.
	absorbed int
	longest  connHold
}

// starvedWait is what a pressure record says beside the wait itself.
type starvedWait struct {
	admitted bool
	// absorbed counts the waits past budget no record was written for since
	// the last one.
	absorbed int
	// meanwhile is every kept hold released while the operation waited.
	meanwhile []connHold
}

// keep adds HOLD, asked for at ASKED and taken at TAKEN, to the recent holds,
// and answers which records it is due.
func (u *connUse) keep(hold connHold, asked, taken time.Time) (over overBudgetHold, starved starvedWait) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if hold.held >= connHoldBudget {
		u.overBudget.Every = connHoldEvery
		over.admitted, over.absorbed = u.overBudget.Admit(hold.released)
		if over.admitted {
			over.longest, u.longestAbsorbed = u.longestAbsorbed, connHold{}
		} else if hold.held > u.longestAbsorbed.held {
			u.longestAbsorbed = hold
		}
	}
	if taken.Sub(asked) >= connWaitBudget {
		u.pressure.Every = connPressureEvery
		starved.admitted, starved.absorbed = u.pressure.Admit(hold.released)
		if starved.admitted {
			starved.meanwhile = u.releasedBetween(asked, taken)
		}
	}
	if u.next == len(u.holds) {
		u.holds = append(u.holds, hold)
	} else {
		u.holds[u.next] = hold
	}
	u.next = (u.next + 1) % connHoldsKept
	return over, starved
}

// releasedBetween answers the kept holds released in [from, to]. Called with
// mu held.
func (u *connUse) releasedBetween(from, to time.Time) []connHold {
	var holds []connHold
	for _, h := range u.holds {
		if !h.released.Before(from) && !h.released.After(to) {
			holds = append(holds, h)
		}
	}
	return holds
}

// heaviestHolders names the operations that held longest in all among HOLDS,
// each as "operation count×total_ms", heaviest first, with how long every hold
// took in all.
func heaviestHolders(holds []connHold) (holders []string, total time.Duration) {
	return heaviest(holds, connHoldersNamed, func(h connHold) string { return h.op })
}

// heaviestCallers names the callers that held longest in all among HOLDS, each
// as "operation<-caller count×total_ms", heaviest first. Each distinct stack is
// named once, however many holds it made.
func heaviestCallers(holds []connHold) []string {
	names := map[callStack]string{}
	callers, _ := heaviest(holds, connCallersNamed, func(h connHold) string {
		name, ok := names[h.caller]
		if !ok {
			name = h.caller.outsideStore()
			names[h.caller] = name
		}
		return h.op + "<-" + name
	})
	return callers
}

// heaviest tallies HOLDS by KEY and names the LIMIT heaviest, each as
// "key count×total_ms", heaviest first, with how long every hold took in all.
func heaviest(holds []connHold, limit int, key func(connHold) string) (named []string, total time.Duration) {
	type tally struct {
		key   string
		count int
		held  time.Duration
	}
	byKey := map[string]*tally{}
	for _, h := range holds {
		k := key(h)
		t, ok := byKey[k]
		if !ok {
			t = &tally{key: k}
			byKey[k] = t
		}
		t.count++
		t.held += h.held
		total += h.held
	}
	tallies := make([]*tally, 0, len(byKey))
	for _, t := range byKey {
		tallies = append(tallies, t)
	}
	sort.Slice(tallies, func(i, j int) bool {
		if tallies[i].held != tallies[j].held {
			return tallies[i].held > tallies[j].held
		}
		return tallies[i].key < tallies[j].key
	})
	if len(tallies) > limit {
		tallies = tallies[:limit]
	}
	named = make([]string, 0, len(tallies))
	for _, t := range tallies {
		named = append(named, t.key+" "+strconv.Itoa(t.count)+"×"+strconv.FormatInt(t.held.Milliseconds(), 10)+"ms")
	}
	return named, total
}
