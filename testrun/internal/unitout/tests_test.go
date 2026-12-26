package unitout

import (
	"strings"
	"testing"
	"time"
)

func at(s float64) time.Time {
	return time.Unix(1_800_000_000, 0).Add(time.Duration(s * float64(time.Second)))
}

func TestStartLineRoundTripsItsInstant(t *testing.T) {
	// Arrange
	want := time.Unix(1_800_000_000, 123_456_789)

	// Act
	name, got, ok, err := startOf(StartLine(want, "TestX/y"))

	// Assert
	if err != nil || !ok || name != "TestX/y" || !got.Equal(want) {
		t.Fatalf("startOf(StartLine) = %q, %v, %v, %v; want TestX/y at %v", name, got, ok, err, want)
	}
}

func TestWithLogRecords(t *testing.T) {
	tests := []struct {
		name    string
		counts  map[string]int
		want    map[string]int
		wantErr string
	}{
		{name: "each counted test gets its records", counts: map[string]int{"TestA": 7, "TestA/sub": 2}, want: map[string]int{"internal/x.TestA": 7, "internal/x.TestA/sub": 2}},
		{name: "no counts leave every test uncounted", counts: nil, want: map[string]int{}},
		{name: "a count naming no reported test is refused", counts: map[string]int{"TestA": 1, "TestGone": 3}, wantErr: "did not report: TestGone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			reported := []Test{{Name: "internal/x.TestA"}, {Name: "internal/x.TestA/sub"}, {Name: "internal/x.TestB"}}

			// Act
			err := WithLogRecords(reported, "internal/x", tt.counts)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range reported {
				want, counted := tt.want[r.Name]
				if r.HasLogRecords != counted || r.LogRecords != want {
					t.Fatalf("%s: records %d (counted %v), want %d (%v)", r.Name, r.LogRecords, r.HasLogRecords, want, counted)
				}
			}
		})
	}
}

func TestTimed(t *testing.T) {
	started := time.Unix(100, 0)
	tests := []struct {
		name    string
		tests   []Test
		want    bool
		wantErr string
	}{
		{name: "every test says", tests: []Test{{Start: started, Seconds: 1}, {Start: started}}, want: true},
		{name: "none says", tests: []Test{{Seconds: 1}, {Seconds: 3}}},
		{name: "one that never ran counts as neither", tests: []Test{{Start: started, Seconds: 1}, {Name: "skipped"}}, want: true},
		{name: "one that ran and does not say, beside one that does", tests: []Test{{Start: started, Seconds: 1}, {Seconds: 1}}, wantErr: "1 of the unit's tests say when they started and 1 that took time do not"},
		{name: "no tests"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Timed(tt.tests)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Timed = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}
