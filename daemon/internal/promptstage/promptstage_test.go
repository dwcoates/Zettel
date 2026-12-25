package promptstage

import (
	"slices"
	"testing"
	"time"
)

// recorded is one observation a test's recorder took.
type recorded struct {
	stage Stage
	took  time.Duration
}

type fakeRecorder struct{ got []recorded }

func (f *fakeRecorder) ObservePromptStage(stage Stage, took time.Duration) {
	f.got = append(f.got, recorded{stage, took})
}

// clock answers a time that each step advances.
type clock struct{ at time.Time }

func (c *clock) now() time.Time          { return c.at }
func (c *clock) advance(d time.Duration) { c.at = c.at.Add(d) }

func TestAnsweredRecordsThePromptsStages(t *testing.T) {
	const ms = time.Millisecond
	// step is time passing and what the submission then does.
	type step func(*clock, *Timer)
	lap := func(after time.Duration, ends Stage) step {
		return func(c *clock, timer *Timer) {
			c.advance(after)
			timer.Lap(ends)
		}
	}
	// others is OWN of the submission's own work, then TOOK of the others'.
	others := func(own, took time.Duration) step {
		return func(c *clock, timer *Timer) {
			c.advance(own)
			timer.ForOthers(func() { c.advance(took) })
		}
	}
	drop := func(_ *clock, timer *Timer) { timer.Drop() }
	cases := []struct {
		name  string
		steps []step
		want  []recorded
	}{
		{
			name:  "a delivered prompt",
			steps: []step{lap(1*ms, Prepare), lap(2*ms, Decide), lap(3*ms, DrawRow), lap(4*ms, OpenTurn), lap(5*ms, StartTurn)},
			want:  []recorded{{Prepare, 1 * ms}, {Decide, 2 * ms}, {DrawRow, 3 * ms}, {OpenTurn, 4 * ms}, {StartTurn, 5 * ms}, {Answer, 7 * ms}},
		},
		{
			name:  "a held prompt",
			steps: []step{lap(1*ms, Prepare), lap(2*ms, Decide), lap(3*ms, DrawTray)},
			want:  []recorded{{Prepare, 1 * ms}, {Decide, 2 * ms}, {DrawTray, 3 * ms}, {AnswerHeld, 7 * ms}},
		},
		{
			name: "a prompt the queue worked for others around: its own decision and answer are the sums of their parts",
			steps: []step{lap(1*ms, Prepare), others(2*ms, 100*ms), lap(3*ms, Decide), lap(4*ms, DrawRow), lap(5*ms, OpenTurn),
				lap(6*ms, StartTurn), others(8*ms, 200*ms)},
			want: []recorded{{Prepare, 1 * ms}, {Decide, 5 * ms}, {Others, 300 * ms}, {DrawRow, 4 * ms}, {OpenTurn, 5 * ms},
				{StartTurn, 6 * ms}, {Answer, 15 * ms}},
		},
		{
			name:  "a held prompt the oldest was tried for",
			steps: []step{lap(1*ms, Prepare), lap(2*ms, Decide), lap(3*ms, DrawTray), others(4*ms, 100*ms)},
			want:  []recorded{{Prepare, 1 * ms}, {Decide, 2 * ms}, {DrawTray, 3 * ms}, {AnswerHeld, 11 * ms}, {Others, 100 * ms}},
		},
		{
			name: "a prompt the shim did not take, held instead",
			steps: []step{lap(1*ms, Prepare), lap(2*ms, Decide), lap(3*ms, DrawRow), lap(4*ms, OpenTurn), lap(5*ms, StartTurn), drop,
				lap(8*ms, DrawTray), others(1*ms, 1*ms)},
			want: nil,
		},
		{name: "a submission that never reached the queue", steps: nil, want: nil},
		{name: "a submission the queue answered another way", steps: []step{lap(1*ms, Prepare), others(1*ms, 1*ms)}, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			c := &clock{at: time.Unix(1000, 0)}
			rec := &fakeRecorder{}
			timer := Start(rec, c.now)
			for _, take := range tc.steps {
				take(c, timer)
			}
			c.advance(7 * ms)

			// Act
			timer.Answered()

			// Assert
			if !slices.Equal(rec.got, tc.want) {
				t.Fatalf("recorded %v, want %v", rec.got, tc.want)
			}
			if tc.want == nil {
				return
			}
			var sum time.Duration
			for _, r := range rec.got {
				sum += r.took
			}
			if whole := c.at.Sub(time.Unix(1000, 0)); sum != whole {
				t.Fatalf("the stages add up to %v, want the whole submission's %v", sum, whole)
			}
		})
	}
}

func TestLapRecordsNothingBeforeTheAnswer(t *testing.T) {
	// Arrange
	rec := &fakeRecorder{}
	timer := Start(rec, (&clock{}).now)

	// Act
	timer.Lap(Prepare)
	timer.Lap(DrawTray)

	// Assert
	if len(rec.got) != 0 {
		t.Fatalf("recorded %v before the submission was answered", rec.got)
	}
}

func TestANilTimerTimesNothing(t *testing.T) {
	// Arrange
	var timer *Timer
	ran := false

	// Act
	timer.Lap(Prepare)
	timer.ForOthers(func() { ran = true })
	timer.Drop()
	timer.Answered()

	// Assert: no call panicked, and there is no recorder to have told.
	if !ran {
		t.Fatal("the others' work must run whether or not the submission is timed")
	}
}
