package startsteps

import (
	"context"
	"maps"
	"testing"
	"time"
)

// fakeClock is a clock a test moves by hand.
type fakeClock struct{ at time.Time }

func (c *fakeClock) now() time.Time          { return c.at }
func (c *fakeClock) pass(took time.Duration) { c.at = c.at.Add(took) }

func newRecorder() (*Recorder, *fakeClock) {
	clock := &fakeClock{at: time.Unix(1_000, 0)}
	return New(clock.at, clock.now), clock
}

func TestRecorderChargesEveryInstantToOneStep(t *testing.T) {
	tests := []struct {
		name  string
		run   func(r *Recorder, clock *fakeClock)
		total time.Duration
		want  map[string]Step
	}{
		{
			name:  "time in no step is the other step's",
			run:   func(_ *Recorder, clock *fakeClock) { clock.pass(3 * time.Second) },
			total: 3 * time.Second,
			want:  map[string]Step{Other: {Took: 3 * time.Second}},
		},
		{
			name: "a step entered twice adds up and counts both",
			run: func(r *Recorder, clock *fakeClock) {
				for range 2 {
					leave := r.Enter("bind")
					clock.pass(time.Second)
					leave()
				}
				clock.pass(time.Second)
			},
			total: 3 * time.Second,
			want:  map[string]Step{Other: {Took: time.Second}, "bind": {Took: 2 * time.Second, Entered: 2}},
		},
		{
			name: "a step inside another is named under it and takes its time away from it",
			run: func(r *Recorder, clock *fakeClock) {
				leaveWalk := r.Enter("walk")
				clock.pass(time.Second)
				leaveRead := r.Enter("links")
				clock.pass(5 * time.Second)
				leaveRead()
				clock.pass(time.Second)
				leaveWalk()
			},
			total: 7 * time.Second,
			want: map[string]Step{
				Other:        {},
				"walk":       {Took: 2 * time.Second, Entered: 1},
				"walk.links": {Took: 5 * time.Second, Entered: 1},
			},
		},
		{
			name: "a step still open at the end is charged up to it",
			run: func(r *Recorder, clock *fakeClock) {
				r.Enter("walk")
				clock.pass(time.Second)
			},
			total: time.Second,
			want:  map[string]Step{Other: {}, "walk": {Took: time.Second, Entered: 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, clock := newRecorder()

			// Act
			tt.run(r, clock)
			total, steps := r.End()

			// Assert
			if total != tt.total {
				t.Fatalf("total = %s, want %s", total, tt.total)
			}
			if !maps.Equal(steps, tt.want) {
				t.Fatalf("steps = %v, want %v", steps, tt.want)
			}
			var sum time.Duration
			for _, step := range steps {
				sum += step.Took
			}
			if sum != total {
				t.Fatalf("the steps add up to %s, not to the total %s", sum, total)
			}
		})
	}
}

func TestAnEndedRecorderTakesNoMore(t *testing.T) {
	// Arrange
	r, clock := newRecorder()
	leave := r.Enter("walk")
	clock.pass(time.Second)
	_, steps := r.End()
	want := maps.Clone(steps)

	// Act
	clock.pass(time.Second)
	leave()
	r.Enter("late")()

	// Assert
	if !maps.Equal(steps, want) {
		t.Fatalf("steps after the end = %v, want them left at %v", steps, want)
	}
}

func TestOutsideAStartNothingIsTimed(t *testing.T) {
	// Arrange
	r := From(context.Background())

	// Act
	r.Enter("walk")()

	// Assert
	if r != nil {
		t.Fatalf("From = %v, want nil", r)
	}
}

func TestAStartsRecorderIsCarriedToItsSteps(t *testing.T) {
	// Arrange
	r, _ := newRecorder()

	// Act
	got := From(With(context.Background(), r))

	// Assert
	if got != r {
		t.Fatalf("From = %v, want the recorder With carried", got)
	}
}
