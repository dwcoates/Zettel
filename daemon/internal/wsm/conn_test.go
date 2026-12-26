package wsm

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// TestANestedStoreCallRunsOnItsOperationsConnection pins the reuse: the pool
// holds one connection, so a store call made inside an operation that holds
// it could never get a second one. It runs on the outer one instead.
func TestANestedStoreCallRunsOnItsOperationsConnection(t *testing.T) {
	tests := []struct {
		name  string
		outer func(s *store, ctx context.Context, fn func(context.Context) error) error
	}{
		{name: "inside a read", outer: func(s *store, ctx context.Context, fn func(context.Context) error) error {
			return s.read(ctx, "test.outer", dlog.Context{}, fn)
		}},
		{name: "inside a write", outer: func(s *store, ctx context.Context, fn func(context.Context) error) error {
			return s.write(ctx, "test.outer", dlog.Context{}, func(ctx context.Context, _ *sql.Tx) error { return fn(ctx) })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var outerConn, innerConn connQuerier

			// Act
			err := tt.outer(s, ctx, func(ctx context.Context) error {
				outerConn = s.q(ctx)
				return s.read(ctx, "test.inner", dlog.Context{}, func(ctx context.Context) error {
					innerConn = s.q(ctx)
					var one int
					return s.q(ctx).QueryRowContext(ctx, `SELECT 1`).Scan(&one)
				})
			})

			// Assert
			if err != nil {
				t.Fatalf("nested store call = %v, want it to run on the outer connection", err)
			}
			if _, ok := outerConn.(*sql.Conn); !ok {
				t.Fatalf("outer sqlrows.Querier = %T, want the connection the operation holds", outerConn)
			}
			if innerConn != outerConn {
				t.Fatalf("inner sqlrows.Querier = %p, want the outer operation's %p", innerConn, outerConn)
			}
		})
	}
}

// TestOutsideAnOperationTheQuerierIsThePool pins the other side of q: a
// statement run outside any read or write goes to the pool.
func TestOutsideAnOperationTheQuerierIsThePool(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	got := s.q(context.Background())

	// Assert
	if got != connQuerier(s.db()) {
		t.Fatalf("q() = %T, want the pool", got)
	}
}

// calledFrom answers the stack of a store call made by FN, a function outside
// this package, so a test can arrange a caller by a real name.
func calledFrom(fn any) callStack {
	c := callStack{n: 1}
	// A return address lies past its call, so past the function's entry.
	c.pcs[0] = reflect.ValueOf(fn).Pointer() + 1
	return c
}

func TestConnUseRecordsAHoldPastItsBudget(t *testing.T) {
	tests := []struct {
		name     string
		held     time.Duration
		wantHold bool
	}{
		{name: "a hold under the budget records nothing", held: connHoldBudget - time.Millisecond},
		{name: "a hold at the budget is recorded", held: connHoldBudget, wantHold: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			u := connUse{role: ConnectionWriter}

			// Act
			u.note(log, OperationRead, "daemon.wsm.sample", calledFrom(strings.ToUpper), dlog.Context{dlog.KeyWorkspaceID: "w1"}, instant, instant.Add(10*time.Millisecond), instant.Add(10*time.Millisecond+tt.held))

			// Assert
			rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opConnHold})
			if found != tt.wantHold {
				t.Fatalf("hold record found = %v, want %v; records = %+v", found, tt.wantHold, log.Records())
			}
			if !found {
				return
			}
			want := dlog.Context{dlog.KeyWorkspaceID: "w1", "operation": "daemon.wsm.sample", "connection": "writer", "caller": "strings.ToUpper", "held_ms": tt.held.Milliseconds(), "waited_ms": int64(10), "budget_ms": connHoldBudget.Milliseconds(), "holds_past_budget_since_last": 0}
			if !reflect.DeepEqual(rec.Context, want) {
				t.Fatalf("hold record context = %+v, want %+v", rec.Context, want)
			}
		})
	}
}

