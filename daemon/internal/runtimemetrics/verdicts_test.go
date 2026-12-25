package runtimemetrics

import (
	"testing"
	"time"

	"zettel/daemon/internal/classifier"
)

func TestClassifierVerdictsAreTimedByProcessAndOutcome(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	s.ObserveVerdict(classifier.ProcessReady, false, 750*time.Millisecond)
	s.ObserveVerdict(classifier.ProcessReady, false, 1250*time.Millisecond)
	s.ObserveVerdict(classifier.ProcessCold, true, 15*time.Second)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_classifier_verdict_seconds_count{outcome="verdict",process="ready"} 2`,
		`zettel_classifier_verdict_seconds_sum{outcome="verdict",process="ready"} 2`,
		`zettel_classifier_verdict_seconds_bucket{outcome="verdict",process="ready",le="0.75"} 1`,
		`zettel_classifier_verdict_seconds_count{outcome="failed",process="cold"} 1`,
		// Served from 0, so increase_pure reads the first one.
		`zettel_classifier_verdict_seconds_count{outcome="verdict",process="cold"} 0`,
		`zettel_classifier_verdict_seconds_count{outcome="failed",process="ready"} 0`,
	)
}

func TestTimingAVerdictNoProcessGavePanics(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("timing a verdict that asked no process must panic")
		}
	}()

	// Act
	s.ObserveVerdict(classifier.ProcessNone, false, time.Second)
}

func TestTheOffSurfaceTimesNoVerdict(t *testing.T) {
	// Arrange
	var s *Surface

	// Act and assert: the off surface takes the verdict and records nothing.
	s.ObserveVerdict(classifier.ProcessCold, false, time.Second)
}
