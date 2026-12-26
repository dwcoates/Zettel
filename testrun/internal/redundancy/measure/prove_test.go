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
		{"they hang, where one was once seen to fail", loop, []int{0}, nil, false, "TestA TestB", &Proof{Test: several, Together: []int{0, 1}, Hang: true, Leaves: []string{"TestA"}}},
		// Nobody catches it, so whom a stall hid is suspected of nothing.
		{"every one is slow, and all pass in the time several have", map[string]behavior{"TestA": drags, "TestB": drags, "TestC": drags, "TestD": drags, "TestE": drags}, nil, nil, false, "TestA TestB", nil},
		{"so they do, where one was once seen to fail", map[string]behavior{"TestA": drags, "TestC": drags}, []int{0}, nil, false, "TestA TestB TestC TestD TestE", nil},
		// E fails after D, in the second run of both, and never again.
		{"so they do, where one was seen to fail beside another", map[string]behavior{"TestA": drags, "TestB": drags, "TestC": drags, "TestE": follows}, nil, func(b *binary) { b.lasts = map[string]int{"1 TestE": 2} }, false, "TestA TestB TestC TestD TestE", nil},
		{"so they do, where the first time they stood still", map[string]behavior{"TestA": drags, "TestB": drags, "TestC": drags, "TestD": drags, "TestE": drags}, nil, func(b *binary) { b.still = true }, false, "TestA TestB TestC TestD TestE", nil},
		// D's sixth run is the second beside all the others.
		{"they do so at times, beside one that would go", map[string]behavior{"TestD": follows}, []int{0}, func(b *binary) { b.spared = map[string]int{"1 TestD": 6} }, false, "TestA TestB TestD", &Proof{Test: several, Together: []int{0, 1, 3}, Leaves: []string{"TestD"}}},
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

// A GROUP THAT DOES NOT CATCH A FAULT EVERY TIME is not asked for it again, or
// steady never ends, but a larger one is: it may, with a test that would go.
func TestAnUnsureGroupMakesWayForALargerOne(t *testing.T) {
	// Arrange: C fails after any other, and A and B were seen to at times.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestC": follows}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	blind(p, 2)
	x.Faults[0].Killers = []int{0}
	c := newChoice(m, p, x, []bool{true, true, false, false})
	c.bar(1, []int{0, 1})

	// Act
	err := c.proveEach(context.Background(), []int{0}, "x")

	// Assert
	if f := x.Faults[0]; err != nil || f.Proof == nil || !slices.Equal(f.Proof.Together, []int{0, 1, 2}) || c.keep[3] || slices.Contains(b.runs, "1 TestA TestB") {
		t.Fatalf("proved by %+v (%v), keeping %v after %q", f.Proof, err, c.keep, b.runs)
	}
}

// KEPT TESTS SEEN TO FALL WITH NO PROOF are suspects, whose rows all stay.
func TestAGroupThatProvesNothingIsSuspected(t *testing.T) {
	// Arrange: every fault is reached, so nothing shows that they pass else.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}}}
	m, p, x := bench(t, b, 1, time.Millisecond, "TestA", "TestB")
	x.Faults[0].Killers = []int{1}
	c := newChoice(m, p, x, []bool{true, true})

	// Act
	err := c.proveEach(context.Background(), []int{0}, "x")

	// Assert
	if f := x.Faults[0]; err != nil || f.Proof != nil || !c.suspects[0] || !c.suspects[1] {
		t.Fatalf("proved by %+v (%v), suspecting %v", f.Proof, err, c.suspects)
	}
}