// TestConnUseWritesOneHoldRecordPerInterval pins the bound on hold records: one
// per interval, and the next says how many holds past budget it stands for and
// which was the longest and how long ago.
func TestConnUseWritesOneHoldRecordPerInterval(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	u := connUse{role: ConnectionWriter}
	hold := func(op string, caller any, releasedAt, held time.Duration) {
		released := instant.Add(releasedAt)
		u.note(log, OperationWrite, op, calledFrom(caller), dlog.Context{}, released.Add(-held), released.Add(-held), released)
	}

	// Act: four holds past budget inside one interval, one past it, and a
	// last one with nothing left out before it.
	hold("daemon.wsm.first", strings.ToUpper, 0, connHoldBudget)
	hold("daemon.wsm.short", strings.ToUpper, connHoldEvery/4, connHoldBudget)
	hold("daemon.wsm.longest", strings.ToLower, connHoldEvery/3, 4*connHoldBudget)
	hold("daemon.wsm.middle", strings.ToUpper, connHoldEvery/2, 2*connHoldBudget)
	hold("daemon.wsm.next", strings.ToUpper, connHoldEvery, connHoldBudget)
	hold("daemon.wsm.last", strings.ToUpper, 2*connHoldEvery, connHoldBudget)

	// Assert
	records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: opConnHold})
	if len(records) != 3 {
		t.Fatalf("hold records = %d, want one per interval (3); records = %+v", len(records), records)
	}
	want := dlog.Context{
		"operation": "daemon.wsm.next", "connection": "writer", "caller": "strings.ToUpper", "held_ms": connHoldBudget.Milliseconds(), "waited_ms": int64(0),
		"budget_ms": connHoldBudget.Milliseconds(), "holds_past_budget_since_last": 3,
		"longest_since_last_operation": "daemon.wsm.longest", "longest_since_last_caller": "strings.ToLower",
		"longest_since_last_held_ms":         (4 * connHoldBudget).Milliseconds(),
		"longest_since_last_released_ms_ago": (connHoldEvery - connHoldEvery/3).Milliseconds(),
	}
	if !reflect.DeepEqual(records[1].Context, want) {
		t.Fatalf("second hold record = %+v, want %+v", records[1].Context, want)
	}
	if _, named := records[2].Context["longest_since_last_operation"]; named || records[2].Context["holds_past_budget_since_last"] != 0 {
		t.Fatalf("last hold record = %+v, want it to stand for itself alone", records[2].Context)
	}
}

// TestConnUseNamesWhatHeldTheConnectionDuringALongWait pins the pressure
// record: the holds released while the waiter waited, heaviest first, and
// none from before it asked.
func TestConnUseNamesWhatHeldTheConnectionDuringALongWait(t *testing.T) {
	// Arrange: one hold before the wait, three during it.
	log := dlog.NewTestLogger()
	u := connUse{role: ConnectionWriter}
	hold := func(op string, caller any, releasedAt, held time.Duration) {
		released := instant.Add(releasedAt)
		u.note(log, OperationRead, op, calledFrom(caller), dlog.Context{}, released.Add(-held), released.Add(-held), released)
	}
	hold("daemon.wsm.before", strings.TrimSpace, 0, 50*time.Millisecond)
	hold("daemon.wsm.light", strings.ToTitle, 200*time.Millisecond, 10*time.Millisecond)
	hold("daemon.wsm.heavy", strings.ToUpper, 600*time.Millisecond, 150*time.Millisecond)
	hold("daemon.wsm.heavy", strings.ToLower, 900*time.Millisecond, 250*time.Millisecond)

	// Act: a waiter that asked after the first hold and waited the budget.
	asked := instant.Add(100 * time.Millisecond)
	taken := asked.Add(connWaitBudget)
	u.note(log, OperationRead, "daemon.wsm.waiter", calledFrom(strings.Fields), dlog.Context{dlog.KeyWorkspaceID: "w1"}, asked, taken, taken.Add(time.Millisecond))

	// Assert
	rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opConnPressure})
	if !found {
		t.Fatalf("no pressure record; records = %+v", log.Records())
	}
	want := dlog.Context{
		dlog.KeyWorkspaceID: "w1", "operation": "daemon.wsm.waiter", "connection": "writer", "caller": "strings.Fields", "waited_ms": connWaitBudget.Milliseconds(),
		"budget_ms": connWaitBudget.Milliseconds(), "holds_meanwhile": 3, "held_meanwhile_ms": int64(410),
		"holders":                      []string{"daemon.wsm.heavy 2×400ms", "daemon.wsm.light 1×10ms"},
		"callers":                      []string{"daemon.wsm.heavy<-strings.ToLower 1×250ms", "daemon.wsm.heavy<-strings.ToUpper 1×150ms", "daemon.wsm.light<-strings.ToTitle 1×10ms"},
		"waits_past_budget_since_last": 0,
	}
	if !reflect.DeepEqual(rec.Context, want) {
		t.Fatalf("pressure record context = %+v, want %+v", rec.Context, want)
	}
}

