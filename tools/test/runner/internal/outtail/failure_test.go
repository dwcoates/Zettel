package outtail

import (
	"fmt"
	"strings"
	"testing"
)

func TestOfFailure(t *testing.T) {
	passing := strings.Repeat("=== RUN   TestOther\n--- PASS: TestOther (0.00s)\n", 200)
	tests := []struct {
		name    string
		output  string
		want    []string
		without []string
	}{
		{name: "a verbose Go test's message precedes its report",
			output: passing + "=== RUN   TestX\n    x_test.go:7: got 1, want 2\n--- FAIL: TestX (0.00s)\n" + passing + "FAIL\n",
			want:   []string{"x_test.go:7: got 1, want 2", "--- FAIL: TestX", gap, "\nFAIL\n"}},
		{name: "a quiet Go test's message follows its report",
			output: passing + "--- FAIL: TestX (0.00s)\n    x_test.go:7: got 1, want 2\n" + passing,
			want:   []string{"x_test.go:7: got 1, want 2"}},
		{name: "a shell harness's failed case",
			output: strings.Repeat("  PASS: a case\n", 500) + "  FAIL: the files listed\n        docs/a.md:3\n" + strings.Repeat("  PASS: a case\n", 500),
			want:   []string{"FAIL: the files listed", "docs/a.md:3"}},
		{name: "an ERT test's report",
			output: strings.Repeat("   passed  1/40  a-test\n", 300) + "   FAILED  2/40  b-test (0.1 sec)\n" + strings.Repeat("   passed  3/40  c-test\n", 300),
			want:   []string{"FAILED  2/40  b-test"}},
		{name: "a vitest test's report",
			output: strings.Repeat(" ok a\n", 1000) + " FAIL  test/a.test.ts > draws\nAssertionError: expected 1 to be 2\n" + strings.Repeat(" ok a\n", 1000),
			want:   []string{"FAIL  test/a.test.ts > draws", "expected 1 to be 2"}},
		{name: "output with no failed test's report is quoted by its end",
			output: passing + "panic: runtime error\n", want: []string{"panic: runtime error\n"}, without: []string{gap}},
		{name: "two failures far apart are both quoted, with what lies between left out",
			output: passing + "--- FAIL: TestA (0.00s)\n" + passing + "--- FAIL: TestB (0.00s)\n" + passing,
			want:   []string{"--- FAIL: TestA", "--- FAIL: TestB"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := OfFailure([]byte(tt.output))

			// Assert
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("OfFailure left out %q:\n%s", want, got)
				}
			}
			for _, not := range tt.without {
				if strings.Contains(got, not) {
					t.Errorf("OfFailure quotes %q:\n%s", not, got)
				}
			}
			if len(got) > Bytes {
				t.Errorf("OfFailure = %d bytes, want at most %d", len(got), Bytes)
			}
		})
	}
}

func TestOfFailureQuotesAShortOutputWhole(t *testing.T) {
	// Act
	got := OfFailure([]byte("--- FAIL: TestX\nFAIL\n"))

	// Assert
	if got != "--- FAIL: TestX\nFAIL\n" {
		t.Fatalf("OfFailure = %q", got)
	}
}

func TestOfFailureQuotesNoLineTwice(t *testing.T) {
	// Arrange: a subtest and its parent report on neighboring lines.
	output := strings.Repeat("=== RUN   TestOther\n", 400) + "    x_test.go:7: the one message\n    --- FAIL: TestX/a (0.00s)\n--- FAIL: TestX (0.00s)\n" + strings.Repeat("=== RUN   TestOther\n", 400)

	// Act
	got := OfFailure([]byte(output))

	// Assert
	if n := strings.Count(got, "the one message"); n != 1 {
		t.Fatalf("the message is quoted %d times:\n%s", n, got)
	}
}

func TestOfFailureStaysWithinTheBoundUnderManyFailures(t *testing.T) {
	// Arrange
	var b strings.Builder
	for i := range 500 {
		fmt.Fprintf(&b, "--- FAIL: Test%d (0.00s)\n    x_test.go:%d: a message\n", i, i)
	}

	// Act
	got := OfFailure([]byte(b.String()))

	// Assert
	if len(got) > Bytes || !strings.HasPrefix(got, "--- FAIL: Test0 ") {
		t.Fatalf("OfFailure = %d bytes beginning %q", len(got), got[:40])
	}
}
