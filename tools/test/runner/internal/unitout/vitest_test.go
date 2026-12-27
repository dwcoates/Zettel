package unitout

import (
	"reflect"
	"strings"
	"testing"
)

func vitestEnd(name, state, rest string) string {
	return VitestEndMarker + `{"file":"/pkg/a.test.ts","name":"` + name + `","state":"` + state + `","seconds":0.5` + rest + `}`
}

func vitestBegin(name string) string {
	return VitestBeginMarker + `{"file":"/pkg/a.test.ts","name":"` + name + `"}`
}

func vitestResult(name, outcome string, f *Failure) Test {
	return Test{Suite: "w", Name: "a.test.ts > " + name, Outcome: outcome, File: "a.test.ts", Seconds: 0.5, Failure: f}
}

func TestParseVitest(t *testing.T) {
	ran := vitestResult("ran", Pass, nil)
	ran.Start = at(0.5)
	cut := Test{Suite: "w", Name: "a.test.ts > hung", Outcome: Fail, File: "a.test.ts",
		Failure: &Failure{CutOff: true, Text: "the unit's process ended before this test did"}}
	tests := []struct {
		name    string
		out     []string
		passed  bool
		want    []Test
		wantErr string
	}{
		{name: "passed, skipped and todo tests, each with its start", passed: true, out: []string{
			"a console line", vitestEnd("ran", "pass", `,"start":1800000000.5`), vitestEnd("s", "skip", ""), vitestEnd("o", "todo", ""), VitestDoneMarker + "3",
		}, want: []Test{ran, vitestResult("s", Skip, nil), vitestResult("o", Skip, nil)}},
		{name: "two failures are kept apart", out: []string{
			vitestEnd("one", "fail", `,"failure":"AssertionError: one\n- a\n+ b"`), vitestEnd("two", "fail", `,"failure":"Error: two"`),
		}, want: []Test{
			vitestResult("one", Fail, &Failure{Text: "AssertionError: one\n- a\n+ b"}),
			vitestResult("two", Fail, &Failure{Text: "Error: two"}),
		}},
		{name: "a test that began and never ended is cut off", out: []string{
			vitestBegin("hung"), vitestBegin("ok"), vitestEnd("ok", "pass", ""),
		}, want: []Test{vitestResult("ok", Pass, nil), cut}},
		{name: "a passed run that never said it ended", passed: true, out: []string{vitestEnd("x", "pass", "")}, wantErr: "(-1: never)"},
		{name: "a passed run short of its count", passed: true, out: []string{VitestDoneMarker + "2"}, wantErr: "ended with 2 tests"},
		{name: "a count that is no number", out: []string{VitestDoneMarker + "x"}, wantErr: "unreadable reporter line"},
		{name: "a line that is not JSON", out: []string{VitestEndMarker + "{"}, wantErr: "unreadable reporter line"},
		{name: "an unknown state", out: []string{vitestEnd("x", "run", "")}, wantErr: `in state "run"`},
		{name: "a negative time", out: []string{VitestEndMarker + `{"name":"x","state":"pass","seconds":-1}`}, wantErr: "taking -1 seconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseVitest("w", "/pkg", []byte(strings.Join(tt.out, "\n")), tt.passed)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q in it", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseVitest = %s, %v; want %s", show(got), err, show(tt.want))
			}
		})
	}
}

func TestVitestMarkerLine(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{line: VitestBeginMarker + "{}", want: true},
		{line: VitestEndMarker + "{}", want: true},
		{line: VitestDoneMarker + "1", want: true},
		{line: " " + VitestDoneMarker + "1"},
		{line: "a console line"},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			// Act
			got := VitestMarkerLine([]byte(tt.line))

			// Assert
			if got != tt.want {
				t.Fatalf("VitestMarkerLine(%q) = %v, want %v", tt.line, got, tt.want)
			}
		})
	}
}