// TestConnUseWritesOnePressureRecordPerInterval pins the bound: a starved
// connection has every waiter past its budget at once, so one record per
// interval stands for them, and the next says how many it absorbed.
func TestConnUseWritesOnePressureRecordPerInterval(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	u := connUse{role: ConnectionWriter}
	wait := func(at time.Duration) {
		taken := instant.Add(at)
		u.note(log, OperationRead, "daemon.wsm.waiter", calledFrom(strings.Fields), dlog.Context{}, taken.Add(-connWaitBudget), taken, taken)
	}

	// Act: three waits inside one interval, then one past it.
	wait(0)
	wait(connPressureEvery / 4)
	wait(connPressureEvery / 2)
	wait(connPressureEvery)

	// Assert
	records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: opConnPressure})
	if len(records) != 2 {
		t.Fatalf("pressure records = %d, want one per interval (2); records = %+v", len(records), records)
	}
	if got := records[1].Context["waits_past_budget_since_last"]; got != 2 {
		t.Fatalf("absorbed waits = %v, want 2", got)
	}
}

func TestConnUseNamesAtMostTheHeaviestHolders(t *testing.T) {
	// Arrange: more distinct holders than a record names.
	var holds []connHold
	var want time.Duration
	for i := range connHoldersNamed + 2 {
		held := time.Duration(i+1) * time.Millisecond
		holds, want = append(holds, connHold{op: "daemon.wsm.op" + strings.Repeat("x", i), held: held}), want+held
	}

	// Act
	holders, total := heaviestHolders(holds)

	// Assert
	if total != want {
		t.Fatalf("held in all = %v, want every hold's (%v)", total, want)
	}
	if len(holders) != connHoldersNamed {
		t.Fatalf("holders named = %d, want the heaviest %d", len(holders), connHoldersNamed)
	}
	if !strings.HasPrefix(holders[0], "daemon.wsm.op"+strings.Repeat("x", connHoldersNamed+1)+" ") {
		t.Fatalf("heaviest holder = %q, want the longest hold first", holders[0])
	}
}

func TestConnUseNamesAtMostTheHeaviestCallers(t *testing.T) {
	// Arrange: one operation made by more distinct callers than a record names.
	callersOfIt := []any{
		strings.ToUpper, strings.ToLower, strings.ToTitle, strings.TrimSpace, strings.Fields,
		strings.Repeat, strings.Split, strings.Join, strings.Count, strings.EqualFold,
	}
	if len(callersOfIt) <= connCallersNamed {
		t.Fatalf("callers arranged = %d, want more than the %d a record names", len(callersOfIt), connCallersNamed)
	}
	var holds []connHold
	for i, fn := range callersOfIt {
		holds = append(holds, connHold{op: "daemon.wsm.workspace", caller: calledFrom(fn), held: time.Duration(i+1) * time.Millisecond})
	}

	// Act
	callers := heaviestCallers(holds)

	// Assert
	if len(callers) != connCallersNamed {
		t.Fatalf("callers named = %d, want the heaviest %d", len(callers), connCallersNamed)
	}
	if want := "daemon.wsm.workspace<-strings.EqualFold 1×10ms"; callers[0] != want {
		t.Fatalf("heaviest caller = %q, want %q", callers[0], want)
	}
}

// TestHoldsOfOneCallerByTwoStacksAreOneCaller pins that callers are tallied by
// name: two call sites in one function are two stacks and one caller.
func TestHoldsOfOneCallerByTwoStacksAreOneCaller(t *testing.T) {
	// Arrange
	one, two := calledFrom(strings.ToUpper), calledFrom(strings.ToUpper)
	two.pcs[0]++
	holds := []connHold{
		{op: "daemon.wsm.workspace", caller: one, held: time.Millisecond},
		{op: "daemon.wsm.workspace", caller: two, held: 2 * time.Millisecond},
	}

	// Act
	callers := heaviestCallers(holds)

	// Assert
	if want := []string{"daemon.wsm.workspace<-strings.ToUpper 2×3ms"}; !reflect.DeepEqual(callers, want) {
		t.Fatalf("callers = %v, want %v", callers, want)
	}
}