// TESTS THE KEPT ONES SHARE A FALL WITH come back a few at most, and all of
// them where that few do not do.
func TestWidening(t *testing.T) {
	for _, tc := range []struct {
		name   string
		throng int // how many must run for G to end the process
		kept   []bool
		proof  []int
	}{
		{"two do", 3, []bool{true, true, false, false, false, false, true}, []int{0, 1, 6}},
		{"it takes them all", 7, []bool{true, true, true, true, true, true, true}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": {"TestG": throngs}}, throng: tc.throng}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG")
			blind(p, 2)
			x.Faults[0].Killers = []int{0}
			c := newChoice(m, p, x, []bool{true, false, false, false, false, false, false})

			// Act
			err := c.proveEach(context.Background(), []int{0}, "x")

			// Assert
			f := x.Faults[0]
			if err != nil || !slices.Equal(c.keep, tc.kept) || (f.Proof != nil) != (tc.proof != nil) || f.Unrepeated != (tc.proof == nil) {
				t.Fatalf("fault %+v proved by %+v (%v), keeping %v", f, f.Proof, err, c.keep)
			}
			if f.Proof != nil && !slices.Equal(f.Proof.Together, tc.proof) {
				t.Fatalf("proved by %+v, want %v", f.Proof, tc.proof)
			}
			// Whoever shared the fall is remembered, should the proof fall.
			if len(c.beside[1]) != 7 {
				t.Errorf("suspects %v", c.beside[1])
			}
		})
	}
}

// A STALL OF SEVERAL COUNTS ONLY PAST TogetherBound, after the first time.
func TestSeveralHaveLongToEnd(t *testing.T) {
	// Arrange
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": jams}}}
	m, p, x := bench(t, b, 2, time.Second, "TestA", "TestB")
	blind(p, 2)
	c := newChoice(m, p, x, []bool{true, true})

	// Act
	proof, _, err := c.jointly(context.Background(), p, &x.Faults[0], []int{0, 1}, 2)

	// Assert
	once := hangPatience * (6*time.Second + StartSlack)
	if want := []time.Duration{once, once, TogetherBound, once}; proof == nil || err != nil || !slices.Equal(b.bounds, want) {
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
	if err != nil || !c.isUnsure(1, []int{0, 1}) {
		t.Fatalf("(%v) unsure %v", err, c.unsure)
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
	if f := x.Faults[0]; err != nil || f.Proof != nil || !f.Unrepeated || !c.isUnsure(1, []int{0, 1}) {
		t.Fatalf("fault %+v proved by %+v (%v) after %q", f, f.Proof, err, b.runs)
	}
}

// A TEST BARRED ALONE STILL COUNTS BESIDE OTHERS, which may be all it takes.
func TestABarredTestProvesBesideOthers(t *testing.T) {
	// Arrange: B fails after A, and was seen not to catch the fault alone.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": follows}}}
	m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
	blind(p, 2)
	f := &x.Faults[0]
	f.Killers = []int{1}
	c := newChoice(m, p, x, []bool{true, true})
	c.barred[catch{1, 1}] = true

	// Act
	err := c.proveEach(context.Background(), []int{0}, "x")

	// Assert
	if err != nil || f.Proof == nil || !slices.Equal(f.Proof.Together, []int{0, 1}) || !c.stands(f) {
		t.Fatalf("proved by %+v (%v) after %q", f.Proof, err, b.runs)
	}
}

// NOBODY IS FORGOTTEN where not all the tests that may fail it were asked
// together, or some of them once did.
func TestASlowFaultKeepsItsSuspectsInDoubt(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(c *choice)
		forgot bool
	}{
		"nothing in doubt":            {func(*choice) {}, true},
		"one left out as noisy":       {func(c *choice) { c.noisy[2] = true }, false},
		"a group that caught it once": {func(c *choice) { c.bar(1, []int{0, 1}) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": {"TestA": drags}}}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
			blind(p, 2)
			c := newChoice(m, p, x, []bool{true, true, false, false})
			c.mayFail(1, []int{3})
			tc.edit(c)

			// Act
			wider, err := c.together(context.Background(), &x.Faults[0])

			// Assert
			if err != nil || wider || c.hidden(1) == tc.forgot {
				t.Fatalf("wider %t (%v), suspecting %v after %q", wider, err, c.beside, b.runs)
			}
		})
	}
}

// A GROUP LEFT AT WORK that never ends is no slow one, though beside the rest it
// passes.
func TestASlowGroupMustEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		does   behavior // of C, beside D
		more   bool
		cut    int
		forgot bool
		asked  int
		err    string
	}{
		"it ends":                    {drags, false, 0, true, 1, ""},
		"it never does":              {jams, false, 0, false, 1, ""},
		"it ends too soon":           {strays, false, 0, false, 1, ""},
		"the fault did more already": {drags, true, 0, false, 1, ""},
		"it cannot run":              {drags, false, 1, false, 1, "cut"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: both groups were left at work, the smaller one twice.
			b := &binary{does: map[string]map[string]behavior{"1": {"TestC": tc.does}}}
			m, p, x := bench(t, b, 1, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
			for range 2 {
				p.Journal.note(1, []int{3, 2}, Ending{Stalled: true, busy: true})
			}
			p.Journal.note(1, []int{0, 1, 2, 3}, Ending{Stalled: true, busy: true})
			if tc.more {
				p.Journal.note(1, []int{0}, Ending{Exit: 1})
			}
			c := newChoice(m, p, x, []bool{true, true, false, false})
			c.mayFail(1, []int{2})
			if tc.cut > 0 {
				b.cut, b.runs = 1, []string{"an earlier one"}
			}

			// Act
			err := c.askGroups(context.Background(), &x.Faults[0], true)

			// Assert
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || !c.hidden(1) {
					t.Fatalf("ended with %v, want %s, suspecting %v", err, tc.err, c.beside)
				}
				return
			}
			if err != nil || c.hidden(1) == tc.forgot || b.asked["1 TestD"] != tc.asked {
				t.Fatalf("(%v) suspecting %v after %q", err, c.beside, b.runs)
			}
			if fell := !tc.forgot && !tc.more; c.beside[1][3] != fell {
				t.Errorf("suspects %v", c.beside)
			}
		})
	}
}

