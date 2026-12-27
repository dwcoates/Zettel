package startsteps

import (
	"context"
	"maps"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

func newRecorder(t *testing.T) (*Recorder, *clocktest.Fake) {
	clock := clocktest.NewFake(t, time.Unix(1_000, 0))
	return New(clock.Now(), clock.Now), clock
}

func TestRecorderChargesEveryInstantToOneStep(t *testing.T) {
	tests := []struct {
		name  string
		run   func(r *Recorder, clock *clocktest.Fake)
		total time.Duration
		want  map[string]Step
	}{
		{
			name:  "time in no step is the other step's",
			run:   func(_ *Recorder, clock *clocktest.Fake) { clock.Advance(3 * time.Second) },
			total: 3 * time.Second,
			want:  map[string]Step{Other: {Took: 3 * time.Second}},
		},
		{
			name: "a step entered twice adds up and counts both",
			run: func(r *Recorder, clock *clocktest.Fake) {
				for range 2 {
					leave := r.Enter("bind")
					clock.Advance(time.Second)
					leave()
				}
				clock.Advance(time.Second)
			},
			total: 3 * time.Second,
			want:  map[string]Step{Other: {Took: time.Second}, "bind": {Took: 2 * time.Second, Entered: 2}},
		},
		{
			name: "a step inside another is named under it and takes its time away from it",
			run: func(r *Recorder, clock *clocktest.Fake) {
				leaveWalk := r.Enter("walk")
				clock.Advance(time.Second)
				leaveRead := r.Enter("links")
				clock.Advance(5 * time.Second)
				leaveRead()
				clock.Advance(time.Second)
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
			run: func(r *Recorder, clock *clocktest.Fake) {
				r.Enter("walk")
				clock.Advance(time.Second)
			},
			total: time.Second,
			want:  map[string]Step{Other: {}, "walk": {Took: time.Second, Entered: 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, clock := newRecorder(t)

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
	r, clock := newRecorder(t)
	leave := r.Enter("walk")
	clock.Advance(time.Second)
	_, steps := r.End()
	want := maps.Clone(steps)

	// Act
	clock.Advance(time.Second)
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
	r, _ := newRecorder(t)

	// Act
	got := From(With(context.Background(), r))

	// Assert
	if got != r {
		t.Fatalf("From = %v, want the recorder With carried", got)
	}
}