// TestTheRecentHoldsAreARingOfTheNewest pins the bound on what is kept: past
// connHoldsKept the oldest hold is replaced.
func TestTheRecentHoldsAreARingOfTheNewest(t *testing.T) {
	// Arrange
	u := connUse{role: ConnectionWriter}

	// Act: two more holds than are kept.
	for i := range connHoldsKept + 2 {
		released := instant.Add(time.Duration(i) * time.Millisecond)
		u.keep(connHold{op: "daemon.wsm.sample", released: released}, released, released)
	}

	// Assert
	if len(u.holds) != connHoldsKept {
		t.Fatalf("holds kept = %d, want %d", len(u.holds), connHoldsKept)
	}
	if got := u.releasedBetween(instant, instant.Add(time.Millisecond)); len(got) != 0 {
		t.Fatalf("the two oldest holds are still kept: %+v", got)
	}
	if got := u.releasedBetween(instant.Add(2*time.Millisecond), instant.Add(time.Hour)); len(got) != connHoldsKept {
		t.Fatalf("newest holds kept = %d, want every one of %d", len(got), connHoldsKept)
	}
}

// TestUsesOnSeveralConnectionsAreAccountedTogether pins that operations on
// different connections may be accounted at once and lose nothing.
func TestUsesOnSeveralConnectionsAreAccountedTogether(t *testing.T) {
	// Arrange
	const goroutines, uses = 8, 50
	log := dlog.NewTestLogger()
	u := connUse{role: ConnectionWriter}
	var done sync.WaitGroup
	start := make(chan struct{})

	// Act: every use past both budgets, all inside one interval.
	for range goroutines {
		done.Add(1)
		go func() {
			defer done.Done()
			<-start
			for range uses {
				u.note(log, OperationRead, "daemon.wsm.sample", calledFrom(strings.ToUpper), dlog.Context{}, instant, instant.Add(connWaitBudget), instant.Add(connWaitBudget+connHoldBudget))
			}
		}()
	}
	close(start)
	done.Wait()

	// Assert
	if len(u.holds) != goroutines*uses {
		t.Fatalf("holds kept = %d, want every one of %d", len(u.holds), goroutines*uses)
	}
	for _, op := range []string{opConnHold, opConnPressure} {
		if got := len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: op})); got != 1 {
			t.Fatalf("%s records = %d, want the interval's one", op, got)
		}
	}
}

// TestAStackNothingIsKnownOfIsAnUnknownCaller covers a stack with no frame past
// the store.
func TestAStackNothingIsKnownOfIsAnUnknownCaller(t *testing.T) {
	// Act
	got := callStack{}.outsideStore()

	// Assert
	if got != "unknown" {
		t.Fatalf("caller = %q, want unknown", got)
	}
}

// TestACallStackNamesTheCallersBeyondTheInsideFrames pins callStack.past: the
// leading frames the predicate calls inside are passed over, and the next
// callerFramesNamed are named innermost first.
func TestACallStackNamesTheCallersBeyondTheInsideFrames(t *testing.T) {
	// Arrange: the store side is one helper deep; the caller side is another.
	// Act
	got := framesCallerSide()

	// Assert
	want := "wsm.framesCallerSide<-wsm.TestACallStackNamesTheCallersBeyondTheInsideFrames<-testing.tRunner"
	if !strings.HasPrefix(got, want) || strings.Count(got, "<-") != callerFramesNamed-1 {
		t.Fatalf("past = %q, want %d frames starting %q", got, callerFramesNamed, want)
	}
}

// framesCallerSide stands for a caller of the store.
func framesCallerSide() string { return framesStoreSide() }

// framesStoreSide stands for a store frame between the caller and the walk.
func framesStoreSide() string {
	return captureStack().past(func(function string) bool { return strings.HasSuffix(function, ".framesStoreSide") })
}

