package measure

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/run"
)

// behavior is what one test does under one fault.
type behavior int

const (
	fails behavior = iota + 1
	crashes
	hangs
	// outlives passes, and the process fails once every test has ended.
	outlives
	// vanishes ends the process with no error before any test.
	vanishes
	// refusals fails, saying the fence refused it something.
	refusals
	// lingers passes, and the process never ends once every test has.
	lingers
	// quits ends the process with no error while it runs.
	quits
	// leaves passes, and ends the process before the next test begins.
	leaves
	// crowds crashes beside another test, and passes alone.
	crowds
	// strays is leaves beside another test, and passes alone.
	strays
	// haunts passes, and ends the process once the next test has begun, or
	// where it is the last once every test has ended.
	haunts
	// follows fails where a test ran before it, and passes else.
	follows
	// jams hangs beside another test, and passes alone.
	jams
	// throngs ends the process where as many tests run as the binary's throng.
	throngs
	// pairs fails beside just one other test, and passes else.
	pairs
	// upsets passes, and beside just one other test fails the process once every
	// test has ended.
	upsets
	// drags is jams, working on, unless it has TogetherBound.
	drags
)

// binary is a rewritten test binary: what each test does under each fault,
// passing under the rest. It records the runs asked of it.
type binary struct {
	does map[string]map[string]behavior // fault id, then test
	// lasts is how many of a test's runs under a fault ("1 TestA") go so
	// before it passes; one with none always does.
	lasts map[string]int
	mu    sync.Mutex
	runs  []string
	// bounds are the runs' own timeouts.
	bounds []time.Duration
	// cut is how many runs it makes before it fails to start, 0 for no end.
	cut int
	// refused is a fault under which the fence refuses something to any process
	// of several tests, "" for none.
	refused string
	throng  int
	// still says what drags uses no more CPU than starting a process does.
	still bool
	// spared is which of a test's runs under a fault ("1 TestA") it passes, the
	// first being 1, and asked how many it had.
	spared, asked map[string]int
}

func (b *binary) Test(leaf string) string {
	t, _, _ := strings.Cut(leaf, "/")
	return t
}

func (b *binary) Process(ids []int, names []string, timeout time.Duration) string {
	return ProcessName(append(slices.Clone(names), timeout.String()), JoinIDs(ids))
}

func (b *binary) Run(_ context.Context, faults []int, names []string, timeout time.Duration) (Ending, error) {
	ids := strings.Split(JoinIDs(faults), ",")
	b.mu.Lock()
	if b.cut > 0 && len(b.runs) == b.cut {
		b.mu.Unlock()
		return Ending{}, errors.New("cut")
	}
	b.runs = append(b.runs, strings.Join(ids, ",")+" "+strings.Join(names, " "))
	b.bounds = append(b.bounds, timeout)
	over := map[string]bool{}
	if b.asked == nil {
		b.asked = map[string]int{}
	}
	for _, id := range ids {
		for _, n := range names {
			b.asked[id+" "+n]++
			over[id+" "+n] = b.spared[id+" "+n] == b.asked[id+" "+n]
			if left, ok := b.lasts[id+" "+n]; ok {
				b.lasts[id+" "+n], over[id+" "+n] = left-1, left < 1
			}
		}
	}
	b.mu.Unlock()
	names = slices.Sorted(slices.Values(names))
	does := func(n string) (d behavior) {
		for _, id := range ids {
			if !over[id+" "+n] {
				d = max(d, b.does[id][n])
			}
		}
		return d
	}
	e := Ending{Failed: map[string][]string{}, Refused: len(names) > 1 && slices.Contains(ids, b.refused)}
	if slices.ContainsFunc(names, func(n string) bool { return does(n) == vanishes }) {
		e.Left = names
		return e, nil
	}
	late, haunted := false, false
	for i, n := range names {
		// Where the process ends now: with this test under way, or over.
		during, after := names[i:], names[i+1:]
		e.Current = n
		if haunted {
			e.Exit, e.Left = 2, during
			return e, nil
		}
		d := does(n)
		if d == crowds {
			if d = 0; len(names) > 1 {
				d = crashes
			}
		}
		if d == strays {
			if d = 0; len(names) > 1 {
				d = leaves
			}
		}
		if d == throngs {
			if d = 0; len(names) >= b.throng {
				d = crashes
			}
		}
		if d == pairs {
			if d = 0; len(names) == 2 {
				d = fails
			}
		}
		if d == upsets {
			if d = 0; len(names) == 2 {
				d = outlives
			}
		}
		if d == drags {
			if d = 0; timeout < TogetherBound {
				d, e.CPU = jams, timeout
				if b.still {
					e.CPU = 250 * time.Millisecond
				}
			}
		}
		if d == jams {
			if d = 0; len(names) > 1 {
				d = hangs
			}
		}
		if d == follows {
			if d = 0; i > 0 {
				d = fails
			}
		}
		if d == haunts {
			d, haunted = 0, true
			if i == len(names)-1 {
				d = outlives
			}
		}
		switch d {
		case lingers:
			e.Stalled = true
		case outlives:
			late = true
		case quits:
			e.Left = during
			return e, nil
		case leaves:
			e.Exit, e.Left = 2, after
			return e, nil
		case refusals:
			e.Refused = true
			fallthrough
		case fails:
			e.Exit, e.Failed[n] = 1, []string{n}
		case crashes:
			e.Exit, e.Left = 2, during
			return e, nil
		case hangs:
			e.Exit, e.Left, e.Stalled, e.TimedOut = 2, during, true, []string{n}
			return e, nil
		}
	}
	if late {
		e.Exit = 2
	}
	return e, nil
}

