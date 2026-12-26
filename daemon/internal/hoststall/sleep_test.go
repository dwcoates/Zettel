package hoststall

import (
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
)

// twoClocks is a manual host: its running clock, which the monitor's now
// reads, and how far the wall clock is ahead of it.
type twoClocks struct {
	*clocktest.Fake
	ahead time.Duration
}

// sleepingMonitor makes a monitor over C, whose wall clock C.ahead sets.
func sleepingMonitor(c *twoClocks) *Monitor {
	m := New(period, c.Fake, dlog.NewTestLogger())
	m.wall = func(t time.Time) time.Time { return t.Add(c.ahead) }
	return m
}

func TestSleptMeasuresTheHostsSleepInASpan(t *testing.T) {
	// Each step runs the host for runMS and moves its wall clock on by a
	// further sleptMS, then takes a tick unless it is the last, untaken one.
	type step struct {
		runMS, sleptMS int
		noTick         bool
	}
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	tests := []struct {
		name         string
		steps        []step
		fromMS, toMS int // on the wall clock, from the start
		want         time.Duration
	}{
		{name: "an awake host slept nothing", steps: []step{{runMS: 250}, {runMS: 250}}, fromMS: 0, toMS: 500, want: 0},
		{name: "a host held up but awake slept nothing", steps: []step{{runMS: 250}, {runMS: 2400}}, fromMS: 0, toMS: 2650, want: 0},
		{name: "a sleep inside the span counts whole", steps: []step{{runMS: 250}, {runMS: 250, sleptMS: 60000}, {runMS: 250}}, fromMS: 0, toMS: 60750, want: ms(60000)},
		{name: "a sleep no tick has seen yet counts", steps: []step{{runMS: 250}, {runMS: 100, sleptMS: 60000, noTick: true}}, fromMS: 0, toMS: 60350, want: ms(60000)},
		{name: "a sleep before the span counts nothing", steps: []step{{runMS: 250, sleptMS: 60000}, {runMS: 250}}, fromMS: 60250, toMS: 60500, want: 0},
		{name: "a sleep after the span counts nothing", steps: []step{{runMS: 250}, {runMS: 250, sleptMS: 60000}}, fromMS: 0, toMS: 250, want: 0},
		{name: "a span shorter than the sleep counts what the time awake leaves no room for", steps: []step{{runMS: 250}, {runMS: 250, sleptMS: 60000}}, fromMS: 0, toMS: 1250, want: ms(750)},
		{name: "a span that began one interval into the sleep holds all it covers", steps: []step{{runMS: 250, sleptMS: 60000}}, fromMS: 120, toMS: 60010, want: ms(59890)},
		{name: "the stall over the sleep loses it, in a period the daemon was held up in", steps: []step{{runMS: 2500, sleptMS: 60000}}, fromMS: 50, toMS: 60100, want: ms(60000)},
		{name: "a stall after the sleep in the same period stays a stall", steps: []step{{runMS: 2500, sleptMS: 60000}}, fromMS: 60200, toMS: 61200, want: 0},
		{name: "two sleeps in the span add up", steps: []step{{runMS: 250, sleptMS: 1000}, {runMS: 250, sleptMS: 2000}}, fromMS: 0, toMS: 3500, want: ms(3000)},
		{name: "a sleep at the floor counts", steps: []step{{runMS: 250, sleptMS: 20}}, fromMS: 0, toMS: 270, want: ms(20)},
		{name: "clocks apart by less than the floor are drift", steps: []step{{runMS: 250, sleptMS: 19}}, fromMS: 0, toMS: 269, want: 0},
		{name: "a wall clock set back is no sleep", steps: []step{{runMS: 250, sleptMS: -5000}, {runMS: 250}}, fromMS: -5000, toMS: 500, want: 0},
		{name: "a span that ends before it begins slept nothing", steps: []step{{runMS: 250, sleptMS: 60000}}, fromMS: 60250, toMS: 0, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			start := time.Unix(1000, 0)
			c := &twoClocks{Fake: clocktest.NewFake(t, start)}
			m := sleepingMonitor(c)
			for _, s := range tt.steps {
				c.Advance(ms(s.runMS))
				c.ahead += ms(s.sleptMS)
				if !s.noTick {
					m.observe()
				}
			}

			// Act
			got := m.Slept(start.Add(ms(tt.fromMS)), start.Add(ms(tt.toMS)))

			// Assert
			if got != tt.want {
				t.Fatalf("Slept = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSleptAskedTwiceCountsASleepOnce(t *testing.T) {
	// Arrange: a sleep is asked about before its tick, then after it.
	start := time.Unix(1000, 0)
	c := &twoClocks{Fake: clocktest.NewFake(t, start)}
	m := sleepingMonitor(c)
	c.AdvanceTo(start.Add(period))
	c.ahead = time.Minute
	end := start.Add(period + time.Minute)

	// Act
	before := m.Slept(start, end)
	m.observe()
	after := m.Slept(start, end)

	// Assert
	if before != time.Minute || after != time.Minute {
		t.Fatalf("Slept = %v before its tick and %v after; want a minute both times", before, after)
	}
}

func TestASleepIsForgottenADayAfterItEnded(t *testing.T) {
	tests := []struct {
		name  string
		later time.Duration
		want  time.Duration
	}{
		{name: "a day later it is still known", later: sleepsKept, want: time.Minute},
		{name: "past a day it is not", later: sleepsKept + time.Second, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			start := time.Unix(1000, 0)
			c := &twoClocks{Fake: clocktest.NewFake(t, start)}
			m := sleepingMonitor(c)
			c.AdvanceTo(start.Add(period))
			c.ahead = time.Minute
			m.observe()
			c.Advance(tt.later)
			m.observe()

			// Act
			got := m.Slept(start, start.Add(time.Hour))

			// Assert
			if got != tt.want {
				t.Fatalf("Slept = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestASleepIsNotCountedAsAStall(t *testing.T) {
	// Arrange
	start := time.Unix(1000, 0)
	c := &twoClocks{Fake: clocktest.NewFake(t, start)}
	m := sleepingMonitor(c)
	mark := m.Mark()

	// Act
	c.AdvanceTo(start.Add(period))
	c.ahead = time.Hour
	m.observe()
	elapsed, stalled := m.Since(mark)

	// Assert
	if elapsed != period || stalled != 0 {
		t.Fatalf("Since = %v elapsed, %v stalled; want one period and no stall", elapsed, stalled)
	}
}

func TestANewMonitorReadsTheWallClockOfItsOwnClock(t *testing.T) {
	// Arrange: time.Now carries both readings, and an awake host's agree.
	m := New(period, clock.System{}, dlog.NewTestLogger())
	from := time.Now()

	// Act
	m.observe()
	got := m.Slept(from.Add(-time.Hour), time.Now().Add(time.Hour))

	// Assert
	if got != 0 {
		t.Fatalf("Slept = %v on an awake host, want nothing", got)
	}
}
