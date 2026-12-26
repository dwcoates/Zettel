package vitestmeasure

import (
	"slices"
	"time"

	"zettel/testrun/internal/redundancy/measure"
)

// crashed is the exit a lost worker is told by.
const crashed = 2

// seen puts a run's visits together as the ending of one process, which is
// what a verdict is reached from (measure.Measurer).
type seen struct {
	e measure.Ending
	// faulted says a fault was active.
	faulted bool
}

func (s *seen) passed() bool { return unharmed(s.e) }

// add reads one file's visit: tests are those asked for, by their whole names,
// and later those of the files after it. It says whether the run is over, which
// it is once anything of a file is not known: the files after it are then left
// for another.
func (s *seen) add(file string, tests, later []string, v visited) (over bool) {
	e := &s.e
	if e.Failed == nil {
		e.Failed = map[string][]string{}
	}
	fail := func(names ...string) {
		for _, n := range names {
			e.Failed[n] = []string{n}
		}
	}
	if v.Lost {
		// What was answered for of this file is not known, so all of it is
		// left, but for the test under way when the worker went.
		e.Exit, e.Stalled, e.Left, e.Refused = crashed, v.Stalled, append(e.Left, later...), e.Refused || v.Refused
		if v.Last == "" {
			// It went while the file loaded, as it would for each test of it.
			if v.Stalled {
				e.TimedOut, e.Left = append(e.TimedOut, tests...), slices.Concat(e.Left, tests)
			} else {
				fail(tests...)
				e.Current = tests[len(tests)-1]
			}
			return true
		}
		e.Current, e.Left = file+sep+v.Last, slices.Concat(e.Left, tests)
		if v.Stalled {
			e.TimedOut = append(e.TimedOut, e.Current)
		}
		return true
	}
	e.CPU += millis(v.CPU)
	e.Refused = e.Refused || v.Refused
	states := map[string]string{}
	for _, t := range v.Tests {
		name := file + sep + t.Name
		state := t.State
		if t.Hung {
			state = "hung"
		}
		// Of tests of one name, the worst stands for them.
		if severity[state] >= severity[states[name]] {
			states[name] = state
		}
	}
	outside, hung := len(v.Errors) > 0, len(v.Errors) > 0
	for _, one := range v.Errors {
		hung = hung && one.Hung
	}
	for _, name := range tests {
		switch states[name] {
		case "pass":
		case "fail":
			fail(name)
		case "hung":
			e.TimedOut, e.Left, e.Stalled = append(e.TimedOut, name), append(e.Left, name), true
		default:
			// It never ran to an end: for an error outside every test, or
			// because the file no longer holds or runs it.
			switch {
			case hung:
				e.TimedOut, e.Left, e.Stalled = append(e.TimedOut, name), append(e.Left, name), true
			case outside:
				fail(name)
			case !s.faulted && (states[name] == "skip" || states[name] == "todo"):
				e.Skipped = append(e.Skipped, name)
			default:
				// Gone from the file, or skipping itself where it did not with
				// no fault: no pass, and no failure anybody would see, so
				// nothing is said of it.
				e.Current, e.Left = name, append(e.Left, name)
			}
		}
	}
	if !outside || slices.ContainsFunc(tests, func(n string) bool { return states[n] != "pass" }) {
		if len(e.Left) == 0 {
			return false
		}
		e.Left = append(e.Left, later...)
		return true
	}
	// Every test passed and the file failed: no test's own to answer for. The
	// files after it run in another process.
	e.Current, e.Left = tests[len(tests)-1], slices.Concat(e.Left, later)
	if e.Exit = crashed; hung {
		e.Stalled = true
	}
	return true
}

// severity orders how the tests of one name may end.
var severity = map[string]int{"todo": 1, "skip": 1, "run": 2, "queued": 2, "pass": 3, "hung": 4, "fail": 5}

func millis(ms float64) time.Duration { return time.Duration(ms * float64(time.Millisecond)) }
