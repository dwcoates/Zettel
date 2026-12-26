package runline

import (
	"testing"
	"time"
)

func TestFormatStampsWallTimeToTheMillisecondWithItsZone(t *testing.T) {
	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{name: "UTC", at: time.Date(2026, 12, 26, 7, 55, 39, 123_456_789, time.UTC), want: "[zettel-tests] 2026-12-26T07:55:39.123Z hello\n"},
		{name: "a zone west of UTC, a whole second", at: time.Date(2026, 12, 26, 3, 55, 39, 0, time.FixedZone("EDT", -4*3600)), want: "[zettel-tests] 2026-12-26T03:55:39.000-04:00 hello\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Format(tt.at, "hello")

			// Assert
			if got != tt.want {
				t.Fatalf("Format() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMessage(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
		ok   bool
	}{
		{name: "a stamped line", line: "[zettel-tests] 2026-12-26T03:55:39.000-04:00 daemon: starting", want: "daemon: starting", ok: true},
		{name: "a stamped UTC line", line: "[zettel-tests] 2026-12-26T07:55:39.123Z ERROR: no", want: "ERROR: no", ok: true},
		{name: "an unstamped line", line: "[zettel-tests] daemon: starting", want: "daemon: starting", ok: true},
		{name: "an unstamped line of one word", line: "[zettel-tests] done", want: "done", ok: true},
		{name: "a line without the prefix", line: "daemon: starting"},
		{name: "the prefix inside a line", line: "quoted [zettel-tests] daemon: starting"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, ok := Message(tt.line)

			// Assert
			if got != tt.want || ok != tt.ok {
				t.Fatalf("Message(%q) = (%q, %v), want (%q, %v)", tt.line, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestUnstampedRemovesEveryLinesStamp(t *testing.T) {
	// Act
	got := Unstamped("[zettel-tests] 2026-12-26T07:55:39.123Z a\noutput\n[zettel-tests] b\n")

	// Assert
	if want := "[zettel-tests] a\noutput\n[zettel-tests] b\n"; got != want {
		t.Fatalf("Unstamped() = %q, want %q", got, want)
	}
}