// TestAStoreReadIsAttributedPastEveryStoreFrame pins callStack.outsideStore
// through a real read: every frame of the read's own path is inside the
// store, so in this package's tests the walk passes all of them and the
// caller is named from beyond the package (the test runner).
func TestAStoreReadIsAttributedPastEveryStoreFrame(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.now = func() time.Time { return instant }

	// Act
	err := s.read(ctx, "daemon.wsm.sample", dlog.Context{}, func(ctx context.Context) error {
		s.now = func() time.Time { return instant.Add(connHoldBudget) }
		return nil
	})

	// Assert
	if err != nil {
		t.Fatalf("read = %v", err)
	}
	rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opConnHold})
	if !found {
		t.Fatalf("no hold record; records = %+v", log.Records())
	}
	if caller, _ := rec.Context["caller"].(string); !strings.HasPrefix(caller, "testing.tRunner") {
		t.Fatalf("hold caller = %q, want the first frame past the wsm package (testing.tRunner)", caller)
	}
}

// TestAWaitCutShortBeginsNoTransaction pins the write's arm for a connection
// it never got: the caller's context ending while it waited is recorded as
// the transaction that never began, at INFO, and nothing is written.
func TestAWaitCutShortBeginsNoTransaction(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false

	// Act
	err := s.write(ctx, "daemon.wsm.sample", dlog.Context{dlog.KeyWorkspaceID: "w1"}, func(context.Context, *sql.Tx) error {
		ran = true
		return nil
	})

	// Assert
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "wsm: begin transaction") {
		t.Fatalf("write err = %v, want the transaction that never began", err)
	}
	if ran {
		t.Fatalf("the write's body ran without the connection")
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.wsm.sample", Message: writeCancelledMessage}); !ok {
		t.Fatalf("no INFO cancellation record; records = %+v", log.Records())
	}
}

// TestAConnectionThatCannotBeReturnedIsAnError covers the release's failure:
// a connection the pool will not take back is recorded at ERROR with the
// operation's fields, and the operation answers it.
func TestAConnectionThatCannotBeReturnedIsAnError(t *testing.T) {
	// Arrange: the body returns the connection itself, so the release finds
	// it already gone.
	s, log := testStore(t)

	// Act
	err := s.read(context.Background(), "daemon.wsm.sample", dlog.Context{dlog.KeyWorkspaceID: "w1"}, func(ctx context.Context) error {
		return ctx.Value(connKey{}).(*sql.Conn).Close()
	})

	// Assert
	if !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("read err = %v, want the failed release", err)
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.wsm.sample", Message: "could not return the state database's connection to its pool"})
	if !ok {
		t.Fatalf("no ERROR release record; records = %+v", log.Records())
	}
	if rec.Context[dlog.KeyWorkspaceID] != "w1" {
		t.Fatalf("release record context = %+v, want the operation's fields", rec.Context)
	}
}

// TestEveryOperationIsAccounted pins that reads and writes alike reach the
// accounting: each leaves its hold in the ring.
func TestEveryOperationIsAccounted(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	before := s.conns.next

	// Act
	if err := s.read(context.Background(), "daemon.wsm.sample_read", dlog.Context{}, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := s.write(context.Background(), "daemon.wsm.sample_write", dlog.Context{}, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Assert
	if got := s.conns.next - before; got != 2 {
		t.Fatalf("holds accounted = %d, want the read's and the write's", got)
	}
	ops := []string{s.conns.holds[before].op, s.conns.holds[before+1].op}
	if !reflect.DeepEqual(ops, []string{"daemon.wsm.sample_read", "daemon.wsm.sample_write"}) {
		t.Fatalf("holds = %v, want the read then the write", ops)
	}
}

const opTestRead = "daemon.wsm.sample_read"

// bounded answers a context for a store call that must wait for nothing: the
// calls below take milliseconds, and one that did wait would wait for good.
func bounded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// taskCount counts the tasks on ctx's operation.
func taskCount(ctx context.Context, s *store) (n int, err error) {
	return n, s.q(ctx).QueryRowContext(ctx, `SELECT count(*) FROM tasks`).Scan(&n)
}

// addTask writes one task in an operation of its own.
func addTask(t *testing.T, s *store) {
	t.Helper()
	if _, err := s.CreateTask(bounded(t), "a task"); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
}

// onEveryReader runs fn in one read on each of the reads' connections, all of
// them held at once.
func onEveryReader(t *testing.T, s *store, fn func(ctx context.Context) error) {
	t.Helper()
	var hold func(left int) error
	hold = func(left int) error {
		return s.read(bounded(t), opTestRead, nil, func(ctx context.Context) error {
			if err := fn(ctx); err != nil || left == 1 {
				return err
			}
			return hold(left - 1)
		})
	}
	if err := hold(readConns); err != nil {
		t.Fatalf("read on every connection: %v", err)
	}
	if got := s.current.Load().readers.Stats().OpenConnections; got != readConns {
		t.Fatalf("%d of the reads' connections were open at once, want all %d", got, readConns)
	}
}

// requireNoSnapshotHeld fails when any connection is still inside a transaction:
// the write-ahead log can then not start over.
func requireNoSnapshotHeld(t *testing.T, s *store) {
	t.Helper()
	var busy, logged, copied int
	if err := s.db().QueryRowContext(bounded(t), `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logged, &copied); err != nil {
		t.Fatalf("wal_checkpoint: %v", err)
	}
	if busy != 0 {
		t.Fatal("the write-ahead log could not start over: a connection is still inside a transaction")
	}
}

func TestAReadFinishesWhileAWriteIsUnderWay(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	addTask(t, s)
	read := 0

	// Act: the read is an operation of its own, asked for by nobody the write
	// knows, while the write holds its connection with a row uncommitted.
	err := s.write(bounded(t), "daemon.wsm.sample_write", nil, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM tasks`); err != nil {
			return err
		}
		return s.read(bounded(t), opTestRead, nil, func(ctx context.Context) (err error) {
			read, err = taskCount(ctx, s)
			return err
		})
	})

	// Assert
	if err != nil {
		t.Fatalf("the read beside the write = %v, want it served", err)
	}
	if read != 1 {
		t.Fatalf("the read counted %d tasks, want the committed 1", read)
	}
}