// idle answers the host's load as next to none.
func idle(context.Context, proc.Cmd) (proc.Result, error) {
	return proc.Result{Lines: []proc.Line{{Text: "{ 1.00 1.00 1.00 }"}}}, nil
}

// bench is a measurer over a binary, its package's tests costing cost each
// and changed by every fault.
func bench(t *testing.T, b *binary, faults int, cost time.Duration, names ...string) (*Measurer, *Pack, *Matrix) {
	t.Helper()
	log := &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now}
	m := &Measurer{Log: log, Jobs: 1, Quiet: &proc.Watch{Gate: proc.Gate{Run: idle, Log: log, MaxLoad: 1e9, QuietWait: time.Minute}}}
	for i := range faults {
		m.Faults = append(m.Faults, redundancy.Fault{ID: i + 1, Pkg: "p", File: "a.go", Line: i + 1, Func: "f", Op: "negate"})
	}
	p := &Pack{Name: "p", Journal: &Journal{}, Runner: b}
	for _, n := range names {
		c := &Candidate{Name: n, File: "a_test.go", Lines: 10, Cost: cost, Reached: redundancy.NewIndexSet(faults), Changed: redundancy.NewIndexSet(faults)}
		for f := range faults {
			c.Reached.Add(f)
			c.Changed.Add(f)
		}
		p.Tests = append(p.Tests, c)
	}
	return m, p, NewMatrix(p, m.Faults, nil)
}

// WHAT A FAULT DOES BUT SLOW A PROCESS IS REMEMBERED, of a process of its own.
func TestProcessNotesWhatIsNotSlowness(t *testing.T) {
	for name, tc := range map[string]struct {
		do    behavior
		still bool
		ids   []int
		slows bool
	}{
		"they pass":                     {0, false, []int{1}, true},
		"one fails":                     {fails, false, []int{1}, false},
		"it ends too soon, as passed":   {vanishes, false, []int{1}, false},
		"it works on":                   {drags, false, []int{1}, true},
		"it stands still":               {drags, true, []int{1}, false},
		"it never ends after its tests": {lingers, false, []int{1}, false},
		"one fails beside other faults": {fails, false, []int{1, 2}, true},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": {"TestB": tc.do}}, still: tc.still}
			m, p, _ := bench(t, b, 2, time.Millisecond, "TestA", "TestB")

			// Act
			_, err := m.process(context.Background(), p, tc.ids, []int{0, 1}, 1, 0)

			// Assert
			groups, only := p.Journal.noted(1)
			if _, other := p.Journal.noted(2); err != nil || only != tc.slows || !other {
				t.Fatalf("only slows %t (%v), want %t", only, err, tc.slows)
			}
			want := []group{{[]int{0, 1}, !tc.slows}}
			if tc.slows && tc.do != drags {
				want = nil
			}
			if !reflect.DeepEqual(groups, want) {
				t.Errorf("groups %v, want %v", groups, want)
			}
		})
	}
}

