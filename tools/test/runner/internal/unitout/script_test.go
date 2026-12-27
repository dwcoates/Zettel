package unitout

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseSourceCheckFailsOnlyTheSourcesItNames(t *testing.T) {
	tests := []struct {
		name    string
		lines   []string
		want    []Test
		wantErr string
	}{
		{name: "one source warns", lines: []string{
			"TESTRUN-ITEM src/emacs/lisp/a.el 0.200000",
			"=== src/emacs/lisp/b.el", "b.el:3:1: Warning: FAIL: src/emacs/lisp/a.el is only quoted here", "FAIL: src/emacs/lisp/b.el",
			"TESTRUN-ITEM src/emacs/lisp/b.el 0.300000",
		}, want: []Test{
			{Suite: "bc", Name: "src/emacs/lisp/a.el", File: "src/emacs/lisp/a.el", Outcome: Pass, Seconds: 0.2},
			{Suite: "bc", Name: "src/emacs/lisp/b.el", File: "src/emacs/lisp/b.el", Outcome: Fail, Seconds: 0.3,
				Failure: &Failure{Text: "=== src/emacs/lisp/b.el\nb.el:3:1: Warning: FAIL: src/emacs/lisp/a.el is only quoted here"}},
		}},
		{name: "a source with no report", lines: []string{"TESTRUN-ITEM src/emacs/lisp/a.el 0.200000"}, wantErr: "no timing reported for [src/emacs/lisp/b.el]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseSourceCheck("bc", []byte(strings.Join(tt.lines, "\n")), []string{"src/emacs/lisp/a.el", "src/emacs/lisp/b.el"}, false)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseSourceCheck = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestParseHarnessGroupsGivesEachGroupItsOwnOutcome(t *testing.T) {
	both := "TESTRUN-ITEM b 2\nTESTRUN-ITEM a 1\n"
	tests := []struct {
		name    string
		out     string
		passed  bool
		want    []Test
		wantErr string
	}{
		{name: "every group passed", out: both, passed: true, want: []Test{
			{Suite: "h", Name: "a", Outcome: Pass, Seconds: 1}, {Suite: "h", Name: "b", Outcome: Pass, Seconds: 2}}},
		{name: "a group beside a failed one passed", out: "TESTRUN-START b\n  FAIL: a case\n        its evidence\nchatter\nTESTRUN-FAILED b\n" + both, want: []Test{
			{Suite: "h", Name: "a", Outcome: Pass, Seconds: 1}, {Suite: "h", Name: "b", Outcome: Fail, Seconds: 2,
				Failure: &Failure{Text: "  FAIL: a case\n        its evidence"}}}},
		{name: "two failed groups keep their own cases",
			out: "TESTRUN-START a\n  FAIL: of a\nTESTRUN-FAILED a\nTESTRUN-ITEM a 1\nTESTRUN-START b\n  FAIL: of b\nTESTRUN-FAILED b\nTESTRUN-ITEM b 2\n",
			want: []Test{
				{Suite: "h", Name: "a", Outcome: Fail, Seconds: 1, Failure: &Failure{Text: "  FAIL: of a"}},
				{Suite: "h", Name: "b", Outcome: Fail, Seconds: 2, Failure: &Failure{Text: "  FAIL: of b"}}}},
		{name: "a group running when the unit was killed is cut off",
			out: "TESTRUN-ITEM a 1\nTESTRUN-START b\nunit u was KILLED: past its bound",
			want: []Test{
				{Suite: "h", Name: "a", Outcome: Pass, Seconds: 1},
				{Suite: "h", Name: "b", Outcome: Fail, Failure: &Failure{CutOff: true,
					Text: "unit u was KILLED: past its bound\nthe unit's process ended before this group did"}}}},
		{name: "a failed harness naming no group", out: both, wantErr: "says none of its groups [a b] did"},
		{name: "a passed harness naming a failed group", out: "TESTRUN-FAILED a\n" + both, passed: true, wantErr: "says 1 of its groups failed"},
		{name: "a failed group the chunk was not given", out: "TESTRUN-FAILED z\n" + both, wantErr: `failed group "z"`},
		{name: "a group that never ended", out: "TESTRUN-ITEM a 1\n", wantErr: "no timing reported for [b]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseHarnessGroups("h", []byte(tt.out), []string{"a", "b"}, tt.passed)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || got != nil {
					t.Fatalf("ParseHarnessGroups = %+v, %v; want no test and %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseHarnessGroups = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestParseHarnessCases(t *testing.T) {
	kase := func(name, outcome string, f *Failure) Test {
		return Test{Suite: "h", Name: name, Outcome: outcome, Untimed: true, Failure: f}
	}
	tests := []struct {
		name    string
		out     []string
		passed  bool
		want    []Test
		wantErr string
	}{
		{name: "passed cases carry no failure", passed: true, out: []string{"  PASS: one", "Passed: 1  Failed: 0"},
			want: []Test{kase("one", Pass, nil)}},
		{name: "two failures keep their own evidence", out: []string{
			"  FAIL: one", "        rc=1", "chatter", "  FAIL: two", "        rc=2", "  PASS: three",
		}, want: []Test{
			kase("one", Fail, &Failure{Text: "  FAIL: one\n        rc=1"}),
			kase("two", Fail, &Failure{Text: "  FAIL: two\n        rc=2"}),
			kase("three", Pass, nil),
		}},
		{name: "a harness that died names no case it was running", out: []string{"  PASS: one", "boom"},
			want: []Test{kase("one", Pass, nil)}},
		{name: "a passed harness saying a case failed", passed: true, out: []string{"  FAIL: one"},
			wantErr: `says its case "one" failed`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseHarnessCases("h", []byte(strings.Join(tt.out, "\n")), tt.passed)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseHarnessCases = %s, %v; want %s", show(got), err, show(tt.want))
			}
		})
	}
}