func TestAReadOfManyStatementsSeesOneState(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	addTask(t, s)
	var counts [3]int

	// Act: another connection commits between the statements.
	err := s.read(bounded(t), opTestRead, nil, func(ctx context.Context) (err error) {
		for i := range counts {
			if counts[i], err = taskCount(ctx, s); err != nil {
				return err
			}
			addTask(t, s)
		}
		return nil
	})

	// Assert
	if err != nil || counts != [3]int{1, 1, 1} {
		t.Fatalf("the statements of one read counted %v tasks, %v; want 1 each", counts, err)
	}
	if got := scalar[int](t, s, `SELECT count(*) FROM tasks`); got != 4 {
		t.Fatalf("%d tasks committed, want 4", got)
	}
}

// TestAReadAfterAWriteSeesIt pins read-your-own-write on every one of the reads'
// connections, each having read an older state before.
func TestAReadAfterAWriteSeesIt(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	requireTasks := func(want int) {
		onEveryReader(t, s, func(ctx context.Context) error {
			if got, err := taskCount(ctx, s); err != nil || got != want {
				t.Errorf("a connection counted %d tasks, %v; want %d", got, err, want)
			}
			return nil
		})
	}
	requireTasks(0)

	// Act, Assert
	for written := 1; written <= 3; written++ {
		addTask(t, s)
		requireTasks(written)
	}
}

