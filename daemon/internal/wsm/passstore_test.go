package wsm

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// opTestPass is the operation these passes record under.
const opTestPass = "daemon.wsm.test_pass"

// syncLevel answers how S's connection flushes its commits: 0 never, 1 at a
// checkpoint, 2 at each.
func syncLevel(t *testing.T, s *store) int {
	t.Helper()
	return scalar[int](t, s, `PRAGMA synchronous`)
}

// passOver opens a pass's store on S and closes it when the test ends.
func passOver(t *testing.T, s *store) *store {
	t.Helper()
	pass, closePass, err := s.passStore(context.Background(), opTestPass, nil)
	if err != nil {
		t.Fatalf("passStore: %v", err)
	}
	t.Cleanup(closePass)
	return pass
}

func TestAPassLeavesItsCommitsUnflushedAndTheDaemonsFlushed(t *testing.T) {
	tests := []struct {
		name              string
		opts              []Option
		wantPass, wantOwn int
	}{
		{name: "a live daemon's handle", wantPass: 1, wantOwn: 2},
		{name: "a test run's handle, which flushes nothing", opts: []Option{WithUnsyncedWrites()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db, err := Open(context.Background(), filepath.Join(t.TempDir(), "wsm.db"), tt.opts...)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { db.Close() })
			s := db.(*store)

			// Act
			pass := passOver(t, s)

			// Assert
			if got, own := syncLevel(t, pass), syncLevel(t, s); got != tt.wantPass || own != tt.wantOwn {
				t.Fatalf("the pass stands at level %d beside the daemon's %d, want %d and %d", got, own, tt.wantPass, tt.wantOwn)
			}
		})
	}
}

func TestAPassNeverWaitsForTheDaemonsConnection(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	pass := passOver(t, s)
	moved := 0

	// Act: the move runs while the daemon's writing connection is held.
	err := s.readOnWriter(context.Background(), opTestPass, nil, func(context.Context) (err error) {
		moved, _, err = pass.moveEachDurableRow(context.Background(), opTestPass, nil, []durableRowKey{{workspace: string(ws.ID), row: "run-1"}}, moveRunRow)
		return err
	})

	// Assert
	if err != nil || moved != 1 {
		t.Fatalf("moved %d rows, %v; want the one", moved, err)
	}
	requireSplit(t, s, ws.ID, "run-1", "FAIL a")
}

func TestAPassTakesTheTurnAloneAndTheDaemonsWritesShareTheirs(t *testing.T) {
	tests := []struct {
		name                string
		holder              func(s, pass *store) *store
		wantWrite, wantPass bool
	}{
		{name: "during a transaction of the pass", holder: func(_, pass *store) *store { return pass }},
		{name: "during a write of the daemon", holder: func(s, _ *store) *store { return s }, wantWrite: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			pass := passOver(t, s)
			free := func(share int64) bool {
				taken := s.writeTurn.TryAcquire(share)
				if taken {
					s.writeTurn.Release(share)
				}
				return taken
			}
			var write, alone bool

			// Act
			err := tt.holder(s, pass).write(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error {
				write, alone = free(sharedTurn), free(wholeTurn)
				return nil
			})

			// Assert
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			if write != tt.wantWrite || alone != tt.wantPass {
				t.Fatalf("a write of the daemon can go: %v, a pass: %v; want %v and %v", write, alone, tt.wantWrite, tt.wantPass)
			}
		})
	}
}