// WHOM A TEST FAILED BESIDE is asked with it again, though alone it passes, and
// so do all the tests together. Whoever is seen to fail so again stays.
func TestTheCompanyOfACatchIsAskedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		does  behavior // of D, and E, beside just one other test
		lasts map[string]int
		kept  string
	}{
		"they fail again":  {pairs, nil, "TestA TestB TestC TestD TestE TestF"},
		"one of them does": {pairs, map[string]int{"1 TestE": 1}, "TestA TestB TestC TestD"},
		"never again":      {pairs, map[string]int{"1 TestD": 1, "1 TestE": 1}, "TestA TestB TestD"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: A and B are kept, each for a fault of its own. The search
			// saw D fail beside C, and E beside F.
			b := &binary{does: map[string]map[string]behavior{"1": {"TestD": tc.does, "TestE": tc.does}, "2": {"TestA": fails}, "3": {"TestB": fails}}, lasts: tc.lasts}
			m, p, x := bench(t, b, 4, time.Millisecond, "TestA", "TestB", "TestC", "TestD", "TestE", "TestF")
			blind(p, 4)
			for _, g := range [][]int{{2, 3}, {4, 5}} {
				if _, err := m.try(context.Background(), p, []int{1}, g, 1); err != nil {
					t.Fatal(err)
				}
			}
			x.Faults[0].Killers, x.Faults[1].Killers, x.Faults[2].Killers = []int{3, 4}, []int{0}, []int{1}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != tc.kept || f.Proof != nil || !f.Unrepeated {
				t.Fatalf("keeps %q, fault %+v after %q", x.kept(), f, b.runs)
			}
		})
	}
}

