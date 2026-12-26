package main

import (
	"testing"
	"time"

	"zettel/daemon/internal/durationknob"
)

// refusedValues are every way a set knob can be no positive duration.
var refusedValues = []string{"soon", "0s", "-1s"}

// TestEveryDurationKnobRefusesInTheSharedWords pins that the knobs actually go
// through the one parse (internal/durationknob, which the Resource Manager's
// knobs share: cmd/zettel-resources' knob_test.go), naming the daemon: a knob
// that hand-rolled its own would refuse in words of its own, and this table
// would catch the divergence.
func TestEveryDurationKnobRefusesInTheSharedWords(t *testing.T) {
	cases := []struct {
		name    string
		env     string
		resolve func(value string) (time.Duration, error)
	}{
		{"any knob", "KNOB", func(value string) (time.Duration, error) { return resolveDurationKnob("KNOB", value, time.Minute) }},
		{"start bound", envStartSessionBound, resolveStartBound},
	}
	for _, tc := range cases {
		for _, value := range refusedValues {
			t.Run(tc.name+"/"+value, func(t *testing.T) {
				// Arrange.
				_, shared := durationknob.Parse(tc.env, value)

				// Act.
				_, got := tc.resolve(value)

				// Assert.
				if got == nil || got.Error() != "zettel: "+shared.Error() {
					t.Fatalf("%s refused %q with %v, want the shared refusal %v naming zettel", tc.name, value, got, shared)
				}
			})
		}
	}
}

func TestResolveDurationKnobAnswersTheFallbackWhenBlank(t *testing.T) {
	// Arrange, Act.
	got, err := resolveDurationKnob("KNOB", "  ", time.Minute)

	// Assert.
	if err != nil || got != time.Minute {
		t.Fatalf("resolveDurationKnob(blank) = (%v, %v), want the fallback", got, err)
	}
}

func TestResolveDurationKnobParsesASetValue(t *testing.T) {
	// Arrange, Act.
	got, err := resolveDurationKnob("KNOB", "3s", time.Minute)

	// Assert.
	if err != nil || got != 3*time.Second {
		t.Fatalf("resolveDurationKnob(3s) = (%v, %v), want 3s", got, err)
	}
}