func TestAWaitForATurnEndsWithItsCaller(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	pass := passOver(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false

	// Act
	var during error
	err := pass.write(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error {
		during = s.inTurn(ctx, opTestPass, nil, func(time.Time) error { ran = true; return nil })
		return nil
	})

	// Assert
	if err != nil || !errors.Is(during, context.Canceled) || ran {
		t.Fatalf("write = %v, the wait = %v, ran %v; want the wait ended by its caller", err, during, ran)
	}
}

func TestAPassCutWhileItIsQueuedHoldsNoLaterWriteBack(t *testing.T) {
	// Arrange: a write holds its share of the turn, so a pass that asks is
	// queued, and no later write is let past it.
	s, _ := fileStore(t)
	pass := passOver(t, s)
	free := func() bool {
		taken := s.writeTurn.TryAcquire(sharedTurn)
		if taken {
			s.writeTurn.Release(sharedTurn)
		}
		return taken
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran, freed := false, false
	var cut error

	// Act
	err := s.write(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error {
		ended := make(chan error, 1)
		go func() {
			ended <- pass.inTurn(ctx, opTestPass, nil, func(time.Time) error { ran = true; return nil })
		}()
		for free() {
			runtime.Gosched()
		}
		cancel()
		cut = <-ended
		freed = free()
		return nil
	})

	// Assert
	if err != nil || !errors.Is(cut, context.Canceled) || ran {
		t.Fatalf("write = %v, the queued pass = %v, ran %v; want it ended by its caller", err, cut, ran)
	}
	if !freed {
		t.Fatal("a write asked for now would wait behind the pass that gave up, want it let go")
	}
}

func TestAWriteSaysHowLongItWaitedForAPass(t *testing.T) {
	tests := []struct {
		name   string
		waited time.Duration
		want   any
	}{
		{name: "no time", want: nil},
		{name: "under a millisecond", waited: time.Millisecond - 1, want: nil},
		{name: "past the wait budget", waited: connWaitBudget, want: connWaitBudget.Milliseconds()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the clock goes on between the write's asking for its turn
			// and its taking it, and a hold past its budget is what is recorded.
			s, log := fileStore(t)
			at, looks := time.Unix(1, 0), 0
			s.now = func() time.Time {
				if looks++; looks == 2 {
					at = at.Add(tt.waited)
				}
				return at
			}

			// Act
			err := s.write(context.Background(), opTestPass, dlog.Context{"row": "run-1"}, func(context.Context, *sql.Tx) error {
				at = at.Add(connHoldBudget)
				return nil
			})

			// Assert
			got, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: opConnHold})
			if err != nil || !ok {
				t.Fatalf("write = %v, recorded %v; want the hold recorded", err, ok)
			}
			if waited := got.Context["waited_for_a_pass_ms"]; waited != tt.want || got.Context["row"] != "run-1" {
				t.Fatalf("record context = %v, want a wait for a pass of %v", got.Context, tt.want)
			}
		})
	}
}

func TestAWriteTakesItsTurnBeforeTheConnection(t *testing.T) {
	// Arrange: a write looks at the clock as it asks for its turn, and again as
	// soon as it has it.
	s, _ := fileStore(t)
	var held []int
	s.now = func() time.Time {
		held = append(held, s.db().Stats().InUse)
		return time.Now()
	}

	// Act
	err := s.write(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error { return nil })

	// Assert: a read waits for nothing a write holds while it waits.
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(held) < 3 || held[0] != 0 || held[1] != 0 || held[2] != 1 {
		t.Fatalf("connections held at each look = %v, want none as the write asks for its turn and as it takes it, then one", held)
	}
}

// cutInTheDriver is a context found ended only once the driver has answered:
// nothing that waits on it is woken.
type cutInTheDriver struct{ context.Context }

func (cutInTheDriver) Err() error { return context.Canceled }

func TestABeginItsCallerCutIsNoFailure(t *testing.T) {
	// Arrange: another connection keeps the file's write lock, so the driver
	// refuses the BEGIN with its own error, at once.
	s, log := fileStore(t)
	scalar[int](t, s, `PRAGMA busy_timeout = 0`)
	holder, err := passOver(t, s).db().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer holder.Rollback()

	// Act
	err = s.write(cutInTheDriver{context.Background()}, opTestPass, nil, func(context.Context, *sql.Tx) error { return nil })

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("write = %v, want its caller's end", err)
	}
	if _, ok := recordFor(log, opTestPass, "info", writeCancelledMessage); !ok {
		t.Fatalf("records = %v, want the cut at INFO", log.Records())
	}
}