func TestTry(t *testing.T) {
	cases := []struct {
		name   string
		does   map[string]behavior
		faults []int
		want   verdict
		runs   int
	}{
		{"every test passes", nil, []int{1}, verdict{killers: map[int][]string{}}, 1},
		{"one test fails", map[string]behavior{"TestB": fails}, []int{1}, verdict{killers: map[int][]string{1: {"TestB"}}}, 1},
		{"a crash is the running test's, and the rest run again", map[string]behavior{"TestA": crashes, "TestC": fails}, []int{1},
			verdict{killers: map[int][]string{0: {"TestA"}, 2: {"TestC"}}}, 2},
		{"a hang is kept apart from a failure", map[string]behavior{"TestA": hangs}, []int{1}, verdict{killers: map[int][]string{}, hung: []int{0}}, 2},
		{"what no attempt reached is said", map[string]behavior{"TestA": crashes, "TestB": crashes, "TestC": crashes}, []int{1},
			verdict{killers: map[int][]string{0: {"TestA"}, 1: {"TestB"}, 2: {"TestC"}}, unrun: []int{3}}, 3},
		{"a process that fails once its tests passed is each test's own to answer for", map[string]behavior{"TestB": outlives}, []int{1},
			verdict{killers: map[int][]string{1: {"TestB"}}}, 5},
		{"a process that never ends once its tests passed is a hang of the one that holds it", map[string]behavior{"TestB": lingers}, []int{1},
			verdict{killers: map[int][]string{}, hung: []int{1}}, 5},
		{"a process that ends well before its tests catches nothing", map[string]behavior{"TestB": vanishes}, []int{1}, verdict{killers: map[int][]string{}}, 1},
		{"among several faults it clears none", map[string]behavior{"TestB": vanishes}, []int{1, 2}, verdict{killers: map[int][]string{}, unrun: []int{0, 1, 2, 3}}, 1},
		{"a test that ends the process as if all were well never ran", map[string]behavior{"TestB": quits, "TestC": fails}, []int{1},
			verdict{killers: map[int][]string{2: {"TestC"}}, unrun: []int{1}}, 2},
		{"a test whose leavings end the process answers for it alone", map[string]behavior{"TestB": leaves}, []int{1},
			verdict{killers: map[int][]string{1: {"TestB"}}}, 5},
		{"a failure of an earlier process does not hide a later one's", map[string]behavior{"TestA": crashes, "TestC": outlives}, []int{1},
			verdict{killers: map[int][]string{0: {"TestA"}, 2: {"TestC"}}}, 6},
		{"nothing is known of tests that fail the process only together", map[string]behavior{"TestD": strays}, []int{1},
			verdict{killers: map[int][]string{}, unrun: []int{2, 3}}, 5},
		{"nor of those that end it so before another begins", map[string]behavior{"TestB": strays}, []int{1},
			verdict{killers: map[int][]string{}, unrun: []int{0, 1}}, 5},
		{"what the fence refused is said", map[string]behavior{"TestB": refusals}, []int{1}, verdict{killers: map[int][]string{1: {"TestB"}}, refused: true}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			b := &binary{does: map[string]map[string]behavior{"1": tc.does}}
			m, p, _ := bench(t, b, 2, time.Millisecond, "TestA", "TestB", "TestC", "TestD")

			// Act
			v, err := m.try(context.Background(), p, tc.faults, []int{0, 1, 2, 3}, 1)

			// Assert
			if len(v.unrun) == 0 {
				v.unrun = nil
			}
			if err != nil || !reflect.DeepEqual(v, tc.want) || len(b.runs) != tc.runs {
				t.Fatalf("try = %+v (%v) in %d runs, want %+v in %d", v, err, len(b.runs), tc.want, tc.runs)
			}
		})
	}
}

func TestKills(t *testing.T) {
	// Arrange: tests of 3s each, so only the first runs under a fault alone;
	// fault 3 is caught by the second, which only a group reaches.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestA": fails}, "3": {"TestB": fails}, "4": {"TestB": hangs}}}
	m, p, x := bench(t, b, 6, 3*time.Second, "TestA", "TestB")
	p.Tests[0].Changed, p.Tests[1].Changed = redundancy.NewIndexSet(6), redundancy.NewIndexSet(6)
	for f := range 4 {
		p.Tests[0].Changed.Add(f)
		p.Tests[1].Changed.Add(f)
	}
	p.Tests[0].Reached, p.Tests[1].Reached = p.Tests[0].Changed, redundancy.NewIndexSet(6)
	for f := range 5 {
		p.Tests[1].Reached.Add(f)
	}

	// Act
	err := m.Kills(context.Background(), p, x)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	var got []Status
	for _, f := range x.Faults {
		got = append(got, f.Status)
	}
	if want := []Status{Killed, Survived, Killed, Hung, Unchanged, Unreached}; !slices.Equal(got, want) {
		t.Fatalf("faults %v, want %v (runs %q)", got, want, b.runs)
	}
	if !slices.Equal(x.Faults[2].Killers, []int{1}) || !slices.Equal(x.Faults[0].Killers, []int{0}) {
		t.Fatalf("killers %v and %v", x.Faults[0].Killers, x.Faults[2].Killers)
	}
	if !slices.Contains(b.runs, "2,3,4 TestB") {
		t.Fatalf("the faults left never ran as one group: %q", b.runs)
	}
}

