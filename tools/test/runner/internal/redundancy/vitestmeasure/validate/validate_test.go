package validate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/run"
)

// answer is what the oracle answers in JSON, as its process writes it.
func answer(t *testing.T, text string) said {
	t.Helper()
	var s said
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		t.Fatalf("read %s: %v", text, err)
	}
	return s
}

const (
	passing = `{"tests":[{"name":"a.ts > kept","state":"passed"},{"name":"b.ts > removed","state":"passed"}]}`
	first   = `{"tests":[{"name":"a.ts > kept","state":"failed"},{"name":"b.ts > removed","state":"passed"}]}`
	second  = `{"tests":[{"name":"a.ts > kept","state":"passed"},{"name":"b.ts > removed","state":"failed"}]}`
)

func TestFails(t *testing.T) {
	all := []string{"a.ts > kept", "b.ts > removed"}
	cases := map[string]struct {
		answered string
		want     string
	}{
		"nothing":                              {passing, ""},
		"a failed test":                        {first, "a.ts > kept"},
		"a skipped test passes":                {`{"tests":[{"name":"a.ts > kept","state":"skipped"},{"name":"b.ts > removed","state":"passed"}]}`, ""},
		"a test that is not there does not":    {`{"tests":[{"name":"a.ts > kept","state":"passed"}]}`, ""},
		"but in a broken file it does":         {`{"tests":[],"errors":[{"file":"b.ts","message":"x"}]}`, "b.ts > removed"},
		"one of a name's two tests is enough":  {`{"tests":[{"name":"a.ts > kept","state":"failed"},{"name":"a.ts > kept","state":"passed"},{"name":"b.ts > removed","state":"passed"}]}`, "a.ts > kept"},
		"a broken file fails each of its own":  {strings.Replace(passing, `{`, `{"errors":[{"file":"b.ts","message":"x"}],`, 1), "b.ts > removed"},
		"a broken suite fails its own alone":   {strings.Replace(passing, `{`, `{"errors":[{"file":"a.ts","tests":["a.ts > other"],"message":"x"},{"file":"b.ts","tests":["b.ts > removed"],"message":"x"}],`, 1), "b.ts > removed"},
		"an error of no file fails every test": {strings.Replace(passing, `{`, `{"errors":[{"file":"","message":"x"}],`, 1), "a.ts > kept,b.ts > removed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := strings.Join(answer(t, tc.answered).fails(all), ","); got != tc.want {
				t.Errorf("fails() = %q, want %q", got, tc.want)
			}
		})
	}
}

// WHAT ENDS OUTSIDE EVERY FILE FAILS ITS OWN PROCESS'S TESTS, or the tests of
// one config would seem to catch what only another's do.
func TestTogether(t *testing.T) {
	// Arrange: two files of one config, and one of another.
	all := []string{"a.ts > kept", "b.ts > removed", "c.ts > other"}
	other := `{"tests":[{"name":"c.ts > other","state":"passed"}]}`
	nowhere := func(text string) string {
		return strings.Replace(text, `{`, `{"errors":[{"file":"","message":"x"}],`, 1)
	}
	for name, tc := range map[string]struct {
		one, two string
		want     string
	}{
		"both pass":                         {passing, other, ""},
		"a test of each fails":              {second, strings.Replace(other, "passed", "failed", 1), "b.ts > removed,c.ts > other"},
		"an error of no file in the first":  {nowhere(passing), other, "a.ts > kept,b.ts > removed"},
		"an error of no file in the second": {passing, nowhere(other), "c.ts > other"},
		"an error of one file":              {strings.Replace(passing, `{`, `{"errors":[{"file":"b.ts","message":"x"}],`, 1), other, "b.ts > removed"},
	} {
		t.Run(name, func(t *testing.T) {
			// Act
			got := together([]part{{answer(t, tc.one), []string{"a.ts", "b.ts"}}, {answer(t, tc.two), []string{"c.ts"}}})

			// Assert
			if fails := strings.Join(got.fails(all), ","); fails != tc.want {
				t.Errorf("together they fail %q, want %q", fails, tc.want)
			}
		})
	}
}