func TestAReadInsideAWriteSeesWhatItHasWritten(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	refused := errors.New("refused")
	read := 0

	// Act
	err := s.write(bounded(t), "daemon.wsm.sample_write", nil, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tasks (id, title, done, created_at) VALUES ('t', 'a task', 0, 1)`); err != nil {
			return err
		}
		if err := s.read(ctx, opTestRead, nil, func(ctx context.Context) (err error) {
			read, err = taskCount(ctx, s)
			return err
		}); err != nil {
			return err
		}
		return refused
	})

	// Assert
	if !errors.Is(err, refused) || read != 1 {
		t.Fatalf("the read counted %d tasks and the write ended %v; want the 1 not committed, and its refusal", read, err)
	}
}

func TestAReadsTransactionEndsWithIt(t *testing.T) {
	refused := errors.New("refused")
	const leftOpenMessage = "the read left results open, which were closed with it"
	tests := []struct {
		name string
		end  func(ctx context.Context, s *store, cancel context.CancelFunc) error
		want error
		// wantLeftOpen is how many results the record says the read left.
		wantLeftOpen int
	}{
		{name: "it returns", end: func(context.Context, *store, context.CancelFunc) error { return nil }},
		{name: "it fails", want: refused, end: func(context.Context, *store, context.CancelFunc) error { return refused }},
		{name: "it panics", want: refused, end: func(context.Context, *store, context.CancelFunc) error { panic(refused) }},
		{name: "its caller gives up", want: context.Canceled, end: func(ctx context.Context, _ *store, cancel context.CancelFunc) error {
			cancel()
			return ctx.Err()
		}},
		{name: "it leaves results open", wantLeftOpen: 2, end: func(ctx context.Context, s *store, _ context.CancelFunc) error {
			for range 2 {
				rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM tasks`)
				if err != nil {
					return err
				}
				if !rows.Next() {
					return errors.New("no task to leave open")
				}
			}
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			addTask(t, s)
			ctx, cancel := context.WithCancel(bounded(t))
			defer cancel()

			// Act: the read holds an old state as it ends.
			err := func() (err error) {
				defer func() {
					if caught := recover(); caught != nil {
						err = caught.(error)
					}
				}()
				return s.read(ctx, opTestRead, nil, func(ctx context.Context) error {
					if _, err := taskCount(ctx, s); err != nil {
						return err
					}
					addTask(t, s)
					return tt.end(ctx, s, cancel)
				})
			}()

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("read = %v, want %v", err, tt.want)
			}
			if held := s.current.Load().readers.Stats().InUse; held != 0 {
				t.Fatalf("%d of the reads' connections are still held", held)
			}
			requireNoSnapshotHeld(t, s)
			rec, recorded := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opTestRead, Message: leftOpenMessage})
			if recorded != (tt.wantLeftOpen > 0) || recorded && rec.Context["results"] != tt.wantLeftOpen {
				t.Fatalf("record of the results left open = %v, %+v; want %d", recorded, rec.Context, tt.wantLeftOpen)
			}
			after := 0
			if err := s.read(bounded(t), opTestRead, nil, func(ctx context.Context) (err error) { after, err = taskCount(ctx, s); return err }); err != nil || after != 2 {
				t.Fatalf("the next read counted %d tasks, %v; want 2", after, err)
			}
		})
	}
}

// TestAConnectionWhoseReadTransactionGoesWrongIsClosed pins that such a
// connection is never kept: the next read has another.
func TestAConnectionWhoseReadTransactionGoesWrongIsClosed(t *testing.T) {
	statement := func(query string) func(ctx context.Context, s *store) error {
		return func(ctx context.Context, s *store) error {
			_, err := s.q(ctx).ExecContext(ctx, query)
			return err
		}
	}
	nothing := func(context.Context, *store) error { return nil }
	tests := []struct {
		name string
		// before leaves the connection as the read finds it, and during is the
		// read's body.
		before, during func(ctx context.Context, s *store) error
		wantErr        string
		wantRecord     string
	}{
		{name: "it would not begin", before: statement(`BEGIN`), during: func(context.Context, *store) error { return errors.New("the read ran") },
			wantErr: "wsm: begin the read's transaction", wantRecord: "refused the read"},
		{name: "it would not end", before: nothing, during: statement(`ROLLBACK`),
			wantRecord: "could not end the read's transaction, so its connection is closed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			readers := s.current.Load().readers
			if _, err := s.withConn(bounded(t), s.reader(s.current.Load()), OperationRead, opTestRead, nil, func(ctx context.Context) error { return tt.before(ctx, s) }); err != nil {
				t.Fatalf("arrange the connection: %v", err)
			}

			// Act
			err := s.read(bounded(t), opTestRead, nil, func(ctx context.Context) error { return tt.during(ctx, s) })

			// Assert
			if (err != nil) != (tt.wantErr != "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("read = %v, want %q", err, tt.wantErr)
			}
			if !hasRecord(log, "error", opTestRead, tt.wantRecord) {
				t.Fatalf("records = %+v, want ERROR %q", log.Records(), tt.wantRecord)
			}
			if open := readers.Stats().OpenConnections; open != 0 {
				t.Fatalf("%d of the reads' connections are open, want the one closed", open)
			}
			if err := s.read(bounded(t), opTestRead, nil, func(ctx context.Context) error { _, err := taskCount(ctx, s); return err }); err != nil {
				t.Fatalf("the next read = %v, want it served on another", err)
			}
		})
	}
}

