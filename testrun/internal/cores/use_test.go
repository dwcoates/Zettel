package cores

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestUseOf(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	at := func(seconds float64) time.Time { return t0.Add(time.Duration(seconds * float64(time.Second))) }
	// read is one read of a governor that is off, at the second it was made.
	read := func(second, budget, tests float64) JournalEntry {
		return JournalEntry{At: at(second), Kind: EntryDecided, Cause: CauseTick, HostCores: 10, TestsCores: tests, Limits: "off", BudgetCores: budget}
	}
	// missed is e with the cores no read saw.
	missed := func(e JournalEntry, unseen float64) JournalEntry {
		e.UnseenCores = unseen
		return e
	}
	governed := func(second, target, tests float64) JournalEntry {
		return JournalEntry{At: at(second), Kind: EntryDecided, Cause: CauseTick, HostCores: 10, TestsCores: tests, Limits: "base", TargetCores: target}
	}
	cases := []struct {
		name     string
		journal  []JournalEntry
		from, to float64
		// now is the budget in force as the journal is read.
		now   float64
		known time.Duration
		// budget, tests and underHalf are the averages wanted.
		budget, tests, underHalf float64
	}{
		{name: "each read stands until the next", journal: []JournalEntry{read(0, 12, 12), read(1, 12, 0), read(3, 12, 9)}, to: 4,
			known: 4 * time.Second, budget: 12, tests: (12 + 0 + 0 + 9) / 4.0, underHalf: 0.5},
		{name: "a budget that changed is averaged by its time", journal: []JournalEntry{read(0, 12, 6), read(1, 6, 6)}, to: 2,
			known: 2 * time.Second, budget: 9, tests: 6},
		{name: "exactly half is not under it", journal: []JournalEntry{read(0, 12, 6)}, to: 1, known: time.Second, budget: 12, tests: 6},
		{name: "the governor's own target while it is on", journal: []JournalEntry{governed(0, 5.6, 2)}, to: 1, known: time.Second, budget: 5.6, tests: 2, underHalf: 1},
		{name: "a read from before the part counts inside it alone", journal: []JournalEntry{read(0, 12, 3), read(2, 12, 9)}, from: 1, to: 3,
			known: 2 * time.Second, budget: 12, tests: 6, underHalf: 0.5},
		{name: "a missing read is not known, past what a read stands for", journal: []JournalEntry{read(0, 12, 12), read(10, 12, 0)}, to: 10,
			known: standsFor, budget: 12, tests: 12},
		{name: "a read of no budget is held to the one in force now", journal: []JournalEntry{read(0, 0, 3), read(1, 8, 8)}, to: 2, now: 12,
			known: 2 * time.Second, budget: 10, tests: 5.5, underHalf: 0.5},
		{name: "a governor that is on keeps its own target", journal: []JournalEntry{governed(0, 5.6, 4)}, to: 1, now: 12, known: time.Second, budget: 5.6, tests: 4},
		{name: "a decision on a wake, a first read of nothing and a read of no budget with none in force say nothing", to: 3, journal: []JournalEntry{
			{At: at(0), Kind: EntryDecided, Cause: CauseTick, Limits: "off", BudgetCores: 12},
			{At: at(1), Kind: EntryDecided, Cause: CauseWake, HostCores: 9, TestsCores: 9, Limits: "off", BudgetCores: 12},
			{At: at(2), Kind: EntryDecided, Cause: CauseTick, HostCores: 9, TestsCores: 9, Limits: "off"},
			{At: at(2), Kind: EntryAdmitted},
		}},
		{name: "what no read saw was used too", journal: []JournalEntry{missed(read(0, 12, 1), 6), missed(read(1, 12, 1), 2)}, to: 2,
			known: 2 * time.Second, budget: 12, tests: 5, underHalf: 0.5},
		{name: "an empty journal says nothing", to: 5},
		{name: "a part that took no time says nothing", journal: []JournalEntry{read(0, 12, 12)}, from: 1, to: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := UseOf(tc.journal, Span{From: at(tc.from), To: at(tc.to)}, tc.now)

			// Assert
			near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
			if got.Known != tc.known || !near(got.Budget, tc.budget) || !near(got.Tests, tc.tests) || !near(got.UnderHalf, tc.underHalf) {
				t.Fatalf("UseOf = %+v; want %s known at %v of %v cores, %v under half", got, tc.known, tc.tests, tc.budget, tc.underHalf)
			}
		})
	}
}

