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

func TestRecoveredRecordsTheRecoveryOnce(t *testing.T) {
	// Arrange
	clk, log := clocktest.New(time.Now()), dlog.NewTestLogger()
	r := NewRetry(clk, log, "daemon.test", "the watch")
	r.refused = true

	// Act
	r.Recovered()
	r.Recovered()

	// Assert
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.test"}); len(got) != 1 {
		t.Fatalf("recovery records = %+v, want exactly one", got)
	}
}

func TestWaitStartsOverOnlyAfterATryThatStood(t *testing.T) {
	tests := []struct {
		name  string
		stood time.Duration
		want  time.Duration
	}{
		{name: "a try refused again at once is the same shortage", want: Backoff(2)},
		{name: "one that stood past the ceiling is a new shortage", stood: BackoffCeiling + time.Millisecond, want: Backoff(1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one refusal, its wait, and a try that stood.
			start := time.Now()
			clk := clocktest.New(start)
			r := NewRetry(clk, dlog.NewTestLogger(), "daemon.test", "the watch")
			done := make(chan error, 1)
			go func() { done <- r.Wait(context.Background(), syscall.ENFILE) }()
			<-clk.Asked
			clk.Fire <- time.Time{}
			<-done
			r.Recovered()
			clk.Set(start.Add(tt.stood))

			// Act
			go func() { done <- r.Wait(context.Background(), syscall.ENFILE) }()
			got := <-clk.Asked
			clk.Fire <- time.Time{}
			<-done

			// Assert
			if got != tt.want {
				t.Fatalf("waited %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDoTriesAgainOnlyThroughAShortage(t *testing.T) {
	permanent := errors.New("permission denied")
	tests := []struct {
		name    string
		answers []error
		want    error
	}{
		{name: "a success is tried once", answers: []error{nil}},
		{name: "a shortage is tried again", answers: []error{syscall.EMFILE, nil}},
		{name: "any other failure is answered at once", answers: []error{permanent}, want: permanent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clk := clocktest.New(time.Now())
			tries := 0
			done := make(chan error, 1)

			// Act
			go func() {
				done <- Do(context.Background(), clk, dlog.NewTestLogger(), "daemon.test", "the open", func() error {
					tries++
					return tt.answers[tries-1]
				})
			}()
			for range tt.answers[1:] {
				<-clk.Asked
				clk.Fire <- time.Time{}
			}
			err := <-done

			// Assert
			if !errors.Is(err, tt.want) || tries != len(tt.answers) {
				t.Fatalf("Do = %v after %d tries, want %v after %d", err, tries, tt.want, len(tt.answers))
			}
		})
	}
}
