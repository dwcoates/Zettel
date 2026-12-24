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
			var u connUse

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
			want := dlog.Context{dlog.KeyWorkspaceID: "w1", "operation": "daemon.wsm.sample", "caller": "strings.ToUpper", "held_ms": tt.held.Milliseconds(), "waited_ms": int64(10), "budget_ms": connHoldBudget.Milliseconds(), "holds_past_budget_since_last": 0}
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
	var u connUse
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
		"operation": "daemon.wsm.next", "caller": "strings.ToUpper", "held_ms": connHoldBudget.Milliseconds(), "waited_ms": int64(0),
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
	var u connUse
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
		dlog.KeyWorkspaceID: "w1", "operation": "daemon.wsm.waiter", "caller": "strings.Fields", "waited_ms": connWaitBudget.Milliseconds(),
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
	var u connUse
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
	var u connUse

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
	var u connUse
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
