package measure

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
)

// A RECORDED CATCHER THAT DOES NOT CATCH THE FAULT AGAIN ALONE STANDS FOR
// NOTHING: the test that does is found and kept, though the search for
// killers, which ends at its first, never named it.
func TestChooseProvesEveryCaughtFault(t *testing.T) {
	cases := []struct {
		name string
		// does is under fault 1, which the search said TestA catches.
		does  map[string]behavior
		hung  bool // it said TestA hangs
		kept  string
		proof Proof
	}{
		{"the kept test passes alone", map[string]behavior{"TestB": fails}, false, "TestA TestB", Proof{Test: 1, Leaves: []string{"TestB"}}},
		{"the kept test only stalls", map[string]behavior{"TestA": hangs, "TestB": fails}, false, "TestA TestB", Proof{Test: 1, Leaves: []string{"TestB"}}},
		{"the kept test only met the fence", map[string]behavior{"TestA": refusals, "TestB": fails}, false, "TestA TestB", Proof{Test: 1, Leaves: []string{"TestB"}}},
		{"meeting the fence is all any test does", map[string]behavior{"TestA": refusals}, false, "TestA", Proof{Test: 0, Weak: true, Leaves: []string{"TestA"}}},
		{"a hang repeats", map[string]behavior{"TestA": hangs}, true, "TestA", Proof{Test: 0, Hang: true}},
		{"a hang that does not repeat gives way to a failure", map[string]behavior{"TestB": fails}, true, "TestA TestB", Proof{Test: 1, Hang: true, Leaves: []string{"TestB"}}},
		{"a hang stands before what only met the fence", map[string]behavior{"TestA": refusals, "TestB": hangs}, false, "TestA TestB", Proof{Test: 1, Hang: true}},
		{"a hang stands where the one failure was chance", map[string]behavior{"TestB": hangs}, false, "TestA TestB", Proof{Test: 1, Hang: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: TestA alone catches fault 2, so it is kept.
			b := &binary{does: map[string]map[string]behavior{"1": tc.does, "2": {"TestA": fails}}}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
			if x.Faults[1].Killers = []int{0}; tc.hung {
				x.Faults[0].Hung = []int{0}
			} else {
				x.Faults[0].Killers = []int{0}
			}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != tc.kept || f.Proof == nil || !reflect.DeepEqual(*f.Proof, tc.proof) || f.Unrepeated {
				t.Fatalf("keeps %q, fault %+v proved by %+v", x.kept(), f, f.Proof)
			}
			if back := x.Tests[1].PutBack; (back != "") != (tc.kept == "TestA TestB") || back != "" && back != x.Faults[0].Key() {
				t.Fatalf("put back for %q", back)
			}
		})
	}
}

// A CATCH NOTHING REPEATS IS NAMED, and a test that made it stays.
func TestChooseNamesACatchNothingRepeats(t *testing.T) {
	// Arrange: TestA is said to catch fault 1 and is kept, and TestB may have
	// been what ended that process.
	b := &binary{does: map[string]map[string]behavior{"2": {"TestA": fails}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
	x.Faults[0].Killers, x.Faults[1].Killers = []int{0}, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if got := digested(x); !strings.Contains(got, "1. `a.go:1:0:negate` in `f`, shared by 1: never caught twice\n") || !strings.Contains(got, "- Look at first: 1\n- 1: `a.go:2:0:negate` in `f` -> `TestA`\n") {
		t.Errorf("digest:\n%s", got)
	}
	if !x.Faults[0].Unrepeated || x.Faults[0].Proof != nil || x.kept() != "TestA" {
		t.Fatalf("keeps %q, fault %+v", x.kept(), x.Faults[0])
	}
}

func TestAHangCountsOnlyPastALongerBound(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": hangs}}}
	m, p, x := bench(t, b, 1, time.Second, "TestA")
	x.Faults[0].Hung = []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if want := hangPatience * (3*time.Second + StartSlack); len(b.bounds) != 1 || b.bounds[0] != want {
		t.Fatalf("the hang was confirmed under %v, want once under %s", b.bounds, want)
	}
}

// A FAULT CLEARED ONLY IN A GROUP is tried again against the tests that
// would go: another fault of the group may have hidden it.
func TestChooseTriesAGroupedFaultAgain(t *testing.T) {
	for name, grouped := range map[string]bool{"cleared in a group": true, "cleared alone": false} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": {"TestB": fails}, "2": {"TestA": fails}}}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
			x.Faults[0].Status, x.Faults[0].Grouped, x.Faults[1].Killers = Survived, grouped, []int{0}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			want := "TestA"
			if grouped {
				want = "TestA TestB"
			}
			if f := x.Faults[0]; x.kept() != want || (f.Status == Killed) != grouped || (f.Proof != nil) != grouped {
				t.Fatalf("keeps %q, fault %+v", x.kept(), f)
			}
		})
	}
}