func TestUseSaid(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	span := Span{From: t0, To: t0.Add(41500 * time.Millisecond)}
	cases := []struct {
		name string
		use  Use
		want string
	}{
		{"a part the journal tells", Use{Span: span, Known: time.Second, Budget: 12, Tests: 9.96, UnderHalf: 0.034}, "41.5s at 10.0 of 12.0 cores, 3% of it under half"},
		{"a part it does not", Use{Span: span}, "41.5s, the tests' cores not known"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := tc.use.Said()

			// Assert
			if got != tc.want {
				t.Fatalf("Said() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHostUsesReadsEverySpanFromTheHostsJournal(t *testing.T) {
	// Arrange
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	h := seatHost(t, 2, 19, 4242, &recLog{})
	writeJournal(t, h.Pool.Dir, "1-1", line(t, JournalEntry{At: t0, Kind: EntryDecided, Cause: CauseTick, HostCores: 9, TestsCores: 8, Limits: "off", BudgetCores: 12}))

	// Act
	uses, err := h.Uses(Span{From: t0, To: t0.Add(time.Second)}, Span{From: t0.Add(-time.Second), To: t0})

	// Assert
	if err != nil || len(uses) != 2 || uses[0].Budget != 12 || uses[0].Tests != 8 || uses[1].Known != 0 {
		t.Fatalf("Uses = %+v, %v; want 8 of 12 cores, then nothing known", uses, err)
	}
}

func TestHostUsesFailsOnAnUnreadableJournal(t *testing.T) {
	// Arrange
	h := seatHost(t, 2, 19, 4242, &recLog{})
	writeJournal(t, h.Pool.Dir, "1-1", "not json\n")

	// Act
	_, err := h.Uses(Span{})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "holds an unreadable line") {
		t.Fatalf("Uses = %v; want the journal's failure", err)
	}
}

func TestHostUsesHoldsAReadOfNoBudgetToTheOneInForce(t *testing.T) {
	broken := errors.New("the switch cannot be read")
	t0 := time.Date(2026, 12, 26, 2, 16, 0, 0, time.UTC)
	cases := []struct {
		name    string
		stated  float64
		inForce func() (InForce, error)
		// want is the use said, or the failure.
		want string
	}{
		{"the budget in force", 0, func() (InForce, error) { return InForce{Budget: 12}, nil }, "1.0s at 3.0 of 12.0 cores, 100% of it under half"},
		{"the governor turned on since", 0, governed, "1.0s, the tests' cores not known"},
		{"what is in force cannot be read", 0, func() (InForce, error) { return InForce{}, broken }, "the budget of a journal entry that states none: the switch cannot be read"},
		{"no entry needs what cannot be read", 8, func() (InForce, error) { return InForce{}, broken }, "1.0s at 3.0 of 8.0 cores, 100% of it under half"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a run of a testrun older than the budget states none.
			h := seatHost(t, 2, 19, 4242, &recLog{})
			h.InForce = tc.inForce
			writeJournal(t, h.Pool.Dir, "1-1", line(t, JournalEntry{At: t0, Kind: EntryDecided, Cause: CauseTick, HostCores: 9, TestsCores: 3, Limits: "off", BudgetCores: tc.stated}))

			// Act
			uses, err := h.Uses(Span{From: t0, To: t0.Add(time.Second)})

			// Assert
			var got string
			switch {
			case err != nil:
				got = err.Error()
			case len(uses) == 1:
				got = uses[0].Said()
			}
			if got != tc.want {
				t.Fatalf("Uses = %q, want %q", got, tc.want)
			}
		})
	}
}