// PAST ITS FIRST TESTS A FAULT SHARES ITS RUNS, with a few others and then
// with many: what a small group clears is cleared of those tests alone.
func TestKillsGroupsAFewFaultsAndThenMany(t *testing.T) {
	// Arrange: of tests of 1s each one fills the first budget and two the
	// second. TestB catches fault 1 and TestD fault 3; TestC and TestD do not
	// reach fault 4.
	b := &binary{does: map[string]map[string]behavior{"1": {"TestB": fails}, "3": {"TestD": fails}}}
	m, p, x := bench(t, b, 4, time.Second, "TestA", "TestB", "TestC", "TestD")
	for _, late := range p.Tests[2:] {
		late.Reached, late.Changed = redundancy.NewIndexSet(4), redundancy.NewIndexSet(4)
		for f := range 3 {
			late.Reached.Add(f)
			late.Changed.Add(f)
		}
	}

	// Act
	err := m.Kills(context.Background(), p, x)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1 TestA", "2 TestA", "3 TestA", "4 TestA", "1,2,3,4 TestB TestC", "1,2 TestB TestC", "1 TestB TestC", "2 TestB TestC", "3,4 TestB TestC",
		"2,3 TestD", "2 TestD", "3 TestD"}; !slices.Equal(b.runs, want) {
		t.Errorf("runs %q, want %q", b.runs, want)
	}
	for i, want := range []struct {
		status  Status
		grouped bool
	}{{Killed, false}, {Survived, false}, {Killed, false}, {Survived, true}} {
		if f := x.Faults[i]; f.Status != want.status || f.Grouped != want.grouped {
			t.Errorf("fault %d is %s, only beside others: %t; want %s, %t", f.ID, f.Status, f.Grouped, want.status, want.grouped)
		}
	}
}

// TWO FAULTS OF ONE SITE NEVER SHARE A GROUP: the site applies only one.
func TestDeal(t *testing.T) {
	// Arrange: faults 0 to 39 on a line each, 40 to 43 on one site, of which
	// an inner site's fault was laid out between.
	x := &Matrix{}
	for i := range 40 {
		x.Faults = append(x.Faults, FaultResult{Fault: redundancy.Fault{File: "a.go", Line: i + 1}})
	}
	for _, col := range []int{1, 1, 9, 1, 1} {
		x.Faults = append(x.Faults, FaultResult{Fault: redundancy.Fault{File: "a.go", Line: 99, Col: col}})
	}
	var all []int
	for i := range x.Faults {
		all = append(all, i)
	}
	where := func(groups [][]int) map[int]int {
		at := map[int]int{}
		for g, is := range groups {
			for _, i := range is {
				at[i] = g
			}
		}
		return at
	}

	// Act
	once, again := deal(x, all, manyFaults, 0), where(deal(x, all, manyFaults, 1))

	// Assert
	at := where(once)
	if len(at) != len(all) || len(again) != len(all) || len(once) != 4 {
		t.Fatalf("dealt %d and %d of %d faults, in %d groups", len(at), len(again), len(all), len(once))
	}
	if groups := map[int]bool{at[40]: true, at[41]: true, at[43]: true, at[44]: true}; len(groups) != 4 {
		t.Errorf("one site's faults share a group: %v", once)
	}
	if at[0] != at[4] || again[0] == again[4] {
		t.Errorf("faults 0 and 4 are together twice: %v", once)
	}
	if deal(x, nil, manyFaults, 1) != nil {
		t.Error("no fault makes a group")
	}
}

