package clocktest

import (
	"testing"
	"time"
)

var epoch = time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)

func TestSameInstant(t *testing.T) {
	early := epoch
	alsoEarly := epoch.In(time.FixedZone("elsewhere", 3600))
	late := epoch.Add(time.Second)
	tests := []struct {
		name string
		a, b *time.Time
		want bool
	}{
		{name: "both nil", want: true},
		{name: "one nil", a: &early, want: false},
		{name: "the other nil", b: &early, want: false},
		{name: "the same instant in another zone", a: &early, b: &alsoEarly, want: true},
		{name: "different instants", a: &early, b: &late, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := SameInstant(tt.a, tt.b)

			// Assert.
			if got != tt.want {
				t.Fatalf("SameInstant(%v, %v) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}
