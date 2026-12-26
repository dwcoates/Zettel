package hoststall

import (
	"context"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
)

const period = 250 * time.Millisecond

func TestSinceMeasuresTheStallInItsWindow(t *testing.T) {
	// Each step moves the clock to a millisecond past the start and takes a
	// tick there ("tick") or marks the window's start there ("mark"); the
	// window is measured at endMS.
	type step struct {
		ms   int
		what string
	}
	tests := []struct {
		name        string
		steps       []step
		endMS       int
		wantElapsed time.Duration
		wantStalled time.Duration
	}{
		{
			name:        "ticks on time count no stall",
			steps:       []step{{0, "mark"}, {250, "tick"}, {500, "tick"}, {750, "tick"}, {1000, "tick"}},
			endMS:       1000,
			wantElapsed: time.Second, wantStalled: 0,
		},
		{
			name:        "a tick late by under a period counts no stall",
			steps:       []step{{0, "mark"}, {490, "tick"}, {740, "tick"}},
			endMS:       740,
			wantElapsed: 740 * time.Millisecond, wantStalled: 0,
		},
		{
			name:        "a gap of two periods or more counts all but its first period",
			steps:       []step{{0, "mark"}, {250, "tick"}, {2650, "tick"}, {2900, "tick"}},
			endMS:       2900,
			wantElapsed: 2900 * time.Millisecond, wantStalled: 2150 * time.Millisecond,
		},
		{
			name:        "a stall still under way counts to the moment it is asked about",
			steps:       []step{{0, "mark"}, {250, "tick"}},
			endMS:       2650,
			wantElapsed: 2650 * time.Millisecond, wantStalled: 2150 * time.Millisecond,
		},
		{
			name:        "a stall before the mark counts nothing",
			steps:       []step{{2400, "tick"}, {2400, "mark"}, {2650, "tick"}},
			endMS:       2650,
			wantElapsed: 250 * time.Millisecond, wantStalled: 0,
		},
		{
			name:        "a stall under way at the mark counts only its part after the mark",
			steps:       []step{{1000, "mark"}, {2400, "tick"}},
			endMS:       2400,
			wantElapsed: 1400 * time.Millisecond, wantStalled: 1400 * time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			start := time.Unix(1000, 0)
			c := clocktest.NewFake(t, start)
			m := New(period, c, dlog.NewTestLogger())
			var mark Mark
			for _, s := range tt.steps {
				c.AdvanceTo(start.Add(time.Duration(s.ms) * time.Millisecond))
				switch s.what {
				case "tick":
					m.observe()
				case "mark":
					mark = m.Mark()
				}
			}
			c.AdvanceTo(start.Add(time.Duration(tt.endMS) * time.Millisecond))

			// Act
			elapsed, stalled := m.Since(mark)

			// Assert
			if elapsed != tt.wantElapsed || stalled != tt.wantStalled {
				t.Fatalf("Since = %v elapsed, %v stalled; want %v, %v", elapsed, stalled, tt.wantElapsed, tt.wantStalled)
			}
		})
	}
}

func TestFollowObservesEachTickUntilItsContextEnds(t *testing.T) {
	// Arrange
	start := time.Unix(1000, 0)
	c := clocktest.NewFake(t, start)
	m := New(period, c, dlog.NewTestLogger())
	mark := m.Mark()
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Follow(ctx, ticks)
	}()

	// Act: a tick after a 3s stall, then one at the same instant, whose receipt
	// proves the first was observed there, then one a period on.
	c.Advance(3 * time.Second)
	ticks <- c.Now()
	ticks <- c.Now()
	c.Advance(period)
	ticks <- c.Now()
	cancel()
	<-done

	// Assert
	_, stalled := m.Since(mark)
	if stalled != 2750*time.Millisecond {
		t.Fatalf("stalled = %v, want the 3s gap less its first period", stalled)
	}
}

func TestNewRefusesAMonitorWithoutAPeriodAClockOrALogger(t *testing.T) {
	tests := []struct {
		name   string
		period time.Duration
		clock  clock.Source
		log    dlog.Logger
	}{
		{"no period", 0, clock.System{}, dlog.NewTestLogger()},
		{"no clock", period, nil, dlog.NewTestLogger()},
		{"no logger", period, clock.System{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatalf("New(%v, clock, log) did not panic", tt.period)
				}
			}()

			// Act
			New(tt.period, tt.clock, tt.log)
		})
	}
}