func TestGone(t *testing.T) {
	for name, tc := range map[string]struct {
		answered string
		want     string
	}{
		"none":                      {second, ""},
		"one that is not there":     {`{"tests":[{"name":"a.ts > kept","state":"passed"}]}`, "b.ts > removed"},
		"one that was never run":    {strings.Replace(passing, "passed", "pending", 1), "a.ts > kept"},
		"none of a file that broke": {`{"tests":[{"name":"a.ts > kept","state":"passed"}],"errors":[{"file":"b.ts","message":"x"}]}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := strings.Join(answer(t, tc.answered).gone([]string{kept, removed}), ","); got != tc.want {
				t.Errorf("gone() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTimedOut(t *testing.T) {
	loop := `{"name":"c","state":"failed","error":"zettel.faults: a loop outlived its test's bound"}`
	late, wrong := `{"name":"a","state":"failed","error":"Test timed out in 5000ms."}`, `{"name":"b","state":"failed","error":"expected 1 to be 2"}`
	for name, tc := range map[string]struct {
		answered string
		want     bool
	}{
		"nothing failed":         {passing, false},
		"every failure":          {`{"tests":[` + late + `]}`, true},
		"a loop":                 {`{"tests":[` + loop + `]}`, true},
		"one of two":             {`{"tests":[` + late + `,` + wrong + `]}`, false},
		"a hook":                 {`{"errors":[{"file":"a.ts","message":"Hook timed out in 5000ms."}]}`, true},
		"a test beside an error": {`{"tests":[` + late + `],"errors":[{"file":"a.ts","message":"no"}]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := answer(t, tc.answered).timedOut(); got != tc.want {
				t.Errorf("timedOut() = %t, want %t", got, tc.want)
			}
		})
	}
}

const (
	kept, removed = "a.ts > kept", "b.ts > removed"
	keptPasses    = `{"tests":[{"name":"a.ts > kept","state":"passed"}]}`
	keptFails     = `{"tests":[{"name":"a.ts > kept","state":"failed","error":"no"}]}`
	keptIsLate    = `{"tests":[{"name":"a.ts > kept","state":"failed","error":"Test timed out in 5000ms."}]}`
	// torn is an error nothing handled, in no file the oracle can name.
	torn = `{"tests":[{"name":"a.ts > kept","state":"passed"},{"name":"b.ts > removed","state":"passed"}],"errors":[{"file":"","message":"x"}]}`
)

