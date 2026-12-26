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

// A FAULT ONLY SEVERAL KEPT TESTS CATCH, in one process, brings nobody back:
// that process fails the merge gate. Whatever leaves it in doubt whether it
// would, brings back all who may have caught it.
func TestTheKeptTestsTogetherProveAFault(t *testing.T) {
	loop := map[string]behavior{"TestA": jams, "TestB": jams, "TestC": jams, "TestD": jams, "TestE": jams}
	cases := []struct {
		name  string
		does  map[string]behavior // under fault 1
		seen  []int               // tests that failed under it, none for a hang of A
		edit  func(b *binary)
		all   bool // every fault is reached
		kept  string
		proof *Proof
	}{
		{"they hang", loop, nil, nil, false, "TestA TestB", &Proof{Test: several, Together: []int{0, 1}, Hang: true, Leaves: []string{"TestA"}}},
		{"one fails after the other", map[string]behavior{"TestB": follows, "TestD": follows}, []int{0}, nil, false, "TestA TestB", &Proof{Test: several, Together: []int{0, 1}, Leaves: []string{"TestB"}}},
		{"one ends the process", map[string]behavior{"TestA": strays}, []int{0}, nil, false, "TestA TestB", &Proof{Test: several, Together: []int{0, 1}}},
		{"they do so whatever is broken", loop, nil, func(b *binary) { b.does["4"] = map[string]behavior{"TestA": jams} }, false, "TestA TestB TestC TestD TestE", nil},
		{"they never start with nothing broken", loop, nil, func(b *binary) { b.does["4"] = map[string]behavior{"TestA": vanishes} }, false, "TestA TestB TestC TestD TestE", nil},
		{"nothing can show whether they do", loop, nil, nil, true, "TestA TestB TestC TestD TestE", nil},
		// A runs under it once alone, then twice beside B.
		{"they do so once", map[string]behavior{"TestA": jams, "TestC": strays}, nil, func(b *binary) { b.lasts = map[string]int{"1 TestA": 2, "1 TestC": 1} }, false, "TestA TestB TestC TestD TestE", nil},
		{"they hang, where some test fails", loop, []int{0}, nil, false, "TestA TestB TestC TestD TestE", nil},
		{"they do so only beside one that would go", map[string]behavior{"TestE": jams}, nil, nil, false, "TestA TestB TestE", &Proof{Test: several, Together: []int{0, 1, 4}, Hang: true, Leaves: []string{"TestE"}}},
		{"the fence refused them something", loop, nil, func(b *binary) { b.refused = "1" }, false, "TestA TestB TestC TestD TestE", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: A and B are kept, each for a fault of its own.
			b := &binary{does: map[string]map[string]behavior{"1": tc.does, "2": {"TestA": fails}, "3": {"TestB": fails}}}
			if tc.edit != nil {
				tc.edit(b)
			}
			m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB", "TestC", "TestD", "TestE")
			if !tc.all {
				blind(p, 4)
			}
			if x.Faults[0].Killers = tc.seen; tc.seen == nil {
				x.Faults[0].Hung = []int{0}
			}
			x.Faults[1].Killers, x.Faults[2].Killers = []int{0}, []int{1}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != tc.kept || !reflect.DeepEqual(f.Proof, tc.proof) || f.Unrepeated != (tc.proof == nil) {
				t.Fatalf("keeps %q, fault %+v proved by %+v after %q", x.kept(), f, f.Proof, b.runs)
			}
		})
	}
}

// THE KEPT TESTS ARE ASKED TOGETHER ONCE NONE IS STILL TO COME BACK for a fault
// it catches alone.
func TestTheKeptTestsAreAskedTogetherLast(t *testing.T) {
	// Arrange: fault 1 needs A and B, and B is back only for fault 2, which A
	// was said to catch.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}, "2": {"TestB": fails}, "3": {"TestA": fails}}}
	m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB", "TestC")
	blind(p, 4)
	for i := range 3 {
		x.Faults[i].Killers = []int{0}
	}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if f := x.Faults[0]; x.kept() != "TestA TestB" || f.Proof == nil || !slices.Equal(f.Proof.Together, []int{0, 1}) {
		t.Fatalf("keeps %q, fault %+v proved by %+v after %q", x.kept(), f, f.Proof, b.runs)
	}
}

// A PROOF BY SEVERAL FALLS WITH ANY OF THEM, and is sought again without it.
func TestAProofBySeveralFallsWithOneOfThem(t *testing.T) {
	// Arrange: B fails after A, and C whatever is broken.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}, "4": {"TestC": fails}}}
	m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB", "TestC")
	blind(p, 4)
	x.Faults[0].Killers, x.Faults[0].Proof = []int{1}, &Proof{Test: several, Together: []int{0, 1, 2}}
	c := newChoice(m, p, x, []bool{true, true, true})

	// Act
	err := c.steady(context.Background())

	// Assert
	if f := x.Faults[0]; err != nil || f.Proof == nil || !slices.Equal(f.Proof.Together, []int{0, 1}) || x.Tests[2].Pinned == "" {
		t.Fatalf("proved by %+v (%v) after %q", f.Proof, err, b.runs)
	}
}

