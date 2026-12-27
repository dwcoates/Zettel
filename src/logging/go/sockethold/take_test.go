package sockethold

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

func TestTakeTimedBoundsTheTakeAndAnswersItsTime(t *testing.T) {
	refused := errors.New("refused")
	tests := []struct {
		name string
		take TakeFunc
		// passes is how long the take runs on the clock.
		passes  time.Duration
		wantErr error
	}{
		{name: "a take that answers is handed back with its listener", take: func(context.Context, string, string) (net.Listener, error) {
			return nil, nil
		}},
		{name: "a take that fails is handed back with its error", take: func(context.Context, string, string) (net.Listener, error) {
			return nil, refused
		}, wantErr: refused},
		{name: "a take that outlasts the bound is cut at it", take: func(ctx context.Context, _, _ string) (net.Listener, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, passes: 500 * time.Millisecond, wantErr: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clk := clocktest.NewFake(t, time.Unix(0, 0))
			take := func(ctx context.Context, control, name string) (net.Listener, error) {
				clk.Advance(tt.passes)
				return tt.take(ctx, control, name)
			}

			// Act
			_, took, err := takeTimed(clk, take, "/control", "name")

			// Assert
			if !errors.Is(err, tt.wantErr) || took != tt.passes {
				t.Fatalf("takeTimed = (%s, %v), want %v after %s", took, err, tt.wantErr, tt.passes)
			}
		})
	}
}

func TestTakeTimedPassesTheControlAndNameThrough(t *testing.T) {
	// Arrange
	var gotControl, gotName string
	var hadDeadline bool
	take := func(ctx context.Context, control, name string) (net.Listener, error) {
		_, hadDeadline = ctx.Deadline()
		gotControl, gotName = control, name
		return nil, nil
	}

	// Act
	if _, _, err := TakeTimed(take, "/control", "store"); err != nil {
		t.Fatal(err)
	}

	// Assert
	if gotControl != "/control" || gotName != "store" || !hadDeadline {
		t.Fatalf("take saw (%q, %q, deadline %v), want the control, the name and the bound", gotControl, gotName, hadDeadline)
	}
}

func TestProbeTimedBoundsTheProbeAndAnswersItsTime(t *testing.T) {
	failed := errors.New("failed")
	tests := []struct {
		name  string
		probe ProbeFunc
		// passes is how long the probe runs on the clock.
		passes  time.Duration
		wantErr error
	}{
		{name: "a probe that answers is handed back", probe: func(context.Context, string) error { return nil }},
		{name: "a probe that fails is handed back with its error", probe: func(context.Context, string) error { return failed }, wantErr: failed},
		{name: "a probe that outlasts the bound is cut at it", probe: func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		}, passes: 500 * time.Millisecond, wantErr: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clk := clocktest.NewFake(t, time.Unix(0, 0))
			probe := func(ctx context.Context, control string) error {
				clk.Advance(tt.passes)
				return tt.probe(ctx, control)
			}

			// Act
			took, err := probeTimed(clk, probe, "/control")

			// Assert
			if !errors.Is(err, tt.wantErr) || took != tt.passes {
				t.Fatalf("probeTimed = (%s, %v), want %v after %s", took, err, tt.wantErr, tt.passes)
			}
		})
	}
}