func TestCompare(t *testing.T) {
	tests := []measure.TestResult{{Name: kept, Keep: true}, {Name: removed}}
	fault := redundancy.Fault{ID: 1, File: "src/x.ts", Line: 2, Col: 3, Op: "remove call"}
	byKept := measure.FaultResult{Status: measure.Killed, Killers: []int{0}, Proof: &measure.Proof{Test: 0}}
	cases := map[string]struct {
		measured measure.FaultResult
		// answered is what the oracle says of every test together, and alone of
		// the kept one by itself.
		answered, alone string
		err             error
		want            []string
	}{
		"both say the kept test catches it":    {byKept, first, keptFails, nil, nil},
		"both say nothing catches it":          {measure.FaultResult{Status: measure.Survived}, passing, "", nil, nil},
		"only the oracle catches it":           {measure.FaultResult{Status: measure.Survived}, first, keptFails, nil, []string{`the oracle fails ["a.ts > kept"]`}},
		"only the measurement catches it":      {measure.FaultResult{Status: measure.Hung, Hung: []int{0}}, passing, "", nil, []string{`the oracle fails []`, "a.ts > kept caught it"}},
		"its proof passes in the oracle":       {measure.FaultResult{Status: measure.Killed, Killers: []int{1}, Proof: &measure.Proof{Test: 0}}, second, keptPasses, nil, []string{"it is proven by a.ts > kept", "LOST"}},
		"only a removed test catches it":       {measure.FaultResult{Status: measure.Killed, Killers: []int{1}}, second, keptPasses, nil, []string{`LOST: only removed tests catch it: ["b.ts > removed"]`}},
		"a removed test broke the kept one":    {measure.FaultResult{Status: measure.Killed, Killers: []int{1}}, first, keptPasses, nil, []string{"b.ts > removed caught it", "LOST"}},
		"an error the kept test did not cause": {byKept, torn, keptPasses, nil, []string{"a.ts > kept caught it", "it is proven by a.ts > kept", "LOST"}},
		"an error the kept test did cause":     {byKept, torn, strings.Replace(keptPasses, `{`, `{"errors":[{"file":"","message":"x"}],`, 1), nil, nil},
		"the kept test only ran out of time":   {byKept, first, keptIsLate, nil, []string{"only by running out of time"}},
		"the kept test is renamed under it":    {measure.FaultResult{Status: measure.Killed, Killers: []int{1}}, strings.Replace(second, "a.ts > kept", "a.ts > ", 1), strings.Replace(keptPasses, "a.ts > kept", "a.ts > ", 1), nil, []string{`do not go by their names: ["a.ts > kept"]`}},
		"and nothing fails":                    {measure.FaultResult{Status: measure.Survived}, strings.Replace(passing, "a.ts > kept", "a.ts > ", 1), "", nil, nil},
		"as it did measuring it":               {measure.FaultResult{Status: measure.Hung, Hung: []int{0}, Proof: &measure.Proof{Test: 0, Hang: true}}, first, keptIsLate, nil, nil},
		"the oracle never ended under it":      {byKept, "", "", errEndless, []string{"not compared: the oracle did not end"}},
		"and that one survived measuring it":   {measure.FaultResult{Status: measure.Survived}, "", "", errEndless, []string{"not compared: the oracle did not end"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			tc.measured.Fault = fault
			var out bytes.Buffer
			ask := func(id int, only []string) (said, error) {
				switch {
				case id == 0:
					return answer(t, passing), nil
				case tc.err != nil:
					return said{}, tc.err
				case only == nil:
					return answer(t, tc.answered), nil
				case slices.Equal(only, []string{removed}):
					return answer(t, `{"tests":[{"name":"b.ts > removed","state":"passed"}]}`), nil
				}
				return answer(t, tc.alone), nil
			}

			// Act
			differ, err := compare(&run.Log{Out: &out, Err: &out, Now: time.Now}, tests, []measure.FaultResult{tc.measured}, ask)

			// Assert
			if err != nil || differ != len(tc.want) {
				t.Fatalf("compare() = %d, %v, want %d differences:\n%s", differ, err, len(tc.want), &out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("it does not say %q:\n%s", want, &out)
				}
			}
		})
	}
}