// A FAULT INSIDE WHAT ANOTHER REMOVES never shares its group: it would go
// untried, and the group's clean run clear it.
func TestDealPartsNestedFaults(t *testing.T) {
	// Arrange: a removed statement of three lines, a value on each, and one of
	// them inside a call; then a statement of its own.
	x := &Matrix{}
	for _, r := range [][3]int{{1, 0, 90}, {1, 5, 20}, {2, 30, 60}, {2, 35, 40}, {3, 70, 80}, {4, 100, 110}} {
		x.Faults = append(x.Faults, FaultResult{Fault: redundancy.Fault{File: "a.ts", Line: r[0], Col: r[1], Start: r[1], End: r[2]}})
	}

	for _, more := range []int{0, 1} {
		// Act
		groups := deal(x, []int{0, 1, 2, 3, 4, 5}, manyFaults, more)

		// Assert
		if len(groups) != 3+more {
			t.Errorf("%d more: dealt to %d groups, where three faults nest: %v", more, len(groups), groups)
		}
		n := 0
		for _, g := range groups {
			for a, i := range g {
				n++
				for _, j := range g[a+1:] {
					if x.Faults[i].Overlaps(x.Faults[j].Fault) {
						t.Errorf("%d more: faults %d and %d overlap in one group", more, i, j)
					}
				}
			}
		}
		if n != len(x.Faults) {
			t.Errorf("%d more: %d of %d faults dealt", more, n, len(x.Faults))
		}
	}
}

// EVERY FAULT IS DEALT AGAIN, whatever the ranges: a dealing with one more
// group than the first may be too few.
func TestDealAlwaysAnswers(t *testing.T) {
	for name, at := range map[string][][3]int{ // column, start, end
		"ranges whose positions stand in another order": {{5, 3, 5}, {12, 12, 17}, {12, 3, 12}, {20, 19, 21}, {21, 11, 22}},
		"some faults without a range":                   {{2, 0, 0}, {4, 0, 0}, {4, 0, 0}, {2, 2, 8}, {3, 3, 8}, {4, 4, 7}},
	} {
		x := &Matrix{}
		var all []int
		for i, r := range at {
			x.Faults = append(x.Faults, FaultResult{Fault: redundancy.Fault{File: "a.ts", Line: 1, Col: r[0], Start: r[1], End: r[2]}})
			all = append(all, i)
		}
		for more := range 7 {
			// Act
			groups := deal(x, all, manyFaults, more)

			// Assert
			if n := len(slices.Concat(groups...)); n != len(all) {
				t.Errorf("%s, %d more: %d of %d faults dealt", name, more, n, len(all))
			}
			for _, g := range groups {
				for a, i := range g {
					for _, j := range g[a+1:] {
						if x.Faults[i].Overlaps(x.Faults[j].Fault) {
							t.Errorf("%s, %d more: faults %d and %d overlap in one group", name, more, i, j)
						}
					}
				}
			}
		}
	}
}

// THE ORDER IS THE SAME EVERY TIME, or a resumed measurement would ask for
// other processes than the ones recorded.
func TestSortByCostOrdersEqualsByIndex(t *testing.T) {
	// Arrange
	_, p, _ := bench(t, &binary{}, 1, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	p.Tests[3].Cost = 0
	tests := []int{2, 3, 1, 0}

	// Act
	sortByCost(p, tests)

	// Assert
	if !slices.Equal(tests, []int{3, 0, 1, 2}) {
		t.Fatalf("sorted %v", tests)
	}
}

func TestTake(t *testing.T) {
	// Arrange
	_, p, _ := bench(t, &binary{}, 1, 300*time.Millisecond, "TestA", "TestB", "TestC")

	// Act
	small, _ := take(p, []int{0, 1, 2}, 100*time.Millisecond, 1)
	some, later := take(p, []int{0, 1, 2}, 600*time.Millisecond, 0)
	all, none := take(p, []int{0, 1, 2}, time.Second, 1)
	nothing, _ := take(p, []int{0, 1, 2}, 100*time.Millisecond, 0)

	// Assert
	if len(nothing) != 0 || len(small) != 1 || len(some) != 2 || !slices.Equal(later, []int{2}) || len(all) != 3 || len(none) != 0 {
		t.Fatalf("take: %v, %v and %v, %v and %v", small, some, later, all, none)
	}
}

func (x *Matrix) kept() string {
	var names []string
	for _, t := range x.Tests {
		if t.Keep {
			names = append(names, t.Name)
		}
	}
	return strings.Join(names, " ")
}