func TestAWriteInsideAnotherOperationIsRefused(t *testing.T) {
	tests := []struct {
		name  string
		outer func(s *store, inner func(context.Context) error) error
	}{
		{name: "a read", outer: func(s *store, inner func(context.Context) error) error {
			return s.read(context.Background(), opTestPass, nil, inner)
		}},
		{name: "a write", outer: func(s *store, inner func(context.Context) error) error {
			return s.write(context.Background(), opTestPass, nil, func(ctx context.Context, _ *sql.Tx) error { return inner(ctx) })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			ran := false

			// Act
			err := tt.outer(s, func(ctx context.Context) error {
				return s.write(ctx, opTestPass, nil, func(context.Context, *sql.Tx) error { ran = true; return nil })
			})

			// Assert
			if err == nil || ran {
				t.Fatalf("the inner write = %v, ran %v; want it refused", err, ran)
			}
			if _, ok := recordFor(log, opTestPass, "error", "refused a write inside another operation"); !ok {
				t.Fatalf("records = %v, want the refusal at ERROR", log.Records())
			}
		})
	}
}

func TestATurnEndsWithItsTransactionHoweverThatEnds(t *testing.T) {
	refused := errors.New("refused")
	writing := func(s *store, answer func() error) error {
		return s.write(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error { return answer() })
	}
	tests := []struct {
		name    string
		take    func(t *testing.T, s *store) error
		wantErr bool
	}{
		{name: "committed", take: func(_ *testing.T, s *store) error { return writing(s, func() error { return nil }) }},
		{name: "refused", wantErr: true, take: func(_ *testing.T, s *store) error { return writing(s, func() error { return refused }) }},
		{name: "never begun", wantErr: true, take: func(t *testing.T, s *store) error {
			if err := s.db().Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			return writing(s, func() error { return nil })
		}},
		{name: "panicked", wantErr: true, take: func(_ *testing.T, s *store) (err error) {
			defer func() { err = fmt.Errorf("%v", recover()) }()
			return s.inTurn(context.Background(), opTestPass, nil, func(time.Time) error { panic(refused) })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)

			// Act
			err := tt.take(t, s)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("the transaction ended %v, want an error: %v", err, tt.wantErr)
			}
			if !s.writeTurn.TryAcquire(wholeTurn) {
				t.Fatal("the turn is still taken, want it free for the next write")
			}
		})
	}
}

func TestAPassThatHoldsItsTurnPastTheBudgetIsRecorded(t *testing.T) {
	const record = "a background pass held its turn to write the state database past the budget; every write of the daemon waited behind it"
	tests := []struct {
		name string
		held time.Duration
		want bool
	}{
		{name: "under the budget", held: connHoldBudget - time.Millisecond},
		{name: "at the budget", held: connHoldBudget, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			pass := passOver(t, s)
			at := time.Unix(1, 0)
			pass.now = func() time.Time { return at }

			// Act
			err := pass.inTurn(context.Background(), opTestPass, dlog.Context{"row": "run-1"}, func(time.Time) error {
				at = at.Add(tt.held)
				return nil
			})

			// Assert
			got, ok := recordFor(log, opTestPass, "info", record)
			if err != nil || ok != tt.want {
				t.Fatalf("inTurn = %v, recorded %v; want %v", err, ok, tt.want)
			}
			if ok && (got.Context["held_ms"] != tt.held.Milliseconds() || got.Context["row"] != "run-1") {
				t.Fatalf("record context = %v, want how long and which row", got.Context)
			}
		})
	}
}

func TestAPassIsNotAccountedAsHoldingTheDaemonsConnection(t *testing.T) {
	// Arrange
	s, log := fileStore(t)
	pass := passOver(t, s)
	at := time.Unix(1, 0)
	pass.now = func() time.Time { return at }

	// Act
	err := pass.read(context.Background(), opTestPass, nil, func(context.Context) error {
		at = at.Add(connHoldBudget)
		return nil
	})

	// Assert
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: opConnHold}); ok {
		t.Fatalf("record %v says the daemon waited behind a connection of the pass's own", rec)
	}
}