// A PROOF BY SEVERAL TESTS is asked of the same ones together, none of which
// catches the fault alone.
func TestCompareAProofBySeveral(t *testing.T) {
	const third = "b.ts > third"
	for name, tc := range map[string]struct {
		together string
		err      error
		differ   int
		want     string
	}{
		"they fail together":   {second, nil, 0, ""},
		"they pass together":   {passing, nil, 1, `it is proven by ["a.ts > kept" "b.ts > removed"] together, which pass`},
		"they cannot be asked": {"", errors.New("no node"), 0, "no node"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: with every test there is, as with all the kept ones, the one
			// fails that is not the suspect.
			var out bytes.Buffer
			clean := strings.Replace(passing, "[", `[{"name":"`+third+`","state":"passed"},`, 1)
			ask := func(id int, only []string) (said, error) {
				switch {
				case id == 0:
					return answer(t, clean), nil
				case slices.Equal(only, []string{kept, removed}):
					if tc.err != nil {
						return said{}, tc.err
					}
					return answer(t, tc.together), nil
				}
				return answer(t, first), nil
			}
			found := measure.FaultResult{Fault: redundancy.Fault{ID: 1}, Status: measure.Killed, Killers: []int{1}, Proof: &measure.Proof{Test: -1, Together: []int{0, 1}}}

			// Act
			differ, err := compare(&run.Log{Out: &out, Err: &out, Now: time.Now}, []measure.TestResult{{Name: kept, Keep: true}, {Name: removed, Keep: true}, {Name: third, Keep: true}}, []measure.FaultResult{found}, ask)

			// Assert
			if !errors.Is(err, tc.err) || differ != tc.differ || !strings.Contains(out.String()+fmt.Sprint(err), tc.want) {
				t.Errorf("compare() = %d, %v:\n%s", differ, err, &out)
			}
		})
	}
}

func TestCompareWhereNoTestIsKept(t *testing.T) {
	// Arrange
	var out bytes.Buffer
	ask := func(id int, _ []string) (said, error) {
		if id == 0 {
			return answer(t, passing), nil
		}
		return answer(t, second), nil
	}
	found := measure.FaultResult{Fault: redundancy.Fault{ID: 1}, Status: measure.Killed, Killers: []int{1}}

	// Act
	differ, err := compare(&run.Log{Out: &out, Err: &out, Now: time.Now}, []measure.TestResult{{Name: kept}, {Name: removed}}, []measure.FaultResult{found}, ask)

	// Assert
	if err != nil || differ != 1 || !strings.Contains(out.String(), "LOST: no test is kept") {
		t.Errorf("compare() = %d, %v:\n%s", differ, err, &out)
	}
}

func TestCompareRefuses(t *testing.T) {
	broken := errors.New("no node")
	cases := map[string]struct {
		// clean and alone are the oracle's answers with no fault active: every
		// test's, and the kept one's by itself.
		clean, alone string
		// fails says which question goes unanswered.
		fails    func(id int, only []string) bool
		wantText string
	}{
		"an oracle that fails with no fault":           {first, keptPasses, nil, `with no fault active the oracle fails ["a.ts > kept"]`},
		"kept tests that fail without the others":      {passing, keptFails, nil, `with no fault active the oracle fails ["a.ts > kept"]`},
		"a test it does not run":                       {`{"tests":[{"name":"a.ts > kept","state":"passed"}]}`, keptPasses, nil, `with no fault active the oracle does not run ["b.ts > removed"]`},
		"a test the measurement never saw":             {strings.Replace(passing, `[`, `[{"name":"c.ts > new","state":"passed"},`, 1), keptPasses, nil, `the oracle ran "c.ts > new"`},
		"an oracle that cannot be asked":               {passing, keptPasses, func(id int, _ []string) bool { return id == 0 }, "no node"},
		"an oracle that cannot be asked about a fault": {passing, keptPasses, func(id int, _ []string) bool { return id == 1 }, "no node"},
		"nor about the kept tests alone":               {passing, keptPasses, func(id int, only []string) bool { return id == 1 && only != nil }, "no node"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var out bytes.Buffer
			ask := func(id int, only []string) (said, error) {
				switch {
				case tc.fails != nil && tc.fails(id, only):
					return said{}, broken
				case id == 1:
					return answer(t, first), nil
				case only != nil:
					return answer(t, tc.alone), nil
				}
				return answer(t, tc.clean), nil
			}
			tests := []measure.TestResult{{Name: kept, Keep: true}, {Name: removed}}

			// Act
			_, err := compare(&run.Log{Out: &out, Err: &out, Now: time.Now}, tests, []measure.FaultResult{{Fault: redundancy.Fault{ID: 1}}}, ask)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("compare() = %v, want %q", err, tc.wantText)
			}
		})
	}
}
