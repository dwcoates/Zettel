// Package perfphase is what a perf phase says about itself (tests/e2e/PERF-SPEC.md
// section D2 and D4): whether the box may be measured at all, and one summary
// row per assertion. It takes no measurement and knows no world, so the merge
// gate runs its tests; the measurements, which only a named run takes, are the
// e2e package's under its perf tag.
package perfphase

import (
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Factor is how far above its recorded baseline either probe may run before
// the phase DECLINES.
//
// 1.5, NOT THE 2.5 AN EARLIER DRAFT CARRIED, and the reason is a measurement
// this guard's own bring-up produced: THE CPU PROBE IS BARELY SENSITIVE TO
// LOAD ON A 16-CORE HOST. Sampled 25 times at load average 3.9 it ran
// 42.0-43.0 ms, and inside a perf run at load average 10.6 it ran 42.0 ms —
// a single-threaded loop does not slow down while free cores remain, so on
// this box the probe only moves once the load average passes the core count.
// A 2.5x gate on a probe with that little travel is a gate that never closes.
const Factor = 1.5

// The calibration baselines, MEASURED ON THIS BOX and recorded in
// PERF-SPEC.md §D2. They are constants rather than a baseline file because
// they gate the baseline machinery itself: a guard that reads the artifact it
// exists to protect has nothing to fall back on when that artifact is absent.
const (
	// LoopbackBaseline is the p50 of one DaemonHealth round trip. MEASURED — see PERF-SPEC.md §I2 for the readings; set at a
	// round-up of the observed max, so the gate closes at 1.5x it.
	//
	// THIS IS THE PROBE THAT ACTUALLY DISCRIMINATES: unlike the CPU loop it
	// crosses a socket and schedules two processes, so it degrades as soon as
	// the box has more runnable work than it can dispatch promptly.
	LoopbackBaseline = 230 * time.Microsecond
	// CPUBaseline is the fixed CPU probe's duration, MEASURED: 42.0 ms as the minimum of 25 samples at load average 3.9, on the same
	// host. An earlier draft guessed 12 ms and DECLINED every run — the guess
	// was wrong by 3.5x, which is exactly why a threshold in this suite is a
	// measurement and never an estimate.
	CPUBaseline = 42 * time.Millisecond
)

// Calibration is the two probes' readings before one assertion, and whether
// they decline it.
type Calibration struct {
	Loopback time.Duration
	CPU      time.Duration
	Declined bool
	Reason   string
}

// Calibrate judges the two probes' readings.
func Calibrate(loopback, cpu time.Duration) Calibration {
	var reasons []string
	if ratio := float64(loopback) / float64(LoopbackBaseline); ratio > Factor {
		reasons = append(reasons, fmt.Sprintf("loopback %s is %.1fx its baseline %s (limit %.1fx)",
			loopback, ratio, LoopbackBaseline, Factor))
	}
	if ratio := float64(cpu) / float64(CPUBaseline); ratio > Factor {
		reasons = append(reasons, fmt.Sprintf("cpu %s is %.1fx its baseline %s (limit %.1fx)",
			cpu, ratio, CPUBaseline, Factor))
	}
	return Calibration{Loopback: loopback, CPU: cpu, Declined: len(reasons) > 0, Reason: strings.Join(reasons, "; ")}
}

// String names both probes, their baselines and the reason for a decline.
func (c Calibration) String() string {
	s := fmt.Sprintf("loopback p/call %s (baseline %s), cpu probe %s (baseline %s), factor %.1f, cores %d",
		c.Loopback, LoopbackBaseline, c.CPU, CPUBaseline, Factor, runtime.NumCPU())
	if c.Reason != "" {
		s += " — DECLINED: " + c.Reason
	}
	return s
}

// Verdict is how one assertion ended.
type Verdict string

// The verdicts. A DECLINED assertion is neither a pass nor a failure.
const (
	Pass     Verdict = "PASS"
	Fail     Verdict = "FAIL"
	Declined Verdict = "DECLINED"
)

// Assertion is one measured path and the budgets it is held to.
type Assertion struct {
	Name      string
	P50Budget time.Duration
	P95Budget time.Duration
}

// Row is one assertion's line of the phase's summary.
type Row struct {
	Name      string
	N         int
	P50       time.Duration
	P95       time.Duration
	P50Budget time.Duration
	P95Budget time.Duration
	Verdict   Verdict
}

// Phase is one run of the perf assertions. Its zero value is ready.
type Phase struct {
	mu sync.Mutex
	// current is the calibration of the assertion being taken.
	current Calibration
	// hadDecline is whether any assertion of the phase was declined.
	hadDecline bool
	rows       []Row
}

// SetCalibration makes C the calibration of the assertion taken next.
func (p *Phase) SetCalibration(c Calibration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.current = c
	p.hadDecline = p.hadDecline || c.Declined
}

// Calibration answers the calibration of the assertion being taken.
func (p *Phase) Calibration() Calibration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}

// Record adds one assertion's row to the summary.
func (p *Phase) Record(row Row) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows = append(p.rows, row)
}

// DeclineArea ends an area the calibration guard DECLINED, before the area
// spends anything on a measurement it may not assert.
//
// WHY AN AREA NEEDS THIS AND A LOCALLY MEASURED ASSERTION DOES NOT.
// `PerfRecorder.Assert` and `PerfShipped.Assert` both handle a decline at the
// END: they report the samples and assert nothing (§D2). That works when the
// samples are already in hand. It does not work for an area whose samples are
// produced by a CHILD PROCESS under its own wall-clock bound: on the box that
// declined, `src/webapp/test/webapp-layer/perf.layer.test.ts` drives 80 real chain
// traversals, and the run that produced this helper spent its whole
// `WebappLayerPerfTimeout` doing so and then FAILED on the bound — a red
// reported by a phase that had already decided it would assert nothing.
//
// A decline must skip loudly, never run into a wall bound, so the area ends
// HERE: no child is started, and therefore no child has to be waited out.
//
// It is loud in both of the two ways §D2 requires. Every assertion the area
// would have made is recorded as a DECLINED summary row, so the phase summary
// carries the same "measured nothing" line it would have carried had the child
// run; and the skip names the calibration numbers that tripped it.
//
// The caller passes the assertions the area owns, the same table its own
// subtests assert against, so a declined area cannot summarize other names than
// the ones it would have measured.
func (p *Phase) DeclineArea(t testing.TB, assertions ...Assertion) {
	t.Helper()
	for _, a := range assertions {
		p.Record(Row{Name: a.Name, Verdict: Declined})
	}
	t.Skipf("PERF DECLINED: the whole area is skipped before its child starts — %s", p.Calibration())
}

// Report writes the phase's final block, or nothing when no assertion ran.
func (p *Phase) Report(w io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.rows) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("\n=== PERF PHASE SUMMARY ===\n")
	b.WriteString("last calibration: " + p.current.String() + "\n")
	if p.hadDecline {
		b.WriteString("PERF DECLINED: at least one assertion below reported its samples and asserted nothing; " +
			"a DECLINED row is neither a pass nor a failure.\n")
	}
	fmt.Fprintf(&b, "%-44s %3s %10s %10s %10s %10s  %s\n",
		"assertion", "n", "p50", "p95", "p50 budget", "p95 budget", "verdict")
	for _, row := range p.rows {
		fmt.Fprintf(&b, "%-44s %3d %10s %10s %10s %10s  %s\n",
			row.Name, row.N, row.P50, row.P95, row.P50Budget, row.P95Budget, row.Verdict)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