func TestAPassKeepsItsSettingsOnAReplacedConnection(t *testing.T) {
	// Arrange: the pool drops the pass's connection, as it does one whose
	// statement a cancelled context interrupted.
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "wsm.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	pass := passOver(t, db.(*store))
	conn, err := pass.db().Conn(context.Background())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Raw = %v, want the connection dropped", err)
	}

	// Act
	flushes, copies := syncLevel(t, pass), scalar[int](t, pass, `PRAGMA wal_autocheckpoint`)

	// Assert
	if flushes != 1 || copies != 0 {
		t.Fatalf("the new connection flushes at level %d and copies the log every %d pages, want 1 and 0 (never)", flushes, copies)
	}
}

func TestTheDaemonItselfRecordsAMoveFinished(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")

	// Act
	err := moveTo(context.Background(), s, moveRunRow)

	// Assert: the daemon's connections, whose commits are flushed, served the
	// look for a finished pass and the finish, and nothing of the pass.
	if err != nil || !movesFinished(t, s) {
		t.Fatalf("moveDurableRows = %v, finished %v", err, movesFinished(t, s))
	}
	uses := 0
	for _, hold := range append(s.conns.holds, s.readerConns.holds...) {
		if hold.op == opTestMove {
			uses++
		}
	}
	if uses != 2 {
		t.Fatalf("the daemon's connections served the pass %d times, want 2", uses)
	}
}

