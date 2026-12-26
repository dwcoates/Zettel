package unitout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseItemLinesRejectsInvalidReports(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    []string
		wantErr string
	}{
		{name: "missing", out: "TESTRUN-ITEM core 1\n", want: []string{"core", "stamps"}, wantErr: "no timing reported"},
		{name: "duplicate", out: "TESTRUN-ITEM core 1\nTESTRUN-ITEM core 2\n", want: []string{"core"}, wantErr: "reported twice"},
		{name: "not numeric", out: "TESTRUN-ITEM core slow\n", want: []string{"core"}, wantErr: "unreadable item timing"},
		{name: "negative", out: "TESTRUN-ITEM core -1\n", want: []string{"core"}, wantErr: "unreadable item timing"},
		{name: "unrequested", out: "TESTRUN-ITEM core 1\nTESTRUN-ITEM extra 2\n", want: []string{"core"}, wantErr: "timings reported for 2 items"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := ParseItemLines([]byte(tt.out), tt.want)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseItemLines(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    []string
		wantErr string
	}{
		{
			name: "one line per file",
			out:  "Ran 3 tests\nTESTRUN-ITEM test-a.el 1.500000\nnoise\nTESTRUN-ITEM test-b.el 0.250000\n",
			want: []string{"test-a.el", "test-b.el"},
		},
		{name: "a file with no line fails", out: "TESTRUN-ITEM test-a.el 1.0\n", want: []string{"test-a.el", "test-b.el"}, wantErr: "no timing reported for [test-b.el]"},
		{name: "a file reported twice fails", out: "TESTRUN-ITEM test-a.el 1.0\nTESTRUN-ITEM test-a.el 1.0\n", want: []string{"test-a.el"}, wantErr: "reported twice"},
		{name: "an unrequested file fails", out: "TESTRUN-ITEM test-a.el 1.0\nTESTRUN-ITEM test-z.el 1.0\n", want: []string{"test-a.el"}, wantErr: "timings reported for 2 items"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseItemLines([]byte(tt.out), tt.want)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got["test-a.el"] != 1.5 || got["test-b.el"] != 0.25 {
				t.Fatalf("ParseItemLines = %v, %v", got, err)
			}
		})
	}
}

func TestParseGoTestItems(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    []string
		wantA   float64
		wantB   float64
		wantErr string
	}{
		{
			name:  "parallel subtest time belongs to its top-level item",
			out:   "=== RUN   TestA\n--- PASS: TestA (1.25s)\n    --- PASS: TestA/sub (9.00s)\n--- SKIP: TestB (0.00s)\n",
			want:  []string{"TestA", "TestB"},
			wantA: 9,
		},
		{
			name:  "a sequential parent's inclusive time is not double counted",
			out:   "--- PASS: TestA (10.00s)\n    --- PASS: TestA/one (4.00s)\n    --- PASS: TestA/two (5.00s)\n--- PASS: TestB (0.50s)\n",
			want:  []string{"TestA", "TestB"},
			wantA: 10,
			wantB: 0.5,
		},
		{name: "a test with no result line fails", out: "--- PASS: TestA (1.00s)\n", want: []string{"TestA", "TestC"}, wantErr: "no timing reported for [TestC]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := ParseGoTestItems([]byte(tt.out), tt.want)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got["TestA"] != tt.wantA || got["TestB"] != tt.wantB {
				t.Fatalf("ParseGoTestItems = %v, %v", got, err)
			}
		})
	}
}

func TestParseVitestItems(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    []string
		wantErr string
	}{
		{name: "costs keyed relative to the package", body: `{"/p/test/a.test.ts": 2.5, "/p/test/b.test.ts": 0.5}`, want: []string{"test/a.test.ts", "test/b.test.ts"}},
		{name: "not json fails", body: `{`, want: []string{"test/a.test.ts"}, wantErr: "is not an items-reporter file"},
		{name: "a negative cost fails", body: `{"/p/test/a.test.ts": -1}`, want: []string{"test/a.test.ts"}, wantErr: "negative cost"},
		{name: "a missing file fails", body: `{"/p/test/a.test.ts": 1}`, want: []string{"test/a.test.ts", "test/b.test.ts"}, wantErr: "no timing reported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "items.json")
			if err := os.WriteFile(path, []byte(tt.body), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := ParseVitestItems(path, "/p", tt.want)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got["test/a.test.ts"] != 2.5 || got["test/b.test.ts"] != 0.5 {
				t.Fatalf("ParseVitestItems = %v, %v", got, err)
			}
		})
	}
}

func TestParseVitestItemsOfAMissingReportFails(t *testing.T) {
	// Act
	_, err := ParseVitestItems(filepath.Join(t.TempDir(), "none.json"), "/p", nil)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "read the chunk's per-file costs") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseGoTestItemsReadsPastALineLongerThanAnyScanBuffer(t *testing.T) {
	// Arrange
	out := []byte(strings.Repeat("y", 65*1024*1024) + "\n--- PASS: TestA (1.50s)\n")

	// Act
	got, err := ParseGoTestItems(out, []string{"TestA"})

	// Assert
	if err != nil || got["TestA"] != 1.5 {
		t.Fatalf("ParseGoTestItems = %v, %v", got, err)
	}
}

func TestUnder(t *testing.T) {
	tests := []struct {
		name, path, want, wantErr string
	}{
		{name: "a file inside", path: "/p/test/a.ts", want: "test/a.ts"},
		{name: "the directory itself", path: "/p", want: "."},
		{name: "a sibling", path: "/q/a.ts", wantErr: "/q/a.ts is not under /p"},
		{name: "the parent", path: "/", wantErr: "/ is not under /p"},
		{name: "a name that only starts with dots", path: "/p/..a", want: "..a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Under("/p", tt.path)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Under = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