// WHAT ONE LOOK SUSPECTED, the next does not forget: a proof made in between
// may fall.
func TestAVoidedProofBringsBackItsSuspects(t *testing.T) {
	// Arrange: an earlier look found that C may fail fault 1 beside others, and
	// A and B then proved it, of which B fails whatever is broken.
	b := &binary{does: map[string]map[string]behavior{"4": {"TestB": fails}}}
	m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	blind(p, 4)
	x.Faults[0].Killers, x.Faults[0].Proof = []int{0}, &Proof{Test: several, Together: []int{0, 1}}
	c := newChoice(m, p, x, []bool{true, true, false, false})
	c.mayFail(1, []int{2})

	// Act
	err := c.steady(context.Background())

	// Assert
	if f := x.Faults[0]; err != nil || f.Proof != nil || !f.Unrepeated || !c.keep[2] || c.keep[3] || !c.suspects[2] {
		t.Fatalf("fault %+v proved by %+v (%v), keeping %v", f, f.Proof, err, c.keep)
	}
}

// PROVE NOTES WHOM A GROUP HID though it finds a proof.
func TestProveNotesItsSuspectsBesideAProof(t *testing.T) {
	// Arrange: beside each other B and C end the process, and D fails alone.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": crowds, "TestD": fails}}}
	m, p, x := bench(t, b, 1, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	x.Faults[0].Killers = []int{0}
	c := newChoice(m, p, x, []bool{true, false, false, false})

	// Act
	proved, err := c.prove(context.Background(), &x.Faults[0])

	// Assert
	if err != nil || !proved || x.Faults[0].Proof.Test != 3 || !c.beside[1][2] {
		t.Fatalf("proved %t (%v) by %+v, beside %v", proved, err, x.Faults[0].Proof, c.beside)
	}
}

// A GROUP THAT ONCE FELL WITH NOTHING BROKEN proves nothing again, nor does one
// that holds it, and what it proved is void.
func TestAGroupThatFallsAnywayProvesNothing(t *testing.T) {
	// Arrange: A and B fall by fault 1, and by nothing the first time asked.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows, "TestC": follows}, "3": {"TestB": follows}}, lasts: map[string]int{"3 TestB": 1}}
	m, p, x := bench(t, b, 3, time.Millisecond, "TestA", "TestB", "TestC")
	blind(p, 3)
	c := newChoice(m, p, x, []bool{true, true, true})
	f, g := &x.Faults[0], &x.Faults[1]
	f.Killers, g.Killers, g.Proof = []int{1}, []int{1}, &Proof{Test: several, Together: []int{0, 1}}

	// Act
	first, falls, err := c.jointly(context.Background(), p, f, []int{0, 1}, 2)
	later, _, laterErr := c.jointly(context.Background(), p, f, []int{0, 1, 2}, 2)
	other, _, otherErr := c.jointly(context.Background(), p, f, []int{1, 2}, 2)

	// Assert
	if err != nil || laterErr != nil || otherErr != nil || first != nil || falls != 2 || later != nil || other == nil {
		t.Fatalf("proved by %+v, %+v and %+v (%v, %v, %v)", first, later, other, err, laterErr, otherErr)
	}
	if c.stands(g) {
		t.Error("what the group proved still stands")
	}
}

// WHAT A PROOF WAS BARRED FROM is not proved so again, or steady never ends.
func TestABarredProofIsNotSoughtAgain(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
	blind(p, 2)
	c := newChoice(m, p, x, []bool{true, true})
	c.barred[catch{1, several}] = true

	// Act
	proof, falls, err := c.jointly(context.Background(), p, &x.Faults[0], []int{0, 1}, 2)

	// Assert
	if proof != nil || falls != 0 || err != nil || len(b.runs) != 0 {
		t.Fatalf("proved by %+v (%v) after %q", proof, err, b.runs)
	}
}

// TESTS THE KEPT ONES SHARE A FALL WITH come back a few at most, and all of
// them where that few do not do.
func TestWideningGivesUp(t *testing.T) {
	// Arrange: the process ends only where every test of it runs.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestG": throngs}}}
	names := []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG"}
	m, p, x := bench(t, b, 2, time.Millisecond, names...)
	blind(p, 2)
	b.throng = len(names)
	x.Faults[0].Killers = []int{0}
	c := newChoice(m, p, x, []bool{true, false, false, false, false, false, false})

	// Act
	err := c.proveEach(context.Background(), []int{0}, "x")

	// Assert
	if f := x.Faults[0]; err != nil || f.Proof != nil || !f.Unrepeated || slices.Contains(c.keep, false) {
		t.Fatalf("fault %+v proved by %+v (%v), keeping %v", f, f.Proof, err, c.keep)
	}
}

// ONE STALL IS LIKE ANOTHER only where both stand still: what a fault slows is
// elsewhere at twice the bound.
func TestAProofBySeveralIsShownAgain(t *testing.T) {
	stall := func(at ...string) Ending { return Ending{Exit: 2, Stalled: true, TimedOut: at, Left: at} }
	cases := []struct {
		name         string
		killed       bool // some test failed under the fault
		first, later Ending
		proves, same bool
	}{
		{"a failure and another", true, Ending{Exit: 1, Failed: map[string][]string{"TestA": {"TestA"}}}, Ending{Exit: 1, Failed: map[string][]string{"TestB": {"TestB"}}}, true, true},
		{"a crash and a stall", true, Ending{Exit: 2}, stall("TestA"), true, false},
		{"a stall at one test", false, stall("TestA"), stall("TestB", "TestA"), true, true},
		{"a stall further on", false, stall("TestA"), stall("TestB"), true, false},
		{"a stall, then none", false, stall("TestA"), Ending{}, true, false},
		{"a stall, then a failure", false, stall("TestA"), Ending{Exit: 1}, true, true},
		{"a stall past the last test", false, stall(), stall(), true, true},
		{"a stall that got past the last test", false, stall("TestA"), stall(), true, false},
		{"a stall that names no test", false, Ending{Stalled: true, Left: []string{"TestB"}, Current: "TestB"}, Ending{Stalled: true, Left: []string{"TestC"}, Current: "TestC"}, true, false},
		{"a stall where some test fails", true, stall("TestA"), stall("TestA"), false, false},
		{"a pass", false, Ending{}, Ending{}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := &FaultResult{}
			if tc.killed {
				f.Killers = []int{0}
			}

			// Act
			proof := newProof(f, []int{0, 1}, tc.first)

			// Assert
			if (proof != nil) != tc.proves || proof != nil && proof.again(tc.later) != tc.same {
				t.Fatalf("proved by %+v", proof)
			}
		})
	}
}

