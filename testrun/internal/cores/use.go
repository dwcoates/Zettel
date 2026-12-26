package cores

import (
	"fmt"
	"time"
)

// HOW STEADILY THE TESTS USED THEIR CORES (owner ruling, 2026-12-25: "it should
// be a very consistent utilization"). The governor's journal states, once a
// second whether it is on or off, the cores every test on the host used and the
// cores they might have (the core budget, or its own target while it is on), so
// a run reads from it, once its units have ended, what a reader of its log
// could not otherwise tell without running anything.

// Span is one part of a run.
type Span struct{ From, To time.Time }

// Use is the tests' use of the host over a Span, every run's tests together.
type Use struct {
	Span
	// Known is how much of the Span the journal tells, which the rest is over:
	// a run with no governor of its own and none beside it knows nothing.
	Known time.Duration
	// Budget and Tests are the average cores in force and used.
	Budget, Tests float64
	// UnderHalf is the share of Known in which the tests used less than half
	// of what was in force, 0-1.
	UnderHalf float64
}

// standsFor is the longest one read of the journal stands for what came after
// it: past the reads its own average holds, a missing read is not known.
const standsFor = AverageTicks * Tick

// UseOf is the tests' use of the host over span, from journal in time order.
func UseOf(journal []JournalEntry, span Span) Use {
	u := Use{Span: span}
	var reads []JournalEntry
	for _, e := range journal {
		// A read that measured nothing yet, a tenure's first, states no load.
		if e.Kind == EntryDecided && e.Cause == CauseTick && e.HostCores > 0 && e.inForce() > 0 {
			reads = append(reads, e)
		}
	}
	var budget, tests, under float64
	for i, e := range reads {
		from, to := e.At, e.At.Add(standsFor)
		if i+1 < len(reads) && reads[i+1].At.Before(to) {
			to = reads[i+1].At
		}
		if from.Before(span.From) {
			from = span.From
		}
		if to.After(span.To) {
			to = span.To
		}
		if !to.After(from) {
			continue
		}
		u.Known += to.Sub(from)
		seconds := to.Sub(from).Seconds()
		budget += e.inForce() * seconds
		tests += e.TestsCores * seconds
		if e.TestsCores < e.inForce()/2 {
			under += seconds
		}
	}
	if known := u.Known.Seconds(); known > 0 {
		u.Budget, u.Tests, u.UnderHalf = budget/known, tests/known, under/known
	}
	return u
}

// inForce is the cores the tests might hold as e was read, 0 when e does not
// say: an earlier testrun's governor, turned off, knew no budget.
func (e JournalEntry) inForce() float64 {
	if e.Limits == OffLimits.Name() {
		return e.BudgetCores
	}
	return e.TargetCores
}

// Said is u for the log.
func (u Use) Said() string {
	took := u.To.Sub(u.From).Seconds()
	if u.Known <= 0 {
		return fmt.Sprintf("%.1fs, the tests' cores not known", took)
	}
	return fmt.Sprintf("%.1fs at %.1f of %.1f cores, %.0f%% of it under half", took, u.Tests, u.Budget, 100*u.UnderHalf)
}

// Uses reads the tests' use of the host over each of spans.
func (h Host) Uses(spans ...Span) ([]Use, error) {
	journal, err := ReadJournal(h.Pool.Dir)
	if err != nil {
		return nil, err
	}
	out := make([]Use, len(spans))
	for i, s := range spans {
		out[i] = UseOf(journal, s)
	}
	return out, nil
}
