package servicemain

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestUntilSignal(t *testing.T) {
	failed := errors.New("the wait failed")
	cases := []struct {
		name   string
		signal bool
		wait   func(context.Context) error
		want   error
	}{
		{name: "a signal ends the wait", signal: true, wait: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, want: ErrStopped},
		{name: "a wait that ends is answered", wait: func(context.Context) error { return nil }},
		{name: "a wait's own failure is answered", wait: func(context.Context) error { return failed }, want: failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			sigc := make(chan os.Signal, 1)
			if tc.signal {
				sigc <- syscall.SIGTERM
			}

			// Act
			err := UntilSignal(context.Background(), sigc, tc.wait)

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("UntilSignal = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestUntilSignalLeavesALaterSignalToTheService(t *testing.T) {
	// Arrange
	sigc := make(chan os.Signal, 1)

	// Act
	err := UntilSignal(context.Background(), sigc, func(context.Context) error { return nil })
	sigc <- syscall.SIGTERM

	// Assert
	if err != nil {
		t.Fatalf("UntilSignal = %v, want nil", err)
	}
	if got := <-sigc; got != syscall.SIGTERM {
		t.Fatalf("the service reads %v, want the signal", got)
	}
}
