package unitout

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseXCTest(t *testing.T) {
	start := func(c string) string { return "Test Case '-[T.C " + c + "]' started." }
	end := func(c, how string) string { return "Test Case '-[T.C " + c + "]' " + how + " (0.500 seconds)." }
	test := func(c, outcome string, f *Failure) Test {
		return Test{Suite: "l", Name: "T.C " + c, Outcome: outcome, Seconds: 0.5, Failure: f}
	}
	crash := "T/C.swift:9: Fatal error: nil"
	tests := []struct {
		name   string
		out    []string
		passed bool
		want   []Test
	}{
		{name: "passed and skipped cases carry no failure", passed: true, out: []string{
			start("p"), "a print", end("p", "passed"), start("s"), end("s", "skipped"),
		}, want: []Test{test("p", Pass, nil), test("s", Skip, nil)}},
		{name: "two failures are kept apart", out: []string{
			start("a"), "C.swift:1: error: a is wrong", end("a", "failed"),
			start("b"), "C.swift:2: error: b is wrong", end("b", "failed"),
		}, want: []Test{
			test("a", Fail, &Failure{Text: "C.swift:1: error: a is wrong"}),
			test("b", Fail, &Failure{Text: "C.swift:2: error: b is wrong"}),
		}},
		{name: "a case that crashed is cut off", out: []string{start("c"), crash}, want: []Test{
			{Suite: "l", Name: "T.C c", Outcome: Fail, Failure: &Failure{CutOff: true, Text: crash + "\n" + crash}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseXCTest("l", []byte(strings.Join(tt.out, "\n")), tt.passed)

			// Assert
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseXCTest = %s, %v; want %s", show(got), err, show(tt.want))
			}
		})
	}
}
