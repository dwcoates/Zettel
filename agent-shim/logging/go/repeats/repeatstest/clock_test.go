package repeatstest

import (
	"reflect"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func TestAdvanceRunsWhatFallsDueAtItsOwnInstantEarliestFirst(t *testing.T) {
	// Arrange
	c := NewClock(start)
	var ran []time.Duration
	note := func() { ran = append(ran, c.Now().Sub(start)) }
	c.AfterFunc(3*time.Second, note)
	c.AfterFunc(time.Second, func() {
		note()
		c.AfterFunc(time.Second, note)
	})
	c.AfterFunc(time.Minute, note)

	// Act
	c.Advance(3 * time.Second)

	// Assert
	if want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second}; !reflect.DeepEqual(ran, want) {
		t.Errorf("ran at %v, want %v", ran, want)
	}
	if c.Pending() != 1 || !c.Now().Equal(start.Add(3*time.Second)) {
		t.Errorf("pending = %d at %v, want the later one alone at the advanced instant", c.Pending(), c.Now())
	}
}

func TestAStoppedFunctionNeverRuns(t *testing.T) {
	// Arrange
	c := NewClock(start)
	stop := c.AfterFunc(time.Second, func() { t.Error("a stopped function ran") })

	// Act
	first, second := stop(), stop()
	c.Advance(time.Minute)

	// Assert
	if !first || second {
		t.Errorf("stop = %v then %v, want true once", first, second)
	}
}
