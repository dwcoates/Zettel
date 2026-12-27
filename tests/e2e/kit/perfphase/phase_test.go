package perfphase

import (
	"bytes"
	"errors"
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

// TestCalibrateDeclinesEachProbeThatRanTooSlow pins the guard's limit on each
// probe apart: a reading past Factor times its baseline declines and is named,
// and one at that limit does not.
func TestCalibrateDeclinesEachProbeThatRanTooSlow(t *testing.T) {
	const (
		loopbackLimit = LoopbackBaseline * 3 / 2
		cpuLimit      = CPUBaseline * 3 / 2
	)
	tests := []struct {
		name          string
		loopback, cpu time.Duration
		wantNamed     []string
		wantUnnamed   []string
	}{
		{name: "both at their baselines", loopback: LoopbackBaseline, cpu: CPUBaseline, wantUnnamed: []string{"loopback", "cpu"}},
		{name: "both at the limit", loopback: loopbackLimit, cpu: cpuLimit, wantUnnamed: []string{"loopback", "cpu"}},
		{name: "a slow loopback", loopback: 2 * LoopbackBaseline, cpu: CPUBaseline, wantNamed: []string{"loopback 460µs is 2.0x"}, wantUnnamed: []string{"cpu"}},
		{name: "a slow cpu", loopback: LoopbackBaseline, cpu: 2 * CPUBaseline, wantNamed: []string{"cpu 84ms is 2.0x"}, wantUnnamed: []string{"loopback"}},
		{name: "both slow", loopback: 2 * LoopbackBaseline, cpu: 2 * CPUBaseline, wantNamed: []string{"loopback 460µs is 2.0x", "cpu 84ms is 2.0x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Calibrate(tt.loopback, tt.cpu)

			// Assert
			if got.Loopback != tt.loopback || got.CPU != tt.cpu {
				t.Errorf("Calibrate kept the readings (%s, %s), want (%s, %s)", got.Loopback, got.CPU, tt.loopback, tt.cpu)
			}
			if want := len(tt.wantNamed) > 0; got.Declined != want {
				t.Errorf("Calibrate declined = %v (%q), want %v", got.Declined, got.Reason, want)
			}
			for _, want := range tt.wantNamed {
				if !strings.Contains(got.Reason, want) {
					t.Errorf("the reason reads %q, want it to name %q", got.Reason, want)
				}
			}
			for _, unwanted := range tt.wantUnnamed {
				if strings.Contains(got.Reason, unwanted) {
					t.Errorf("the reason reads %q, want it silent on the %s probe", got.Reason, unwanted)
				}
			}
		})
	}
}

// declinedNote is what the summary says of a phase that declined anything.
const declinedNote = "PERF DECLINED: at least one assertion"

// TestReportWritesNothingForAPhaseThatTookNoAssertion covers a run whose
// selection held no perf test: a calibration alone is no summary.
func TestReportWritesNothingForAPhaseThatTookNoAssertion(t *testing.T) {
	// Arrange
	p := declinedPhase("a test installed this verdict")
	var out bytes.Buffer

	// Act
	err := p.Report(&out)

	// Assert
	if err != nil || out.Len() != 0 {
		t.Fatalf("Report = (%q, %v), want nothing written", out.String(), err)
	}
}

// TestReportWritesOneLinePerRowUnderItsOwnName pins the summary's body.
func TestReportWritesOneLinePerRowUnderItsOwnName(t *testing.T) {
	// Arrange
	p := &Phase{}
	p.SetCalibration(Calibrate(LoopbackBaseline, CPUBaseline))
	p.Record(Row{Name: "perf-row-one", N: 20, P50: 3 * time.Millisecond, P95: 7 * time.Millisecond, P50Budget: 5 * time.Millisecond, P95Budget: 9 * time.Millisecond, Verdict: Pass})
	p.Record(Row{Name: "perf-row-two", Verdict: Fail})
	var out bytes.Buffer

	// Act
	err := p.Report(&out)

	// Assert
	if err != nil {
		t.Fatalf("Report = %v, want the summary written", err)
	}
	lines := map[string][]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && strings.HasPrefix(fields[0], "perf-row-") {
			lines[fields[0]] = fields[1:]
		}
	}
	if want := []string{"20", "3ms", "7ms", "5ms", "9ms", "PASS"}; !slices.Equal(lines["perf-row-one"], want) {
		t.Errorf("the first row's line = %q, want %q", lines["perf-row-one"], want)
	}
	if want := []string{"0", "0s", "0s", "0s", "0s", "FAIL"}; !slices.Equal(lines["perf-row-two"], want) {
		t.Errorf("the second row's line = %q, want %q", lines["perf-row-two"], want)
	}
	if strings.Contains(out.String(), declinedNote) {
		t.Errorf("the summary of a phase that declined nothing says that it did:\n%s", out.String())
	}
}

// TestReportSaysThatAnEarlierAssertionWasDeclined pins the note past the
// decline's own calibration: the box recovered for the assertion after it, and
// the phase still measured less than it was asked to.
func TestReportSaysThatAnEarlierAssertionWasDeclined(t *testing.T) {
	// Arrange
	p := declinedPhase("a test installed this verdict")
	p.Record(Row{Name: "perf-row-one", Verdict: Declined})
	p.SetCalibration(Calibrate(LoopbackBaseline, CPUBaseline))
	p.Record(Row{Name: "perf-row-two", Verdict: Pass})
	var out bytes.Buffer

	// Act
	err := p.Report(&out)

	// Assert
	if err != nil || !strings.Contains(out.String(), declinedNote) {
		t.Fatalf("Report = (%q, %v), want it to say that an assertion was declined", out.String(), err)
	}
}

// refusingWriter is a stream that takes nothing.
type refusingWriter struct{ err error }

func (w refusingWriter) Write([]byte) (int, error) { return 0, w.err }

// TestReportAnswersAWriteThatFailed covers a summary nobody will read, which
// its caller must hear of.
func TestReportAnswersAWriteThatFailed(t *testing.T) {
	// Arrange
	p := &Phase{}
	p.Record(Row{Name: "perf-row-one", Verdict: Pass})
	refused := errors.New("the stream is closed")

	// Act
	err := p.Report(refusingWriter{err: refused})

	// Assert
	if !errors.Is(err, refused) {
		t.Fatalf("Report = %v, want the write's own failure", err)
	}
}
