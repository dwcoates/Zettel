package unitout

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseERTReadsEveryResultLine(t *testing.T) {
	// Arrange
	out := []byte(strings.Join([]string{
		"Running 3 tests (2026-10-23 17:00:54-0400, selector `t')",
		"   passed  1/3  zettel-test-a (0.000231 sec)",
		"   FAILED  2/3  zettel-test-b (1.500000 sec) at src/emacs/lisp/test-x.el:12",
		"  skipped  3/3  zettel-test-c (0.000010 sec)",
		"Ran 3 tests, 1 results as expected",
	}, "\n"))

	// Act
	got, err := ParseERT("elisp", out, false)

	// Assert
	want := []Test{
		{Suite: "elisp", Name: "zettel-test-a", Outcome: Pass, Seconds: 0.000231},
		{Suite: "elisp", Name: "zettel-test-b", Outcome: Fail, Seconds: 1.5,
			Failure: &Failure{Text: "FAILED  2/3  zettel-test-b (1.500000 sec) at src/emacs/lisp/test-x.el:12"}},
		{Suite: "elisp", Name: "zettel-test-c", Outcome: Skip, Seconds: 0.00001},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseERT = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseERTGivesEachTestTheFileWhoseItemLineFollowsIt(t *testing.T) {
	// Arrange: the driver runs each file's tests, then ends the file with its
	// item line; the last file crashed before its line.
	out := []byte(strings.Join([]string{
		"   passed  1/2  zettel-test-a (0.000231 sec)",
		"   FAILED  2/2  zettel-test-b (0.000100 sec)",
		ItemMarker + " test-x.el 0.500000",
		"   passed  1/1  zettel-test-c (0.000010 sec)",
		ItemMarker + " test-y.el 0.250000",
		"   passed  1/1  zettel-test-d (0.000010 sec)",
	}, "\n"))

	// Act
	got, err := ParseERT("elisp", out, false)

	// Assert
	if err != nil {
		t.Fatalf("ParseERT: %v", err)
	}
	files := map[string]string{}
	for _, tt := range got {
		files[tt.Name] = tt.File
	}
	want := map[string]string{"zettel-test-a": "test-x.el", "zettel-test-b": "test-x.el", "zettel-test-c": "test-y.el", "zettel-test-d": ""}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

func TestParseERTGivesEachTestTheStartTheDriverWrote(t *testing.T) {
	// Arrange: the driver writes six decimals.
	out := []byte(strings.Join([]string{
		StartMarker + " 1800000000.250000 zettel-test-a",
		"   passed  1/1  zettel-test-a (0.000231 sec)",
	}, "\n"))

	// Act
	got, err := ParseERT("elisp", out, true)

	// Assert
	if err != nil || len(got) != 1 || !got[0].Start.Equal(at(0.25)) {
		t.Fatalf("ParseERT = %+v, %v; want zettel-test-a started at %v", got, err, at(0.25))
	}
}

func TestParseERTGivesEachFailedTestItsOwnText(t *testing.T) {
	stamp := func(name string) string { return StartMarker + " 1800000000.000000 " + name }
	failed := func(name, text string) Test {
		return Test{Suite: "e", Name: name, Outcome: Fail, Start: at(0), Failure: &Failure{Text: text}}
	}
	cut := failed("g", "noise of g\nthe unit's process ended before this test did")
	cut.Failure.CutOff = true
	tests := []struct {
		name   string
		out    []string
		passed bool
		want   []Test
	}{
		{name: "a passed and a skipped test carry no failure", passed: true, out: []string{
			stamp("p"), "a message", "   passed  1/2  p (0.000000 sec)", stamp("s"), "  skipped  2/2  s (0.000000 sec)",
		}, want: []Test{{Suite: "e", Name: "p", Outcome: Pass, Start: at(0)}, {Suite: "e", Name: "s", Outcome: Skip, Start: at(0)}}},
		{name: "two failures are kept apart, each its condition without its backtrace", out: []string{
			stamp("e"), "noise", "Test e backtrace:", "  error(\"boom\")", "Test e condition:", "    (error \"boom\")",
			"   FAILED  1/2  e (0.000000 sec) at t.el:4",
			stamp("f"), "Test f condition:", "    (ert-test-failed)", "   FAILED  2/2  f (0.000000 sec) at t.el:3",
		}, want: []Test{
			failed("e", "FAILED  1/2  e (0.000000 sec) at t.el:4\nTest e condition:\n    (error \"boom\")"),
			failed("f", "FAILED  2/2  f (0.000000 sec) at t.el:3\nTest f condition:\n    (ert-test-failed)"),
		}},
		{name: "a test running when the process ended is cut off", out: []string{
			stamp("g"), "noise of g",
		}, want: []Test{cut}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseERT("e", []byte(strings.Join(tt.out, "\n")), tt.passed)

			// Assert
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseERT = %s, %v; want %s", show(got), err, show(tt.want))
			}
		})
	}
}

func TestParseERTCutsAHeavyFailureToTheBoundKeepingItsCondition(t *testing.T) {
	// Arrange
	out := []string{StartMarker + " 1800000000.000000 h", "Test h condition:"}
	for range 500 {
		out = append(out, strings.Repeat("m", 40))
	}
	out = append(out, "the end", "   FAILED  1/1  h (0.000000 sec)")

	// Act
	got, err := ParseERT("e", []byte(strings.Join(out, "\n")), false)

	// Assert
	if err != nil || len(got) != 1 {
		t.Fatalf("ParseERT = %s, %v", show(got), err)
	}
	f := got[0].Failure
	if len(f.Text) > TextBytes || f.Omitted == 0 || !strings.Contains(f.Text, "Test h condition:") || !strings.HasSuffix(f.Text, "the end") {
		t.Fatalf("failure = %d bytes, %d omitted:\n%s", len(f.Text), f.Omitted, f.Text)
	}
}
