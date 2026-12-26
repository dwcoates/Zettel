package wsm

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// observation is one call a fakeMeter took.
type observation struct {
	series string // "wait" or "hold"
	op     string
	use    OperationUse
	took   time.Duration
}

// fakeMeter keeps every observation in order.
type fakeMeter struct{ seen []observation }

func (m *fakeMeter) ObserveStateWait(op string, use OperationUse, waited time.Duration) {
	m.seen = append(m.seen, observation{"wait", op, use, waited})
}

func (m *fakeMeter) ObserveStateHold(op string, use OperationUse, held time.Duration) {
	m.seen = append(m.seen, observation{"hold", op, use, held})
}

// The uses an operation is observed under. The tests' store keeps one
// connection, so its reads run on the writer's.
var (
	onReader = OperationUse{Kind: OperationRead, Conn: ConnectionReader}
	onWriter = OperationUse{Kind: OperationRead, Conn: ConnectionWriter}
	aWrite   = OperationUse{Kind: OperationWrite, Conn: ConnectionWriter}
)

// meteredStore answers a store counted on a fresh fakeMeter, whose clock moves
// STEP at every reading.
func meteredStore(t *testing.T, step time.Duration) (*store, *fakeMeter) {
	t.Helper()
	s, _ := testStore(t)
	meter := &fakeMeter{}
	WithOperationMeter(meter)(s)
	now := instant
	s.now = func() time.Time { now = now.Add(step); return now }
	return s, meter
}

func TestEveryOperationIsMeteredByItsKind(t *testing.T) {
	const step = 3 * time.Millisecond
	failed := errors.New("the body failed")
	nothing := func(context.Context) error { return nil }
	tests := []struct {
		name string
		act  func(ctx context.Context, s *store) error
		want []observation
		err  error
	}{
		{
			name: "a read",
			act:  func(ctx context.Context, s *store) error { return s.read(ctx, "daemon.wsm.sample", nil, nothing) },
			want: []observation{{"wait", "daemon.wsm.sample", onWriter, step}, {"hold", "daemon.wsm.sample", onWriter, step}},
		},
		{
			name: "a write",
			act: func(ctx context.Context, s *store) error {
				return s.write(ctx, "daemon.wsm.sample", nil, func(context.Context, *sql.Tx) error { return nil })
			},
			// Its wait is for its turn and then for the connection, one reading each.
			want: []observation{{"wait", "daemon.wsm.sample", aWrite, 2 * step}, {"hold", "daemon.wsm.sample", aWrite, step}},
		},
		{
			name: "a read that fails still held its connection",
			act: func(ctx context.Context, s *store) error {
				return s.read(ctx, "daemon.wsm.sample", nil, func(context.Context) error { return failed })
			},
			want: []observation{{"wait", "daemon.wsm.sample", onWriter, step}, {"hold", "daemon.wsm.sample", onWriter, step}},
			err:  failed,
		},
		{
			name: "a read nested in another is the outer one's time",
			act: func(ctx context.Context, s *store) error {
				return s.read(ctx, "daemon.wsm.outer", nil, func(ctx context.Context) error {
					return s.read(ctx, "daemon.wsm.inner", nil, nothing)
				})
			},
			want: []observation{{"wait", "daemon.wsm.outer", onWriter, step}, {"hold", "daemon.wsm.outer", onWriter, step}},
		},
		{
			name: "a wait its caller gave up on is a wait and no run",
			act: func(ctx context.Context, s *store) error {
				ctx, cancel := context.WithCancel(ctx)
				cancel()
				return s.read(ctx, "daemon.wsm.sample", nil, nothing)
			},
			want: []observation{{"wait", "daemon.wsm.sample", onWriter, step}},
			err:  context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, meter := meteredStore(t, step)

			// Act
			err := tt.act(context.Background(), s)

			// Assert
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			if !reflect.DeepEqual(meter.seen, tt.want) {
				t.Fatalf("observed %+v, want %+v", meter.seen, tt.want)
			}
		})
	}
}

// TestAnOperationWhoseViewsFailStillHeldItsConnection pins that a connection the
// Watcher's views could not be declared on is counted like any other: were it
// not, a broken Watcher file would read as an idle database.
func TestAnOperationWhoseViewsFailStillHeldItsConnection(t *testing.T) {
	// Arrange: the Watcher's path lies beneath a regular file, so whether its
	// file is there cannot be answered.
	const step = 3 * time.Millisecond
	s, meter := meteredStore(t, step)
	log := s.log.(*dlog.TestLogger)
	notADirectory := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADirectory, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s.watcherPath = filepath.Join(notADirectory, "watcher.db")
	ran := false

	// Act
	err := s.read(context.Background(), "daemon.wsm.sample", nil, func(context.Context) error { ran = true; return nil })

	// Assert
	if err == nil || ran {
		t.Fatalf("read = %v, body ran = %v, want the views' failure and no body", err, ran)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.wsm.sample", Message: "could not give the connection the Watcher's views"}); !ok {
		t.Fatalf("no ERROR record of the views' failure; records = %+v", log.Records())
	}
	want := []observation{{"wait", "daemon.wsm.sample", onWriter, step}, {"hold", "daemon.wsm.sample", onWriter, step}}
	if !reflect.DeepEqual(meter.seen, want) {
		t.Fatalf("observed %+v, want %+v", meter.seen, want)
	}
}

// TestAHandleWithoutAMeterCountsNothing pins the handles opened with no meter:
// their operations, and a wait their caller gave up on, run as they did.
func TestAHandleWithoutAMeterCountsNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	nothing := func(context.Context) error { return nil }

	// Act
	ran := s.read(context.Background(), "daemon.wsm.sample", dlog.Context{}, nothing)
	gaveUp := s.read(cancelled, "daemon.wsm.sample", dlog.Context{}, nothing)

	// Assert
	if ran != nil || !errors.Is(gaveUp, context.Canceled) {
		t.Fatalf("reads = (%v, %v), want (nil, context canceled)", ran, gaveUp)
	}
}
