package workspacesteps

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

// newClock is a clock the test moves.
func newClock(t *testing.T) *clocktest.Fake {
	return clocktest.NewFake(t, time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
}

func TestATimersStepsAddUpToItsTotal(t *testing.T) {
	// Arrange: time passes before the first named step, in a step entered
	// twice, and in the last one.
	c := newClock(t)
	timer := Begin(Create, c.Now)

	// Act.
	c.Advance(time.Second)
	timer.Enter(Checking)
	c.Advance(2 * time.Second)
	timer.Enter(Naming)
	c.Advance(4 * time.Second)
	timer.Enter(Checking)
	c.Advance(8 * time.Second)
	timer.Enter(Republish)
	c.Advance(16 * time.Second)
	got := timer.End(OK)

	// Assert.
	want := []Taken{{Other, time.Second}, {Checking, 10 * time.Second}, {Naming, 4 * time.Second}, {Republish, 16 * time.Second}}
	if !reflect.DeepEqual(got.Steps, want) {
		t.Errorf("steps = %v, want %v", got.Steps, want)
	}
	if got.Total != 31*time.Second {
		t.Errorf("total = %v, want the 31s that passed", got.Total)
	}
}

func TestATimingAlwaysCarriesItsRemainder(t *testing.T) {
	// Arrange.
	c := newClock(t)
	timer := Begin(Open, c.Now)
	timer.Enter(Waiting)

	// Act.
	got := timer.End(OK)

	// Assert.
	if want := []Taken{{Step: Other}, {Step: Waiting}}; !reflect.DeepEqual(got.Steps, want) {
		t.Fatalf("steps = %v, want %v, the remainder there at zero", got.Steps, want)
	}
}

func TestATimingsLabels(t *testing.T) {
	tests := []struct {
		name      string
		operation Operation
		act       func(*Timer)
		outcome   Outcome
		want      Timing
	}{
		{name: "a create that said nothing", operation: Create, act: func(*Timer) {}, outcome: OK,
			want: Timing{Operation: Create, Outcome: OK, Naming: NameNone, Worktree: WorktreeNone, Hold: NotHeld}},
		{name: "an open that said nothing", operation: Open, act: func(*Timer) {}, outcome: AlreadyOpen,
			want: Timing{Operation: Open, Outcome: AlreadyOpen, Worktree: WorktreeNone, Hold: NotHeld}},
		{name: "the last word on the name stands", operation: Create, act: func(t *Timer) { t.NamedFrom(NameGiven); t.NamedFrom(NamedByModel) }, outcome: Failed,
			want: Timing{Operation: Create, Outcome: Failed, Naming: NamedByModel, Worktree: WorktreeNone, Hold: NotHeld}},
		{name: "the last word on the worktree stands", operation: Create, outcome: OK,
			act:  func(t *Timer) { t.Worktree(WorktreeMade); t.Worktree(WorktreeTaken) },
			want: Timing{Operation: Create, Outcome: OK, Naming: NameNone, Worktree: WorktreeTaken, Hold: NotHeld}},
		{name: "the last hold names it", operation: Create, outcome: Refused,
			act:  func(t *Timer) { t.HeldFor(HeldForRequester); t.HeldFor(HeldForNetwork) },
			want: Timing{Operation: Create, Outcome: Refused, Naming: NameNone, Worktree: WorktreeNone, Hold: HeldForNetwork}},
		{name: "a held create starts over with no worktree", operation: Create, outcome: Failed,
			act:  func(t *Timer) { t.Worktree(WorktreeMade); t.HeldFor(HeldForNetwork) },
			want: Timing{Operation: Create, Outcome: Failed, Naming: NameNone, Worktree: WorktreeNone, Hold: HeldForNetwork}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			timer := Begin(tt.operation, newClock(t).Now)
			tt.act(timer)

			// Act.
			got := timer.End(tt.outcome)

			// Assert.
			tt.want.Steps = []Taken{{Step: Other}}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("timing = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestEveryOperationsOwnStepsCanBeEntered(t *testing.T) {
	for operation, own := range steps {
		t.Run(string(operation), func(t *testing.T) {
			// Arrange.
			timer := Begin(operation, newClock(t).Now)

			// Act.
			for _, step := range own {
				timer.Enter(step)
			}

			// Assert.
			if got := timer.End(OK); len(got.Steps) != len(own) {
				t.Fatalf("steps = %v, want each of %v once", got.Steps, own)
			}
		})
	}
}

func TestATimerPanicsOnWhatNoTimingCanHold(t *testing.T) {
	tests := []struct {
		name string
		act  func(c *clocktest.Fake)
		want string
	}{
		{"an unknown operation", func(c *clocktest.Fake) { Begin("purge", c.Now) }, `"purge" is no operation`},
		{"another operation's step", func(c *clocktest.Fake) { Begin(Open, c.Now).Enter(Naming) }, `open has no step "naming"`},
		{"the total as a step", func(c *clocktest.Fake) { Begin(Create, c.Now).Enter(Total) }, `create has no step "total"`},
		{"a second end", func(c *clocktest.Fake) { timer := Begin(Create, c.Now); timer.End(OK); timer.End(OK) }, "the create was already ended"},
		{"a step after the end", func(c *clocktest.Fake) { timer := Begin(Open, c.Now); timer.End(OK); timer.Enter(Checking) }, "the open was already ended"},
		{"a clock that ran backward", func(c *clocktest.Fake) {
			// The shared fake never runs backward, so the second instant is
			// said by hand.
			at := []time.Time{c.Now(), c.Now().Add(-time.Second)}
			timer := Begin(Create, func() (now time.Time) { now, at = at[0], at[1:]; return now })
			timer.End(OK)
		}, "create step other took -1s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Assert.
			defer func() {
				said, _ := recover().(string)
				if !strings.Contains(said, tt.want) {
					t.Fatalf("panic = %q, want one saying %q", said, tt.want)
				}
			}()

			// Act.
			tt.act(newClock(t))
		})
	}
}