// WHAT NO RUN LEARNT OF A TEST STAYS UNKNOWN when the fault is tried again
// against others: the test may be the one that catches it, by any of its rows.
func TestTheSecondLookForgetsNoTestThatNeverRan(t *testing.T) {
	// Arrange: fault 1 was cleared of B and C beside others, and nothing was
	// learnt of D.
	b := &binary{does: map[string]map[string]behavior{"2": {"TestA": fails}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	x.Faults[0].Status, x.Faults[0].Grouped, x.Faults[0].Unrun, x.Faults[1].Killers = Survived, true, []int{3}, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if f := x.Faults[0]; x.kept() != "TestA TestD" || !slices.Contains(b.runs, "1 TestB TestC") || !slices.Equal(f.Unrun, []int{3}) {
		t.Fatalf("keeps %q after runs %q, fault %+v", x.kept(), b.runs, f)
	}
}

func TestTheSecondLookKeepsWhatItFinds(t *testing.T) {
	cases := []struct {
		name   string
		does   map[string]behavior // under fault 1, cleared once in a group
		kept   string
		status Status
	}{
		{"a hang", map[string]behavior{"TestB": hangs}, "TestA TestB", Hung},
		{"a test the fault never let run", map[string]behavior{"TestB": crashes, "TestC": crashes, "TestD": crashes}, "TestA TestB TestE", Killed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": tc.does, "2": {"TestA": fails}}}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD", "TestE")
			x.Faults[0].Status, x.Faults[0].Grouped, x.Faults[1].Killers = Survived, true, []int{0}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != tc.kept || f.Status != tc.status || f.Grouped || f.Proof == nil || f.Proof.Test != 1 {
				t.Fatalf("keeps %q, fault %+v proved by %+v", x.kept(), f, f.Proof)
			}
		})
	}
}

// A TEST THAT NEVER RAN IS ASKED ALONE: others ended every process first.
func TestProveAsksAloneWhatNoAttemptReached(t *testing.T) {
	// Arrange: A is said to catch fault 1, and only E does.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": crowds, "TestC": crowds, "TestD": crowds, "TestE": fails}, "2": {"TestA": fails}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD", "TestE")
	x.Faults[0].Killers, x.Faults[1].Killers = []int{0}, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if f := x.Faults[0]; x.kept() != "TestA TestE" || f.Proof == nil || f.Proof.Test != 4 {
		t.Fatalf("keeps %q, fault %+v", x.kept(), f)
	}
}

// A CRASH IS NOT ALWAYS THE RUNNING TEST'S: the one before it, which passed,
// is asked alone before the fault is given up.
func TestProveAsksAloneWhatACrashHid(t *testing.T) {
	// Arrange: C was running when what B left behind ended the process, and in
	// any other process D is.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": haunts}, "2": {"TestA": fails}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	x.Faults[0].Killers, x.Faults[1].Killers = []int{2}, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if f := x.Faults[0]; x.kept() != "TestA TestB TestC" || f.Proof == nil || f.Proof.Test != 1 || f.Unrepeated {
		t.Fatalf("keeps %q, fault %+v proved by %+v", x.kept(), f, f.Proof)
	}
}

// ONE FAILURE IS NO PROOF, load's least of all: a test nobody saw catch the
// fault must do so twice.
func TestAHiddenTestThatFailsOnceProvesNothing(t *testing.T) {
	// Arrange: fault 1 ends the process beside others, whoever runs, and B
	// fails alone the first time only.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": fails, "TestC": crowds}, "2": {"TestA": fails}}, lasts: map[string]int{"1 TestB": 2}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC")
	x.Faults[0].Killers, x.Faults[1].Killers = []int{0}, []int{0}
	c := newChoice(m, p, x, []bool{true, false, false})

	// Act
	found, err := c.askHidden(context.Background(), &x.Faults[0], map[int]bool{1: true, 2: true}, true)

	// Assert
	if found != nil || err != nil || c.slips[1] != 1 || !c.keep[1] || !c.keep[2] {
		t.Fatalf("proved by %+v (%v), slips %v, runs %q", found, err, c.slips, b.runs)
	}
}