// A GROUP THAT FELL WITH NO TEST TO BLAME is asked again, though the fault was
// then cleared beside others. If it falls again all of it stays.
func TestAGroupNobodyIsBlamedForIsAskedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		lasts   map[string]int
		changes bool // C and D
		cut     bool
		kept    string
	}{
		"it falls again":               {nil, true, false, "TestA TestC TestD"},
		"it does not":                  {map[string]int{"1 TestD": 1}, true, false, "TestA"},
		"the fault changes none of it": {nil, false, false, "TestA"},
		"it cannot run":                {nil, true, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: beside just C, D ends the process though both pass; beside
			// B too it does not. The search saw that, then cleared all three.
			b := &binary{does: map[string]map[string]behavior{"1": {"TestD": upsets}, "2": {"TestA": fails}}, lasts: tc.lasts}
			m, p, x := bench(t, b, 3, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
			blind(p, 3)
			v, err := m.try(context.Background(), p, []int{1}, []int{2, 3}, 1)
			if err != nil || len(v.killers) > 0 || len(v.unrun) != 2 {
				t.Fatalf("the search says %+v (%v)", v, err)
			}
			if !tc.changes {
				p.Tests[2].Changed, p.Tests[3].Changed = redundancy.NewIndexSet(3), redundancy.NewIndexSet(3)
			}
			x.Faults[0].Status, x.Faults[1].Killers = Survived, []int{0}
			if tc.cut {
				b.cut = len(b.runs)
				if err := newChoice(m, p, x, []bool{true, false, false, false}).askUnblamed(context.Background()); err == nil || err.Error() != "cut" {
					t.Fatalf("ended with %v", err)
				}
				return
			}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != tc.kept || f.Unrepeated != (tc.kept != "TestA") {
				t.Fatalf("keeps %q, fault %+v after %q", x.kept(), f, b.runs)
			}
		})
	}
}

// A STALL THAT STOOD STILL ONCE is a fall though the next run passes, and one at
// work is not.
func TestAStallThatStoodStillIsAFall(t *testing.T) {
	for still, want := range map[bool]int{true: 1, false: 0} {
		// Arrange
		b := &binary{does: map[string]map[string]behavior{"1": {"TestA": drags}}, still: still}
		m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
		blind(p, 2)
		c := newChoice(m, p, x, []bool{true, true})

		// Act
		proof, falls, err := c.jointly(context.Background(), p, &x.Faults[0], []int{0, 1}, 2)

		// Assert
		if proof != nil || falls != want || err != nil {
			t.Errorf("still %t: proved by %+v, %d falls (%v), want %d", still, proof, falls, err, want)
		}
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
		"with nothing broken":  {1, "TestA", proof},
		"to catch it":          {2, "TestA", proof},
		"beside one that goes": {1, "TestD", func(c *choice, _ *Pack, f *FaultResult) error { return c.widen(context.Background(), f) }},
		"to show it only slow": {2, "", func(c *choice, _ *Pack, f *FaultResult) error {
			c.mayFail(f.ID, []int{3})
			_, err := c.together(context.Background(), f)
			return err
		}},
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

// lasting is a binary whose processes serve one run after another; anew is it
// where nothing ran before.
type lasting struct {
	*binary
	anew *binary
}

func (l lasting) RunFresh(ctx context.Context, ids []int, tests []string, timeout time.Duration) (Ending, error) {
	return l.anew.Run(ctx, ids, tests, timeout)
}

// WHAT NOTHING CAUGHT IN A LASTING PROCESS IS LOOKED AT AGAIN IN A FRESH ONE,
// though it was cleared alone: an earlier run may have hidden it, and would
// hide it from the proof.
func TestWhatALastingProcessHidIsCaughtInAFreshOne(t *testing.T) {
	for name, caught := range map[string]bool{"a fresh process catches it": true, "nor does a fresh one catch it": false} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"2": {"TestA": fails}}}
			anew := &binary{does: map[string]map[string]behavior{"2": {"TestA": fails}}}
			if caught {
				anew.does["1"] = map[string]behavior{"TestB": fails}
			}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
			p.Runner = lasting{b, anew}
			x.Faults[0].Status, x.Faults[1].Killers = Survived, []int{0}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			want := "TestA"
			if caught {
				want = "TestA TestB"
			}
			if f := x.Faults[0]; x.kept() != want || (f.Status == Killed) != caught || (f.Proof != nil) != caught || f.Unrepeated {
				t.Errorf("keeps %q, fault %+v", x.kept(), f)
			}
			if len(anew.runs) == 0 || anew.runs[0] != "1 TestB" {
				t.Errorf("fresh processes ran %q", anew.runs)
			}
		})
	}
}