func TestAPassCopiesTheLogApartFromItsTransactions(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	pass := passOver(t, s)
	size := func() int64 {
		info, err := os.Stat(s.path)
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		return info.Size()
	}
	const filler = 8_000_000

	// Act: enough log for an ordinary commit to copy it.
	err := pass.write(context.Background(), opTestPass, nil, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE copied AS SELECT zeroblob(?) AS filler`, filler)
		return err
	})
	atCommit := size()
	copied := pass.copyLog(context.Background(), opTestPass, nil)

	// Assert
	if err != nil || copied != nil {
		t.Fatalf("write = %v, copyLog = %v", err, copied)
	}
	if after := size(); atCommit >= filler || after < filler {
		t.Fatalf("the database is %d bytes at the commit and %d after the copy, want the %d only after", atCommit, after, filler)
	}
}

func TestAPassCopiesTheLogOnceMuchHasGathered(t *testing.T) {
	tests := []struct {
		name string
		size int
		want int
	}{
		{name: "little written", size: 0, want: 0},
		{name: "enough in two rows", size: copyLogAt / 2, want: 1},
		{name: "enough in each row", size: copyLogAt, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			ws := testWorkspace(t, s)
			storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
			storedInline(t, s, ws.ID, "run-2", "2.b", "FAIL b")
			pass := passOver(t, s)

			// Act
			moved, _, err := pass.moveEachDurableRow(context.Background(), opTestPass, nil, []durableRowKey{{workspace: string(ws.ID), row: "run-1"}, {workspace: string(ws.ID), row: "run-2"}},
				func(key durableRowKey, raw []byte) (rowMove, error) {
					move, err := moveRunRow(key, raw)
					move.size = tt.size
					return move, err
				})

			// Assert
			if err != nil || moved != 2 {
				t.Fatalf("moved %d rows, %v; want both", moved, err)
			}
			if got := len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: opTestPass, Message: "copied the write-ahead log into the database"})); got != tt.want {
				t.Fatalf("the log was copied %d times, want %d", got, tt.want)
			}
		})
	}
}

func TestAPassWhoseLogCannotBeCopiedIsRecorded(t *testing.T) {
	// Arrange
	s, log := fileStore(t)
	pass := passOver(t, s)
	if err := pass.db().Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Act
	err := pass.copyLog(context.Background(), opTestPass, nil)

	// Assert
	if err == nil {
		t.Fatal("copyLog = nil, want the failure")
	}
	if _, ok := recordFor(log, opTestPass, "error", "refused the read"); !ok {
		t.Fatalf("records = %v, want the failure at ERROR", log.Records())
	}
}

func TestAPassEndsAtALogItCannotCopy(t *testing.T) {
	// Arrange: the daemon ends between the row's commit and the copy.
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	pass := passOver(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	written := false
	pass.now = func() time.Time {
		if written {
			cancel()
		}
		return time.Now()
	}

	// Act
	moved, _, err := pass.moveEachDurableRow(ctx, opTestPass, nil, []durableRowKey{{workspace: string(ws.ID), row: "run-1"}},
		func(key durableRowKey, raw []byte) (rowMove, error) {
			move, err := moveRunRow(key, raw)
			move.size = copyLogAt
			beside := move.beside
			move.beside = func(ctx context.Context, tx *sql.Tx) error {
				written = true
				return beside(ctx, tx)
			}
			return move, err
		})

	// Assert
	if moved != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("moved %d rows, %v; want the one and the cut", moved, err)
	}
	requireSplit(t, s, ws.ID, "run-1", "FAIL a")
}

func TestAPassOverAnInMemoryDatabaseRunsOnItsOwnHandle(t *testing.T) {
	// Arrange
	db, err := OpenInMemory(context.Background())
	if err != nil {
		t.Fatalf("OpenInMemory: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	s := db.(*store)

	// Act
	pass, closePass, err := s.passStore(context.Background(), opTestPass, nil)
	if err != nil {
		t.Fatalf("passStore: %v", err)
	}
	closePass()

	// Assert: closing the pass leaves the handle open, and there is no log.
	if err := pass.copyLog(context.Background(), opTestPass, nil); err != nil {
		t.Fatalf("copyLog: %v", err)
	}
	if pass != s || syncLevel(t, s) < 0 {
		t.Fatal("the pass has another handle than the database's only one")
	}
}

func TestAPassWithNoConnectionSaysWhy(t *testing.T) {
	tests := []struct {
		name          string
		end           func(s *store, cancel context.CancelFunc)
		level, record string
	}{
		{name: "the file cannot be opened", end: func(s *store, _ context.CancelFunc) { s.path = filepath.Join(s.path, "gone", "wsm.db") },
			level: "error", record: "could not open a background pass's own connection to the state database; the pass does not run"},
		{name: "the daemon ended first", end: func(_ *store, cancel context.CancelFunc) { cancel() },
			level: "info", record: "the daemon ended before a background pass had its connection to the state database"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tt.end(s, cancel)

			// Act
			_, _, err := s.passStore(ctx, opTestPass, nil)

			// Assert
			if err == nil {
				t.Fatal("passStore = nil, want an error")
			}
			if _, ok := recordFor(log, opTestPass, tt.level, tt.record); !ok {
				t.Fatalf("records = %v, want %q at %s", log.Records(), tt.record, tt.level)
			}
		})
	}
}

func TestAMoveWithNoConnectionLeavesEveryRowAndIsNotFinished(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	storedInline(t, s, ws.ID, "run-1", "2.a", "FAIL a")
	s.path = filepath.Join(s.path, "gone", "wsm.db")

	// Act
	err := moveTo(context.Background(), s, moveRunRow)

	// Assert
	if err == nil || movesFinished(t, s) {
		t.Fatalf("moveDurableRows = %v, finished %v; want an error and no finish", err, movesFinished(t, s))
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM merge_tests_run_outputs`); n != 0 {
		t.Fatalf("%d outputs are stored apart, want none", n)
	}
}

// refusingCloser is a connection that does not close.
type refusingCloser struct{ err error }

func (c refusingCloser) Close() error { return c.err }

func TestAPassConnectionThatDoesNotCloseIsRecorded(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	s := &store{log: log}

	// Act
	s.closePassStore(refusingCloser{errors.New("still in use")}, opTestPass, nil)

	// Assert
	record, ok := recordFor(log, opTestPass, "error", "could not close a background pass's connection to the state database")
	if !ok || record.Context["error"] != "still in use" {
		t.Fatalf("records = %v, want the failed close at ERROR with its cause", log.Records())
	}
}
