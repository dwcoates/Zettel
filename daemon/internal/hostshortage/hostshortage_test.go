package hostshortage

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/clock/clocktest"
	"zettel/daemon/internal/dlog"
)

func TestIs(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "the host out of descriptors", err: &os.PathError{Op: "open", Path: "/f", Err: syscall.ENFILE}, want: true},
		{name: "the process out of descriptors", err: &net.OpError{Op: "dial", Err: os.NewSyscallError("socket", syscall.EMFILE)}, want: true},
		{name: "no buffer space", err: fmt.Errorf("read: %w", syscall.ENOBUFS), want: true},
		{name: "no kernel memory", err: fmt.Errorf("kqueue: %w", syscall.ENOMEM), want: true},
		{name: "a missing file", err: syscall.ENOENT},
		{name: "a refused permission", err: syscall.EACCES},
		{name: "an error that only reads like one", err: errors.New("too many open files in system")},
		{name: "no error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Is(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("Is(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestBackoffDoublesFromTheFloorToTheCeiling(t *testing.T) {
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{failures: 1, want: BackoffFloor},
		{failures: 2, want: 2 * BackoffFloor},
		{failures: 9, want: BackoffCeiling},
		{failures: 1000, want: BackoffCeiling},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("after %d", tt.failures), func(t *testing.T) {
			// Act
			got := Backoff(tt.failures)

			// Assert
			if got != tt.want {
				t.Fatalf("Backoff(%d) = %v, want %v", tt.failures, got, tt.want)
			}
		})
	}
}

func TestWaitRecordsEachRefusalAtErrorAndWaitsItsBackoff(t *testing.T) {
	// Arrange
	clk, log := clocktest.New(time.Now()), dlog.NewTestLogger()
	r := NewRetry(clk, log, "daemon.test", "the watch")
	done := make(chan error, 2)

	// Act
	go func() {
		done <- r.Wait(context.Background(), syscall.ENFILE)
		done <- r.Wait(context.Background(), syscall.ENFILE)
	}()
	first := <-clk.Asked
	clk.Fire <- time.Time{}
	second := <-clk.Asked
	clk.Fire <- time.Time{}
	errs := []error{<-done, <-done}

	// Assert
	if first != BackoffFloor || second != 2*BackoffFloor {
		t.Fatalf("waits = %v then %v, want the floor then twice it", first, second)
	}
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("Wait = %v, want nil once each wait has passed", errs)
	}
	records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.test"})
	if len(records) != 2 || records[1].Context["what"] != "the watch" || records[1].Context["cause"] != syscall.ENFILE.Error() || records[1].Context["failures"] != 2 {
		t.Fatalf("records = %+v, want one ERROR per refusal naming what was refused, its cause and the count", records)
	}
}

func TestWaitEndsWithItsContext(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := NewRetry(clocktest.New(time.Now()), dlog.NewTestLogger(), "daemon.test", "the watch")

	// Act
	err := r.Wait(ctx, syscall.ENFILE)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v, want the context's end", err)
	}
}

func TestRecoveredRecordsTheRecoveryOnceAndStartsTheWaitsOver(t *testing.T) {
	// Arrange
	clk, log := clocktest.New(time.Now()), dlog.NewTestLogger()
	r := NewRetry(clk, log, "daemon.test", "the watch")
	r.failures = 5

	// Act
	r.Recovered()
	r.Recovered()

	// Assert
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.test"}); len(got) != 1 {
		t.Fatalf("recovery records = %+v, want exactly one", got)
	}
	if r.failures != 0 {
		t.Fatalf("failures = %d after the recovery, want 0", r.failures)
	}
}
