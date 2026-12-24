package clocktest

import (
	"testing"
	"time"
)

func TestManualNowStandsUntilAdvanced(t *testing.T) {
	// Arrange.
	c := NewManual(epoch)

	// Act.
	c.Advance(time.Minute)

	// Assert.
	if got := c.Now(); !got.Equal(epoch.Add(time.Minute)) {
		t.Fatalf("Now = %v, want a minute on", got)
	}
}

func TestManualAfterFuncRunsOnlyOnceDue(t *testing.T) {
	tests := []struct {
		name    string
		advance time.Duration
		want    int
	}{
		{name: "short of the due instant", advance: time.Minute - time.Nanosecond, want: 0},
		{name: "at the due instant", advance: time.Minute, want: 1},
		{name: "past the due instant", advance: time.Hour, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			c := NewManual(epoch)
			var ran int
			c.AfterFunc(time.Minute, func() { ran++ })

			// Act.
			c.Advance(tt.advance)
			c.Advance(0)

			// Assert.
			if ran != tt.want {
				t.Fatalf("ran %d times, want %d", ran, tt.want)
			}
		})
	}
}

func TestManualStoppedCallbackNeverRuns(t *testing.T) {
	// Arrange.
	c := NewManual(epoch)
	var ran bool
	timer := c.AfterFunc(time.Minute, func() { ran = true })

	// Act.
	stopped := timer.Stop()
	c.Advance(time.Hour)

	// Assert.
	if !stopped || ran {
		t.Fatalf("Stop = %v ran = %v, want stopped and never run", stopped, ran)
	}
}

func TestManualPendingCountsCallbacksUntilAnAdvanceSettlesThem(t *testing.T) {
	// Arrange.
	c := NewManual(epoch)
	c.AfterFunc(time.Minute, func() {})
	c.AfterFunc(time.Hour, func() {}).Stop()

	// Act.
	before := c.Pending()
	c.Advance(time.Minute)
	after := c.Pending()

	// Assert: the stopped one is held until the advance drops it.
	if before != 2 || after != 0 {
		t.Fatalf("pending before = %d after = %d, want 2 and 0", before, after)
	}
}

func TestManualCallbackMayScheduleAnother(t *testing.T) {
	// Arrange: the callback runs off the clock's lock, so it can reschedule.
	c := NewManual(epoch)
	var second bool
	c.AfterFunc(time.Minute, func() { c.AfterFunc(time.Minute, func() { second = true }) })

	// Act.
	c.Advance(time.Minute)
	c.Advance(time.Minute)

	// Assert.
	if !second {
		t.Fatal("the rescheduled callback never ran")
	}
}

func TestManualAfterYieldsOnlyOnceTheClockPassesIt(t *testing.T) {
	// Arrange.
	c := NewManual(epoch)
	fired := c.After(time.Minute)

	// Act: short of the wait, then past it.
	c.Advance(time.Minute - time.Second)
	select {
	case at := <-fired:
		t.Fatalf("After yielded %v a second early", at)
	default:
	}
	c.Advance(time.Second)

	// Assert.
	select {
	case at := <-fired:
		if want := epoch.Add(time.Minute); !at.Equal(want) {
			t.Fatalf("After yielded %v, want %v", at, want)
		}
	default:
		t.Fatal("After yielded nothing once the clock passed it")
	}
}

func TestManualAdvanceIsNotHeldByAnAbandonedAfter(t *testing.T) {
	// Arrange: a wait nobody reads.
	c := NewManual(epoch)
	_ = c.After(time.Second)

	// Act.
	c.Advance(time.Minute)

	// Assert.
	if n := c.Pending(); n != 0 {
		t.Fatalf("%d callback(s) still pending after the clock passed the only wait", n)
	}
}
