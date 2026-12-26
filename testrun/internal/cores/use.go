package cores

import (
	"fmt"
	"slices"
	"time"
)

// HOW STEADILY THE TESTS USED THEIR CORES (owner ruling, 2026-12-25: "it should
// be a very consistent utilization"). The governor's journal states, once a
// second whether it is on or off, the cores every test on the host used, those
// no read saw included (JournalEntry.UsedCores), and the cores they might have
// (the core budget, or its own target while it is on), so a run reads from it,
// once its units have ended, what a reader of its log could not otherwise tell
// without running anything.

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

// UseOf is the tests' use of the host over span, from journal in time order. A
// read that states the tests' cores and no budget, as an earlier testrun's
// governor writes while it is off, is held to budget; 0 drops it.
func UseOf(journal []JournalEntry, span Span, budget float64) Use {
	u := Use{Span: span}
	var reads []JournalEntry
	for _, e := range journal {
		// A read that measured nothing yet, a tenure's first, states no load.
		if e.Kind == EntryDecided && e.Cause == CauseTick && e.HostCores > 0 && e.inForce(budget) > 0 {
			reads = append(reads, e)
		}
	}
	var held, tests, under float64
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
		held += e.inForce(budget) * seconds
		tests += e.UsedCores() * seconds
		if e.UsedCores() < e.inForce(budget)/2 {
			under += seconds
		}
	}
	if known := u.Known.Seconds(); known > 0 {
		u.Budget, u.Tests, u.UnderHalf = held/known, tests/known, under/known
	}
	return u
}

// inForce is the cores the tests might hold as e was read: its governor's own
// target, or with the governor off the budget it states, else budget.
func (e JournalEntry) inForce(budget float64) float64 {
	switch {
	case e.withoutBudget():
		return budget
	case e.Limits == OffLimits.Name():
		return e.BudgetCores
	}
	return e.TargetCores
}

// withoutBudget is whether e was read with the governor off and states no
// budget.
func (e JournalEntry) withoutBudget() bool {
	return e.Limits == OffLimits.Name() && e.BudgetCores <= 0
}

// Said is u for the log.
func (u Use) Said() string {
	took := u.To.Sub(u.From).Seconds()
	if u.Known <= 0 {
		return fmt.Sprintf("%.1fs, the tests' cores not known", took)
	}
	return fmt.Sprintf("%.1fs at %.1f of %.1f cores, %.0f%% of it under half", took, u.Tests, u.Budget, 100*u.UnderHalf)
}

// Uses reads the tests' use of the host over each of spans. A run of an earlier
// testrun may keep the journal, and its reads state no budget, so those are held
// to the one in force now; the governor turned on meanwhile leaves none.
func (h Host) Uses(spans ...Span) ([]Use, error) {
	journal, err := ReadJournal(h.Pool.Dir)
	if err != nil {
		return nil, err
	}
	var now InForce
	if slices.ContainsFunc(journal, JournalEntry.withoutBudget) {
		if now, err = h.InForce(); err != nil {
			return nil, fmt.Errorf("the budget of a journal entry that states none: %w", err)
		}
	}
	out := make([]Use, len(spans))
	for i, s := range spans {
		out[i] = UseOf(journal, s, now.Budget)
	}
	return out, nil
}