// A TEST THAT PASSES ONLY ON WHAT AN EARLIER RUN LEFT fails in every fresh
// process, so there it seems to catch what only another catches.
func TestATestThatFailsInEveryFreshProcessProvesNothing(t *testing.T) {
	// Arrange: neither reaches fault 3, and TestB alone catches the first.
	b := &binary{does: map[string]map[string]behavior{"2": {"TestA": fails}}}
	anew := &binary{does: map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "2": {"TestA": fails}, "3": {"TestA": fails}}}
	m, p, x := bench(t, b, 3, time.Millisecond, "TestA", "TestB")
	for _, test := range p.Tests {
		test.Reached = redundancy.NewIndexSet(3)
		test.Reached.Add(0)
		test.Reached.Add(1)
		test.Changed = test.Reached
	}
	p.Runner = lasting{b, anew}
	x.Faults[0].Status, x.Faults[1].Killers = Survived, []int{0}

	// Act
	chosen(t, b, x, m, p)

	// Assert
	if f := x.Faults[0]; f.Proof == nil || f.Proof.Test != 1 || !strings.Contains(x.kept(), "TestB") {
		t.Errorf("keeps %q, fault 1 %+v, fresh processes ran %q", x.kept(), f, anew.runs)
	}
}

// THE JOURNAL MUST NOT ANSWER A FRESH PROCESS WITH ONE THAT WAS NOT.
func TestAFreshProcessGoesByAnotherName(t *testing.T) {
	// Arrange
	l := lasting{&binary{}, &binary{}}

	// Act
	one, other := l.Process([]int{1}, []string{"TestA"}, time.Second), fresh{l}.Process([]int{1}, []string{"TestA"}, time.Second)

	// Assert
	if one == other {
		t.Errorf("both go by %s", one)
	}
}

// SEVERAL TESTS TOGETHER ARE ASKED OF FRESH PROCESSES ALONE, whatever a lasting
// one says: what an earlier run left could hide what they catch, or be it.
func TestSeveralAreAskedInFreshProcesses(t *testing.T) {
	follow := map[string]map[string]behavior{"1": {"TestB": follows}}
	for name, tc := range map[string]struct {
		lasting, anew map[string]map[string]behavior
		proved, falls bool // falls with nothing broken
	}{
		"only fresh ones catch the fault":      {nil, follow, true, false},
		"only a lasting one does":              {follow, nil, false, false},
		"fresh ones fall with nothing broken":  {follow, map[string]map[string]behavior{"1": {"TestB": follows}, "2": {"TestB": follows}}, false, true},
		"a lasting one does so, and it is let": {map[string]map[string]behavior{"2": {"TestB": follows}}, follow, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: neither test reaches fault 2.
			b, anew := &binary{does: tc.lasting}, &binary{does: tc.anew}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
			blind(p, 2)
			p.Runner = lasting{b, anew}
			f, c := &x.Faults[0], newChoice(m, p, x, []bool{true, true})

			// Act
			_, err := c.together(context.Background(), f)
			if err == nil && f.Proof != nil {
				err = c.repeat(context.Background(), f)
			}

			// Assert
			if err != nil || (f.Proof != nil) != tc.proved || tc.proved && !c.stands(f) || c.fallsAnyway([]int{0, 1}) != tc.falls {
				t.Errorf("proved by %+v (%v), falling %v", f.Proof, err, c.falling)
			}
			if len(b.runs) != 0 || len(anew.runs) == 0 {
				t.Errorf("lasting processes ran %q, fresh ones %q", b.runs, anew.runs)
			}
		})
	}
}

