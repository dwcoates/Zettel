package vitestmeasure

import (
	"encoding/json"
	"reflect"
	"testing"

	"zettel/testrun/internal/redundancy/measure"
)

func ended(t *testing.T, spelled string) visited {
	t.Helper()
	var v visited
	if err := json.Unmarshal([]byte(spelled), &v.answer); err != nil {
		t.Fatal(err)
	}
	return v
}

// EACH WAY A VISIT ENDS reads as the process ending a verdict is reached from.
// The tests a and b of one file are asked for, and c of the next.
func TestAVisitsEnding(t *testing.T) {
	const passes = `{"name": "a", "state": "pass"}, {"name": "b", "state": "pass"}`
	a, b, c := "x > a", "x > b", "y > c"
	failed := func(names ...string) map[string][]string {
		out := map[string][]string{}
		for _, n := range names {
			out[n] = []string{n}
		}
		return out
	}
	for _, tc := range []struct {
		name string
		v    visited
		want measure.Ending
		over bool
		// faulted says a fault was active.
		faulted bool
	}{
		{"every test passes", ended(t, `{"tests": [`+passes+`]}`), measure.Ending{Failed: failed()}, false, false},
		{"one fails", ended(t, `{"tests": [{"name": "a", "state": "fail", "error": "no"}, {"name": "b", "state": "pass"}]}`), measure.Ending{Failed: failed(a)}, false, false},
		{"one hangs, and the rest are known", ended(t, `{"tests": [{"name": "a", "state": "pass"}, {"name": "b", "state": "fail", "hung": true}]}`),
			measure.Ending{Failed: failed(), Left: []string{b, c}, TimedOut: []string{b}, Stalled: true}, true, false},
		{"one skips itself", ended(t, `{"tests": [{"name": "a", "state": "skip"}, {"name": "b", "state": "pass"}]}`), measure.Ending{Failed: failed(), Skipped: []string{a}}, false, false},
		{"one is no longer there", ended(t, `{"tests": [{"name": "b", "state": "pass"}]}`), measure.Ending{Failed: failed(), Left: []string{a, c}, Current: a}, true, false},
		{"the file does not load", ended(t, `{"tests": [], "errors": [{"message": "no"}]}`), measure.Ending{Failed: failed(a, b)}, false, false},
		{"loading it never ends", ended(t, `{"tests": [], "errors": [{"message": "late", "hung": true}]}`),
			measure.Ending{Failed: failed(), Left: []string{a, b, c}, TimedOut: []string{a, b}, Stalled: true}, true, false},
		{"a suite's hook fails before its test", ended(t, `{"tests": [{"name": "a", "state": "pass"}, {"name": "b", "state": "skip"}], "errors": [{"message": "no"}]}`),
			measure.Ending{Failed: failed(b)}, false, false},
		{"it fails though every test passed", ended(t, `{"tests": [`+passes+`], "errors": [{"message": "no"}]}`),
			measure.Ending{Failed: failed(), Left: []string{c}, Current: b, Exit: crashed}, true, false},
		{"it hangs once every test passed", ended(t, `{"tests": [`+passes+`], "errors": [{"message": "late", "hung": true}]}`),
			measure.Ending{Failed: failed(), Left: []string{c}, Current: b, Exit: crashed, Stalled: true}, true, false},
		{"the worst of two tests of one name stands", ended(t, `{"tests": [{"name": "a", "state": "fail"}, `+passes+`]}`), measure.Ending{Failed: failed(a)}, false, false},
		{"the fence refuses it something", ended(t, `{"tests": [{"name": "a", "state": "fail", "error": "no"}, {"name": "b", "state": "pass"}], "refused": true}`),
			measure.Ending{Failed: failed(a), Refused: true}, false, false},
		{"the worker dies in a test", visited{Lost: true, Last: "a"}, measure.Ending{Failed: failed(), Left: []string{c, a, b}, Current: a, Exit: crashed}, true, false},
		{"the worker dies as the file loads", visited{Lost: true}, measure.Ending{Failed: failed(a, b), Left: []string{c}, Current: b, Exit: crashed}, true, false},
		{"a test never lets go of the worker", visited{Lost: true, Stalled: true, Last: "b"},
			measure.Ending{Failed: failed(), Left: []string{c, a, b}, TimedOut: []string{b}, Current: b, Exit: crashed, Stalled: true}, true, false},
		{"nor does the file as it loads", visited{Lost: true, Stalled: true},
			measure.Ending{Failed: failed(), Left: []string{c, a, b}, TimedOut: []string{a, b}, Exit: crashed, Stalled: true}, true, false},
		{"a test hides that its loop never ended", ended(t, `{"tests": [{"name": "a", "state": "pass", "hung": true}, {"name": "b", "state": "pass"}]}`),
			measure.Ending{Failed: failed(), Left: []string{a, c}, TimedOut: []string{a}, Stalled: true}, true, false},
		{"one skips itself for a fault", ended(t, `{"tests": [{"name": "a", "state": "skip"}, {"name": "b", "state": "pass"}]}`),
			measure.Ending{Failed: failed(), Left: []string{a, c}, Current: a}, true, true},
		{"the worker dies of what the fence refused it", visited{answer: answer{Refused: true}, Lost: true, Last: "a"},
			measure.Ending{Failed: failed(), Left: []string{c, a, b}, Current: a, Exit: crashed, Refused: true}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			s := seen{faulted: tc.faulted}
			over := s.add("x", []string{a, b}, []string{c}, tc.v)

			// Assert
			if over != tc.over || !reflect.DeepEqual(s.e, tc.want) {
				t.Fatalf("over %t, %+v\nwant %t, %+v", over, s.e, tc.over, tc.want)
			}
			if clean := tc.name == "every test passes" || tc.name == "one skips itself"; s.passed() != clean {
				t.Errorf("passed: %t", s.passed())
			}
		})
	}
}
