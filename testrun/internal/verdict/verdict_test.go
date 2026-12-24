package verdict

import (
	"errors"
	"testing"
)

func TestExited(t *testing.T) {
	tests := []struct {
		name     string
		exit     int
		timedOut bool
		waitErr  error
		want     Verdict
	}{
		{name: "a zero exit passed", want: Verdict{Passed: true}},
		{name: "any other exit failed with it", exit: 3, want: Verdict{Exit: 3}},
		{name: "a unit killed at its limit failed though it exited zero", timedOut: true, want: Verdict{}},
		{name: "a unit killed at its limit keeps its exit", exit: 2, timedOut: true, want: Verdict{Exit: 2}},
		{name: "a process that could not be waited for failed", waitErr: errors.New("no child"), want: Verdict{Exit: -1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Exited(tt.exit, tt.timedOut, tt.waitErr)

			// Assert
			if got != tt.want {
				t.Fatalf("Exited = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestReported(t *testing.T) {
	broken := errors.New("unreadable")
	tests := []struct {
		name string
		v    Verdict
		err  error
		want Verdict
	}{
		{"a pass that reported what it promised stays one", Verdict{Passed: true}, nil, Verdict{Passed: true}},
		{"a pass that reported nothing readable failed", Verdict{Passed: true}, broken, Verdict{Exit: 1}},
		{"a failure keeps its exit", Verdict{Exit: 3}, broken, Verdict{Exit: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.v.Reported(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("Reported = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestRanNamed(t *testing.T) {
	tests := []struct {
		name  string
		v     Verdict
		count int
		want  Verdict
	}{
		{"a pass that ran a named test stays one", Verdict{Passed: true}, 1, Verdict{Passed: true}},
		{"a pass that ran none of them failed", Verdict{Passed: true}, 0, Verdict{Exit: 1}},
		{"a failure keeps its exit", Verdict{Exit: 3}, 0, Verdict{Exit: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.v.RanNamed(tt.count)

			// Assert
			if got != tt.want {
				t.Fatalf("RanNamed = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestOfUnit(t *testing.T) {
	tests := []struct {
		name           string
		ran            int
		failed, cut    bool
		passed, judged bool
	}{
		{name: "every process passed", ran: 2, passed: true, judged: true},
		{name: "one failed", ran: 2, failed: true, judged: true},
		{name: "one failed and another never ran", ran: 1, failed: true, cut: true, judged: true},
		{name: "one never ran and none failed", ran: 1, cut: true},
		{name: "nothing ran"},
		{name: "everything was cut", cut: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			passed, judged := OfUnit(tt.ran, tt.failed, tt.cut)

			// Assert
			if passed != tt.passed || judged != tt.judged {
				t.Fatalf("OfUnit = %v, %v; want %v, %v", passed, judged, tt.passed, tt.judged)
			}
		})
	}
}
