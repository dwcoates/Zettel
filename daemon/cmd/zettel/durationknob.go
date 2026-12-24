package main

import (
	"fmt"
	"time"

	"zettel/daemon/internal/durationknob"
)

// resolveDurationKnob is a positive-duration knob whose UNSET value is a
// default: blank answers fallback, and anything else goes through the one
// shared parse (internal/durationknob), naming this command in its refusal.
func resolveDurationKnob(name, value string, fallback time.Duration) (time.Duration, error) {
	d, err := durationknob.Resolve(name, value, fallback)
	if err != nil {
		return 0, fmt.Errorf("zettel: %w", err)
	}
	return d, nil
}