func TestAWriteThatPanicsLeavesNothingAndGivesItsConnectionBack(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)

	// Act
	func() {
		defer func() { recover() }()
		s.write(bounded(t), "daemon.wsm.sample_write", nil, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO tasks (id, title, done, created_at) VALUES ('t', 'a task', 0, 1)`); err != nil {
				t.Errorf("insert: %v", err)
			}
			panic("the write's body")
		})
	}()

	// Assert
	addTask(t, s)
	if got := scalar[int](t, s, `SELECT count(*) FROM tasks`); got != 1 {
		t.Fatalf("%d tasks, want the next write's alone", got)
	}
}

func TestEachOperationIsAccountedOnTheConnectionItTakes(t *testing.T) {
	run := func(context.Context) error { return nil }
	tests := []struct {
		name                   string
		operate                func(s *store) error
		wantReader, wantWriter int
	}{
		{name: "a read", wantReader: 1, operate: func(s *store) error { return s.read(context.Background(), opTestRead, nil, run) }},
		{name: "a read of the writer's connection", wantWriter: 1, operate: func(s *store) error { return s.readOnWriter(context.Background(), opTestRead, nil, run) }},
		{name: "a write", wantWriter: 1, operate: func(s *store) error {
			return s.write(context.Background(), opTestRead, nil, func(context.Context, *sql.Tx) error { return nil })
		}},
		{name: "a read inside a write", wantWriter: 1, operate: func(s *store) error {
			return s.write(context.Background(), opTestRead, nil, func(ctx context.Context, _ *sql.Tx) error { return s.read(ctx, opTestRead, nil, run) })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			readerBefore, writerBefore := s.readerConns.next, s.conns.next

			// Act
			err := tt.operate(s)

			// Assert
			reader, writer := s.readerConns.next-readerBefore, s.conns.next-writerBefore
			if err != nil || reader != tt.wantReader || writer != tt.wantWriter {
				t.Fatalf("%d holds of the reads' connections and %d of the writer's, %v; want %d and %d", reader, writer, err, tt.wantReader, tt.wantWriter)
			}
		})
	}
}

func TestAHoldPastItsBudgetSaysWhatWaitedOnItsConnection(t *testing.T) {
	tests := []struct {
		role ConnectionRole
		want string
	}{
		{role: ConnectionReader, want: "a read held one of the state database's read connections past its budget; the write-ahead log could not start over meanwhile"},
		{role: ConnectionWriter, want: "an operation held the state database's writing connection past its budget; every write waited behind it"},
	}
	for _, tt := range tests {
		t.Run(string(tt.role), func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			u := connUse{role: tt.role}

			// Act
			u.note(log, OperationRead, opTestRead, calledFrom(strings.ToUpper), nil, instant, instant.Add(connWaitBudget), instant.Add(connWaitBudget+connHoldBudget))

			// Assert
			hold, held := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opConnHold, Message: tt.want})
			pressure, pressed := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opConnPressure})
			if !held || hold.Context["connection"] != string(tt.role) {
				t.Fatalf("hold record = %+v, want %q", hold, tt.want)
			}
			if !pressed || pressure.Context["connection"] != string(tt.role) || !strings.Contains(pressure.Message, "one of the state database's "+string(tt.role)+" connections") {
				t.Fatalf("pressure record = %+v, want the %s connections named", pressure, tt.role)
			}
		})
	}
}

func TestAReadOfTheWritersConnectionRunsInAWriteAndNeverInARead(t *testing.T) {
	const message = "refused a read of the writer's connection inside another read"
	tests := []struct {
		name    string
		outer   func(s *store, inner func(context.Context) error) error
		wantRan bool
	}{
		{name: "in a write", wantRan: true, outer: func(s *store, inner func(context.Context) error) error {
			return s.write(bounded(t), opTestRead, nil, func(ctx context.Context, _ *sql.Tx) error { return inner(ctx) })
		}},
		{name: "in a read", outer: func(s *store, inner func(context.Context) error) error {
			return s.read(bounded(t), opTestRead, nil, inner)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			ran := false

			// Act
			err := tt.outer(s, func(ctx context.Context) error {
				return s.readOnWriter(ctx, opTestRead, nil, func(context.Context) error { ran = true; return nil })
			})

			// Assert
			if ran != tt.wantRan || (err == nil) != tt.wantRan {
				t.Fatalf("ran %v, %v; want it to run: %v", ran, err, tt.wantRan)
			}
			if hasRecord(log, "error", opTestRead, message) == tt.wantRan {
				t.Fatalf("records = %+v, want the refusal recorded: %v", log.Records(), !tt.wantRan)
			}
		})
	}
}
