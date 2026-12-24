package gomeasure

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/proc"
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
	bounds []string
}

func (b *binary) exec(_ context.Context, c proc.Cmd) (proc.Result, error) {
	var ids []string
	for _, kv := range c.Env {
		if v, ok := strings.CutPrefix(kv, gofault.EnvMutant+"="); ok && v != "" {
			ids = strings.Split(v, ",")
		}
	}
	pattern := c.Args[slices.Index(c.Args, "-test.run")+1]
	names := strings.Split(strings.Trim(pattern, "^()$"), "|")
	b.mu.Lock()
	b.runs = append(b.runs, strings.Join(ids, ",")+" "+strings.Join(names, " "))
	b.bounds = append(b.bounds, c.Args[slices.Index(c.Args, "-test.timeout")+1])
	over := map[string]bool{}
	for _, id := range ids {
		for _, n := range names {
			if left, ok := b.lasts[id+" "+n]; ok {
				b.lasts[id+" "+n], over[id+" "+n] = left-1, left < 1
			}
		}
	}
	b.mu.Unlock()
	var res proc.Result
	say := func(f string, a ...any) { res.Lines = append(res.Lines, proc.Line{Text: fmt.Sprintf(f, a...)}) }
	slices.Sort(names)
	does := func(n string) (d behavior) {
		for _, id := range ids {
			if !over[id+" "+n] {
				d = max(d, b.does[id][n])
			}
		}
		return d
	}
	if slices.ContainsFunc(names, func(n string) bool { return does(n) == vanishes }) {
		return res, nil
	}
	late, haunted := false, false
	for i, n := range names {
		say("=== RUN   %s", n)
		if haunted {
			say("panic: outside the test")
			res.Exit = 2
			return res, nil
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
		case 0:
			say("--- PASS: %s (0.00s)", n)
		case lingers:
			say("--- PASS: %s (0.00s)", n)
			res.TimedOut = true
		case outlives:
			say("--- PASS: %s (0.00s)", n)
			late = true
		case quits:
			return res, nil
		case leaves:
			say("--- PASS: %s (0.00s)", n)
			say("panic: outside the test")
			res.Exit = 2
			return res, nil
		case refusals:
			say("    open /x: Operation not permitted")
			fallthrough
		case fails:
			say("--- FAIL: %s (0.00s)", n)
			res.Exit = 1
		case crashes:
			say("panic: outside the test")
			res.Exit = 2
			return res, nil
		case hangs:
			say("panic: test timed out after 1s")
			say("\trunning tests:")
			say("\t\t%s (1s)", n)
			res.Exit = 2
			return res, nil
		}
	}
	if late {
		say("panic: after the tests")
		res.Exit = 2
	}
	return res, nil
}

// idle answers the host's load as next to none.
func idle(context.Context, proc.Cmd) (proc.Result, error) {
	return proc.Result{Lines: []proc.Line{{Text: "{ 1.00 1.00 1.00 }"}}}, nil
}

// bench is a measurer over a binary, its package's tests costing cost each
// and changed by every fault.
func bench(t *testing.T, b *binary, faults int, cost time.Duration, names ...string) (*measurer, *pack, *Matrix) {
	t.Helper()
	log, _ := quietLog()
	m := newMeasurer(Config{Jobs: 1, Procs: 1, Runs: 1, MaxLoad: 1e9, QuietWait: time.Minute, Scratch: t.TempDir()}, idle, b.exec, log)
	m.schema = &gofault.Schema{}
	for i := range faults {
		m.schema.Faults = append(m.schema.Faults, gofault.Fault{ID: i + 1, Pkg: "p", File: "a.go", Line: i + 1, Op: "negate"})
	}
	p := &pack{importPath: "p", byName: map[string]int{}, journal: &journal{}}
	for i, n := range names {
		c := &candidate{name: n, file: "a_test.go", lines: 10, cost: cost, reached: redundancy.NewIndexSet(faults), changed: redundancy.NewIndexSet(faults)}
		for f := range faults {
			c.reached.Add(f)
			c.changed.Add(f)
		}
		p.tests, p.byName[n] = append(p.tests, c), i
	}
	return m, p, newMatrix(p, m.schema, nil)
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
	p.tests[0].changed, p.tests[1].changed = redundancy.NewIndexSet(6), redundancy.NewIndexSet(6)
	for f := range 4 {
		p.tests[0].changed.Add(f)
		p.tests[1].changed.Add(f)
	}
	p.tests[0].reached, p.tests[1].reached = p.tests[0].changed, redundancy.NewIndexSet(6)
	for f := range 5 {
		p.tests[1].reached.Add(f)
	}

	// Act
	err := m.kills(context.Background(), p, x)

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

// TWO FAULTS OF ONE SITE NEVER SHARE A GROUP: the site applies only one.
func TestDeal(t *testing.T) {
	// Arrange: faults 0 to 39 on a line each, 40 to 43 on one site, of which
	// an inner site's fault was laid out between.
	x := &Matrix{}
	for i := range 40 {
		x.Faults = append(x.Faults, FaultResult{Fault: gofault.Fault{File: "a.go", Line: i + 1}})
	}
	for _, col := range []int{1, 1, 9, 1, 1} {
		x.Faults = append(x.Faults, FaultResult{Fault: gofault.Fault{File: "a.go", Line: 99, Col: col}})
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
	once, again := deal(x, all, 0), where(deal(x, all, 1))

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
	if deal(x, nil, 1) != nil {
		t.Error("no fault makes a group")
	}
}

// THE ORDER IS THE SAME EVERY TIME, or a resumed measurement would ask for
// other processes than the ones recorded.
func TestSortByCostOrdersEqualsByIndex(t *testing.T) {
	// Arrange
	_, p, _ := bench(t, &binary{}, 1, time.Millisecond, "TestA", "TestB", "TestC", "TestD")
	p.tests[3].cost = 0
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
