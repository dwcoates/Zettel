package perfphase

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// declinedPhase is a phase whose current calibration declined, for REASON.
func declinedPhase(reason string) *Phase {
	p := &Phase{}
	p.SetCalibration(Calibration{Loopback: 4 * time.Millisecond, CPU: CPUBaseline, Declined: true, Reason: reason})
	return p
}

// TestDeclineAreaSkipsBeforeTheChildStarts is the whole point of DeclineArea:
// a declined area must END, not proceed to the work whose bound it would then
// miss. A run of TestPerfWebappLayer on a saturated box declined at
// calibration, started its vitest child anyway, spent the child's whole bound
// and failed on it.
//
// A subtest is used because t.Skipf unwinds its own goroutine, so what ran can
// only be read from outside it.
func TestDeclineAreaSkipsBeforeTheChildStarts(t *testing.T) {
	// Arrange
	p := declinedPhase("a test installed this verdict")
	reachedTheWorkAfterTheDecline, skipped := false, false

	// Act
	t.Run("declined-area", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		p.DeclineArea(t, Assertion{Name: "perf-example-assertion"})
		// A child would be started HERE. Nothing below a decline may run.
		reachedTheWorkAfterTheDecline = true
	})

	// Assert
	if reachedTheWorkAfterTheDecline {
		t.Fatal("a DECLINED area ran the work after the decline; it must end before its child is started")
	}
	if !skipped {
		t.Fatal("a DECLINED area was not skipped; a decline is neither a pass nor a failure")
	}
}

// TestDeclineAreaRecordsOneDeclinedRowPerAssertion pins the loud half: a green
// run that measured nothing must still say so in the phase's summary, once per
// assertion the area owns and under that assertion's own name.
func TestDeclineAreaRecordsOneDeclinedRowPerAssertion(t *testing.T) {
	// Arrange
	p := declinedPhase("a test installed this verdict")
	area := []Assertion{{Name: "perf-row-one", P50Budget: time.Second}, {Name: "perf-row-two"}}

	// Act
	t.Run("declined-area", func(t *testing.T) { p.DeclineArea(t, area...) })

	// Assert
	want := []Row{{Name: "perf-row-one", Verdict: Declined}, {Name: "perf-row-two", Verdict: Declined}}
	if !slices.Equal(p.rows, want) {
		t.Fatalf("a DECLINED area recorded %+v, want one declined row per assertion, %+v", p.rows, want)
	}
}

// TestADeclinedCalibrationNamesItsReason pins the other half of "never a
// silent skip": the skip and the summary carry the probe numbers, because a
// bare skip is the thing a reader's eye passes over.
func TestADeclinedCalibrationNamesItsReason(t *testing.T) {
	// Arrange
	p := declinedPhase("a test installed this verdict")

	// Act
	summary := p.Calibration().String()

	// Assert
	for _, want := range []string{"DECLINED", "a test installed this verdict", "4ms"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the calibration a declined skip carries reads %q, want it to name %q", summary, want)
		}
	}
}
