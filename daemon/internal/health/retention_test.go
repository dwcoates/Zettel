package health

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/clock/clocktest"
	"zettel/daemon/internal/dlog"
)

// pruneCall is one prune a retentionStore was asked for.
type pruneCall struct {
	kinds  []string
	before time.Time
}

// retentionStore is a RetentionStore that answers what it is told and hands
// each call to the test.
type retentionStore struct {
	promoted chan struct{}
	calls    chan pruneCall
	dropped  int64
	err      error
}

func (s *retentionStore) Promoted() <-chan struct{} { return s.promoted }

func (s *retentionStore) PruneResolvedFaults(_ context.Context, kinds []string, before time.Time) (int64, error) {
	s.calls <- pruneCall{kinds: kinds, before: before}
	return s.dropped, s.err
}

// runRetention runs RetainFaults over STORE until the test ends it, answering
// its clock, its log, and the function that ends it and answers what it
// returned.
func runRetention(t *testing.T, store *retentionStore) (*clocktest.Scripted, *dlog.TestLogger, func() error) {
	t.Helper()
	c, log := clocktest.New(fixedNow), dlog.NewTestLogger()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RetainFaults(ctx, store, c, log) }()
	stop := func() error {
		cancel()
		return <-done
	}
	return c, log, stop
}

// writingStore is a retentionStore whose handle writes.
func writingStore() *retentionStore {
	s := &retentionStore{promoted: make(chan struct{}), calls: make(chan pruneCall, 1)}
	close(s.promoted)
	return s
}

func TestMomentaryKindsAreTheOnesTheTableDeclares(t *testing.T) {
	// Arrange
	want := slices.Sorted(slices.Values(wantMomentary))

	// Act
	got := MomentaryKinds()

	// Assert
	if !slices.Equal(got, want) {
		t.Fatalf("MomentaryKinds() = %v, want %v", got, want)
	}
}

func TestRetainFaultsDropsTheMomentaryKindsPastTheirRetentionOnItsSchedule(t *testing.T) {
	// Arrange
	store := writingStore()
	c, _, stop := runRetention(t, store)

	// Act: the first pass, then the one after it.
	first := <-c.Asked
	c.Fire <- fixedNow
	call := <-store.calls
	next := <-c.Asked

	// Assert
	if first != retentionStartDelay || next != retentionEvery {
		t.Fatalf("waits = %v then %v, want %v then %v", first, next, retentionStartDelay, retentionEvery)
	}
	if !slices.Equal(call.kinds, MomentaryKinds()) || !call.before.Equal(fixedNow.Add(-MomentaryRetention)) {
		t.Fatalf("prune = %+v, want the momentary kinds resolved before %v", call, fixedNow.Add(-MomentaryRetention))
	}
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("RetainFaults = %v, want its context's end", err)
	}
}

func TestRetainFaultsStartsItsScheduleOnlyOnceTheHandleWrites(t *testing.T) {
	// Arrange
	store := &retentionStore{promoted: make(chan struct{}), calls: make(chan pruneCall, 1)}

	// Act: a daemon that ends while its handle is still read-only.
	c, _, stop := runRetention(t, store)
	err := stop()

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RetainFaults = %v, want its context's end", err)
	}
	select {
	case wait := <-c.Asked:
		t.Fatalf("the schedule asked for %v on a read-only handle, want nothing before the promotion", wait)
	default:
	}
}

func TestRetainFaultsRecordsHowAPassEnded(t *testing.T) {
	tests := []struct {
		name      string
		dropped   int64
		err       error
		wantLevel string
	}{
		{name: "some dropped", dropped: 7, wantLevel: "info"},
		{name: "none past its retention", wantLevel: "debug"},
		{name: "a prune that failed", dropped: 3, err: errors.New("disk I/O error"), wantLevel: "info"},
		{name: "a prune the daemon's end cut", err: fmt.Errorf("prune: %w", context.Canceled), wantLevel: "info"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := writingStore()
			store.dropped, store.err = tt.dropped, tt.err
			c, log, stop := runRetention(t, store)

			// Act: the second wait is asked for only once the pass is recorded,
			// so a pass that failed is also seen to leave the schedule running.
			<-c.Asked
			c.Fire <- fixedNow
			<-store.calls
			<-c.Asked
			_ = stop()

			// Assert
			records := log.Records()
			if len(records) != 1 || records[0].Operation != opRetainFaults || records[0].Level != tt.wantLevel {
				t.Fatalf("records = %+v, want one at %s", records, tt.wantLevel)
			}
			if records[0].Context["dropped"] != tt.dropped {
				t.Fatalf("dropped = %v, want %d", records[0].Context["dropped"], tt.dropped)
			}
			if tt.err != nil && records[0].Context["cause"] != tt.err.Error() {
				t.Fatalf("cause = %v, want %v", records[0].Context["cause"], tt.err)
			}
		})
	}
}
