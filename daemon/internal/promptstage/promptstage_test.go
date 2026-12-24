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
	// step is time passing and then the lap it ends.
	type step struct {
		after time.Duration
		ends  Stage
	}
	const ms = time.Millisecond
	cases := []struct {
		name  string
		steps []step
		want  []recorded
	}{
		{
			name:  "a delivered prompt",
			steps: []step{{1 * ms, Prepare}, {2 * ms, Decide}, {3 * ms, DrawRow}, {4 * ms, OpenTurn}, {5 * ms, StartTurn}},
			want:  []recorded{{Prepare, 1 * ms}, {Decide, 2 * ms}, {DrawRow, 3 * ms}, {OpenTurn, 4 * ms}, {StartTurn, 5 * ms}, {Answer, 7 * ms}},
		},
		{
			name:  "a held prompt",
			steps: []step{{1 * ms, Prepare}, {2 * ms, Decide}, {3 * ms, DrawTray}},
			want:  []recorded{{Prepare, 1 * ms}, {Decide, 2 * ms}, {DrawTray, 3 * ms}, {AnswerHeld, 7 * ms}},
		},
		{
			name: "a prompt held after the shim could not take it, its second decision added to the first",
			steps: []step{{1 * ms, Prepare}, {2 * ms, Decide}, {3 * ms, DrawRow}, {4 * ms, OpenTurn}, {5 * ms, StartTurn},
				{6 * ms, Decide}, {8 * ms, DrawTray}},
			want: []recorded{{Prepare, 1 * ms}, {Decide, 8 * ms}, {DrawRow, 3 * ms}, {OpenTurn, 4 * ms}, {StartTurn, 5 * ms},
				{DrawTray, 8 * ms}, {AnswerHeld, 7 * ms}},
		},
		{name: "a submission that never reached the queue", steps: nil, want: nil},
		{name: "a submission the queue answered another way", steps: []step{{1 * ms, Prepare}}, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			c := &clock{at: time.Unix(1000, 0)}
			rec := &fakeRecorder{}
			timer := Start(rec, c.now)
			for _, s := range tc.steps {
				c.advance(s.after)
				timer.Lap(s.ends)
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

	// Act
	timer.Lap(Prepare)
	timer.Answered()

	// Assert: neither call panicked, and there is no recorder to have told.
}