// WHERE A WEAK PROOF STANDS, tests that pass together are not asked alone.
func TestHiddenTestsThatPassTogetherLeaveAWeakProofBe(t *testing.T) {
	// Arrange
	b := &binary{}
	m, p, x := bench(t, b, 1, time.Millisecond, "TestA", "TestB")
	c := newChoice(m, p, x, []bool{true, false})

	// Act
	found, err := c.askHidden(context.Background(), &x.Faults[0], map[int]bool{0: true, 1: true}, true)

	// Assert
	if want := []string{"1 TestA TestB"}; found != nil || err != nil || !slices.Equal(b.runs, want) {
		t.Fatalf("proved by %+v (%v) in runs %q, want %q", found, err, b.runs, want)
	}
}

// TESTS THAT CATCH A FAULT ONLY TOGETHER ALL STAY.
func TestProveKeepsWhatFailsOnlyTogether(t *testing.T) {
	for name, does := range map[string]map[string]behavior{
		"one ends the process beside another": {"TestB": strays},
		"one fails after another":             {"TestD": follows},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: C was blamed for it.
			b := &binary{does: map[string]map[string]behavior{"1": does, "2": {"TestA": fails}}}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
			x.Faults[0].Killers, x.Faults[1].Killers = []int{2}, []int{0}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != "TestA TestB TestC TestD" || !f.Unrepeated || f.Proof != nil {
				t.Fatalf("keeps %q, fault %+v", x.kept(), f)
			}
		})
	}
}

// blind makes no test of p reach the last of its faults.
func blind(p *Pack, faults int) {
	for _, c := range p.Tests {
		c.Reached, c.Changed = redundancy.NewIndexSet(faults), redundancy.NewIndexSet(faults)
		for f := range faults - 1 {
			c.Reached.Add(f)
			c.Changed.Add(f)
		}
	}
}

// A TEST THAT FAILS WHATEVER IS BROKEN PROVES NOTHING, though it repeats.
func TestAProverFailingWithNothingItReachesBrokenStandsForNothing(t *testing.T) {
	// Arrange: B catches fault 1 as well as A does, and nobody else fault 2.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestA": fails}, "3": {"TestA": fails}}}
	m, p, x := bench(t, b, 3, time.Millisecond, "TestA", "TestB")
	blind(p, 3)
	x.Faults[0].Killers, x.Faults[1].Killers = []int{0, 1}, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if x.kept() != "TestA TestB" || !strings.Contains(x.Tests[0].Pinned, "fails at times") || x.Tests[1].Pinned != "" {
		t.Fatalf("tests %+v", x.Tests)
	}
	if f, g := x.Faults[0], x.Faults[1]; f.Proof == nil || f.Proof.Test != 1 || g.Proof != nil || !g.Unrepeated {
		t.Fatalf("faults %+v and %+v", f, g)
	}
}

// A TEST WHOSE CATCHES DID NOT ALL REPEAT must repeat those it is left with.
func TestAnUnsteadyProverMustCatchEveryTime(t *testing.T) {
	// Arrange: A was seen to fail under all three, passes under the first two
	// since, and under the third after its proof and one repeat.
	all := map[string]behavior{"TestA": fails, "TestB": fails}
	b := &binary{does: map[string]map[string]behavior{"1": all, "2": all, "3": all}, lasts: map[string]int{"1 TestA": 0, "2 TestA": 0, "3 TestA": 2}}
	m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB")
	blind(p, 4)
	for i := range 3 {
		x.Faults[i].Killers = []int{0}
	}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	for _, f := range x.Faults[:3] {
		if f.Proof == nil || f.Proof.Test != 1 {
			t.Errorf("fault %+v proved by %+v, want by TestB", f, f.Proof)
		}
	}
	if x.kept() != "TestA TestB" {
		t.Errorf("keeps %q", x.kept())
	}
}

func TestChooseSaysWhatFailed(t *testing.T) {
	// Arrange
	m, p, x := bench(t, &binary{}, 1, time.Millisecond, "TestA")
	x.Faults[0].Killers = []int{0}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := m.Choose(ctx, p, x)

	// Assert
	if err == nil {
		t.Fatal("an interrupted proof is no choice")
	}
}