// SEVERAL ARE GIVEN LONGER THE SECOND TIME, by twice.
func TestSeveralAreRunUnderALongerBoundEachTime(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": jams}}}
	m, p, x := bench(t, b, 2, time.Second, "TestA", "TestB")
	blind(p, 2)
	c := newChoice(m, p, x, []bool{true, true})

	// Act
	proof, _, err := c.jointly(context.Background(), p, &x.Faults[0], []int{0, 1}, 2)

	// Assert
	once := hangPatience * (6*time.Second + StartSlack)
	if want := []time.Duration{once, once, 2 * once, once}; proof == nil || err != nil || !slices.Equal(b.bounds, want) {
		t.Fatalf("proved by %+v (%v) under %v, want %v", proof, err, b.bounds, want)
	}
}

// NO REPEAT COUNTS WHERE THE FENCE REFUSED IT something.
func TestARefusedRepeatBarsSeveral(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}}, refused: "1"}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
	c := newChoice(m, p, x, []bool{true, true})
	x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}}

	// Act
	err := c.repeat(context.Background(), &x.Faults[0])

	// Assert
	if err != nil || !c.barred[catch{1, several}] {
		t.Fatalf("(%v) barred %v", err, c.barred)
	}
}

// SEVERAL OF WHICH ONE IS UNSTEADY must catch the fault every time.
func TestAnUnsteadyTestsCompanyMustCatchEveryTime(t *testing.T) {
	// Arrange: beside A, B fails twice more and then no longer.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}}, lasts: map[string]int{"1 TestB": 2}}
	m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB")
	blind(p, 4)
	x.Faults[0].Killers, x.Faults[0].Proof = []int{1}, &Proof{Test: several, Together: []int{0, 1}}
	c := newChoice(m, p, x, []bool{true, true})
	c.slips[1] = maxSlips

	// Act
	err := c.steady(context.Background())

	// Assert
	if f := x.Faults[0]; err != nil || f.Proof != nil || !f.Unrepeated || !c.barred[catch{1, several}] {
		t.Fatalf("fault %+v proved by %+v (%v) after %q", f, f.Proof, err, b.runs)
	}
}

func TestTestsThatCannotRunTogetherEndTheMeasurement(t *testing.T) {
	proof := func(c *choice, p *Pack, f *FaultResult) error {
		_, _, err := c.jointly(context.Background(), p, f, []int{0, 1}, 2)
		return err
	}
	for name, tc := range map[string]struct {
		cut  int
		hung string // the test that hangs beside another
		do   func(c *choice, p *Pack, f *FaultResult) error
	}{
		"with nothing broken":    {1, "TestA", proof},
		"to catch it":            {2, "TestA", proof},
		"beside one that goes":   {1, "TestD", func(c *choice, _ *Pack, f *FaultResult) error { return c.widen(context.Background(), f) }},
		"to catch it once again": {1, "TestA", func(c *choice, _ *Pack, f *FaultResult) error { return c.repeat(context.Background(), f) }},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": {tc.hung: jams}}, cut: tc.cut}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
			blind(p, 2)
			x.Faults[0].Proof = &Proof{Test: several, Together: []int{0, 1}, Hang: true, Leaves: []string{"TestA"}}

			// Act
			err := tc.do(newChoice(m, p, x, []bool{true, true, false, false}), p, &x.Faults[0])

			// Assert
			if err == nil || err.Error() != "cut" {
				t.Fatalf("ended with %v after %q", err, b.runs)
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