// A GROUP THAT FELL IN A LASTING PROCESS IS CLEARED BY FRESH ONES ALONE, and as
// few tests as it takes are found in them.
func TestAGroupIsClearedAndWidenedInFreshProcesses(t *testing.T) {
	group := func(does behavior) map[string]map[string]behavior {
		return map[string]map[string]behavior{"1": {"TestB": does}}
	}
	t.Run("asked again", func(t *testing.T) {
		for name, tc := range map[string]struct {
			lasting, anew map[string]map[string]behavior
		}{
			"it falls in a fresh one": {nil, group(follows)},
			"only in a lasting one":   {group(follows), nil},
		} {
			// Arrange
			b, anew := &binary{does: tc.lasting}, &binary{does: tc.anew}
			m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
			p.Runner = lasting{b, anew}
			p.Journal.note(1, []int{0, 1}, Ending{Exit: 1})
			c := newChoice(m, p, x, []bool{true, false})

			// Act
			err := c.askGroups(context.Background(), &x.Faults[0], false)

			// Assert
			if err != nil || c.hidden(1) != (tc.anew != nil) || len(b.runs) != 0 {
				t.Errorf("%s: suspects %v (%v), lasting processes ran %q", name, c.beside, err, b.runs)
			}
		}
	})
	t.Run("widened", func(t *testing.T) {
		// Arrange
		b, anew := &binary{}, &binary{does: group(follows)}
		m, p, x := bench(t, b, 2, time.Millisecond, "TestA", "TestB")
		blind(p, 2)
		p.Runner = lasting{b, anew}
		c := newChoice(m, p, x, []bool{true, false})

		// Act
		err := c.widen(context.Background(), &x.Faults[0])

		// Assert
		if f := x.Faults[0]; err != nil || f.Proof == nil || !slices.Equal(f.Proof.Together, []int{0, 1}) || !c.keep[1] || len(b.runs) != 0 {
			t.Errorf("proved by %+v (%v), lasting processes ran %q", f.Proof, err, b.runs)
		}
	})
}

// WHAT NO LASTING PROCESS PROVES IS ASKED AGAIN OF FRESH ONES, by one test as by
// several, before a test that may catch it goes.
func TestWhatALastingProcessDoesNotProveIsAskedOfFreshOnes(t *testing.T) {
	for name, tc := range map[string]struct {
		lasting, anew map[string]map[string]behavior
		kept          string
		proof         *Proof
	}{
		"its one proof is weak": {
			map[string]map[string]behavior{"1": {"TestA": refusals}, "2": {"TestA": fails}},
			map[string]map[string]behavior{"1": {"TestA": refusals, "TestB": fails}, "2": {"TestA": fails}},
			"TestA TestB", &Proof{Test: 1, Leaves: []string{"TestB"}}},
		"and is weak in fresh ones too": {
			map[string]map[string]behavior{"1": {"TestA": refusals}, "2": {"TestA": fails}},
			map[string]map[string]behavior{"1": {"TestA": refusals}, "2": {"TestA": fails}},
			"TestA", &Proof{Test: 0, Weak: true, Leaves: []string{"TestA"}}},
		"the test that proved it fails anyway": {
			map[string]map[string]behavior{"1": {"TestA": fails}, "3": {"TestA": fails}},
			map[string]map[string]behavior{"1": {"TestA": fails, "TestB": fails}, "3": {"TestA": fails}},
			"TestA TestB", &Proof{Test: 1, Leaves: []string{"TestB"}}},
		"nothing catches it again": {
			map[string]map[string]behavior{"2": {"TestA": fails}},
			map[string]map[string]behavior{"2": {"TestA": fails}},
			"TestA", nil},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: neither test reaches fault 3.
			b, anew := &binary{does: tc.lasting}, &binary{does: tc.anew}
			m, p, x := bench(t, b, 3, time.Millisecond, "TestA", "TestB")
			blind(p, 3)
			p.Runner = lasting{b, anew}
			x.Faults[0].Status, x.Faults[0].Killers = Killed, []int{0}
			x.Faults[1].Status, x.Faults[1].Killers = Killed, []int{0}

			// Act
			chosen(t, b, x, m, p)

			// Assert
			if f := x.Faults[0]; x.kept() != tc.kept || !reflect.DeepEqual(f.Proof, tc.proof) || f.Unrepeated != (tc.proof == nil) {
				t.Errorf("keeps %q, proved by %+v, fresh processes ran %q", x.kept(), f.Proof, anew.runs)
			}
		})
	}
}
