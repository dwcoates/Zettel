package measure

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"zettel/testrun/internal/redundancy"
)

// Adapter lays one package's tests out, traces them, and runs them under
// faults.
type Adapter interface {
	Runner
	// Lay builds what the package's tests run in and names them, each once.
	// A test it pins is kept whatever it catches.
	Lay(ctx context.Context) ([]*Candidate, error)
	// Trace runs the named test in a process of its own with no fault active,
	// or with "" a process running no test.
	Trace(ctx context.Context, test string) (Traced, error)
}

// Together is an Adapter that saw tests run together too: it adds to each what
// only such a run changes, once every test is traced alone.
type Together interface {
	Together(tests []*Candidate)
}

// Traced is what one run with no fault active showed.
type Traced struct {
	Reached, Changed redundancy.IndexSet
	// Started are those that had changed something before the test began, nil
	// where the process running no test tells.
	Started redundancy.IndexSet
	Cost    time.Duration
	// Unmeasured says why it showed nothing, "" where it did.
	Unmeasured string
}

// search is how this package reaches its verdicts, whatever the language. RAISE
// IT WHEN THAT CHANGES, so that no adapter takes up what was reached another way.
// Asking for further processes needs no raise: a journal holds how processes
// ended, whatever they were asked for, and a matrix that proposes less is as sound.
const search = 2

// inputs names all p's measurement depends on, "" where that cannot be listed.
func (p *Pack) inputs() string {
	if p.Inputs == "" {
		return ""
	}
	return fmt.Sprintf("search %d %s", search, p.Inputs)
}

// Measure measures the package p names with a, writing what it finds beneath
// m.Out and keeping a journal on the way, so one cut short goes on where it
// stopped. A measurement of the same inputs already there is read instead.
//
// p comes with what names it (Name, Tags, Programs, Inputs, Checks). The
// rules for which tests nothing may be said of are here, once for every
// language, since a test one of them misses would be called redundant.
func (m *Measurer) Measure(ctx context.Context, p *Pack, a Adapter) (_ *Matrix, err error) {
	// With no worker or no trace nothing would be learned, and every test look
	// redundant.
	if m.Jobs < 1 || m.Runs < 1 {
		return nil, fmt.Errorf("measure: %s: jobs and runs must be at least 1, got %d and %d", p.Name, m.Jobs, m.Runs)
	}
	start, cpu := time.Now(), m.Used()
	p.Runner = a
	if x, err := ReadMatrix(m.Out, p, p.inputs()); x != nil || err != nil {
		if err == nil {
			m.Log.Infof("redundancy: %s: measured already, in %s", p.Name, m.Out)
			m.note(x)
		}
		return x, err
	}
	if p.Tests, err = a.Lay(ctx); err != nil {
		return nil, err
	}
	if err := m.pin(p); err != nil {
		return nil, err
	}
	m.Log.Infof("redundancy: %s: %d tests, built in %s", p.Name, len(p.Tests), time.Since(start).Round(time.Millisecond))
	if p.Journal, err = OpenJournal(OutDir(m.Out, p.Name, p.Tags, p.Programs), JournalHead(p.inputs(), m.Procs)); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, p.Journal.Close()) }()
	if p.Journal.Resumed {
		m.Log.Infof("redundancy: %s: going on where a measurement stopped, %d processes in", p.Name, p.Journal.Held())
	}
	if err := m.traceOnce(ctx, p, a); err != nil {
		return nil, err
	}
	x := NewMatrix(p, m.Faults, func(f redundancy.Fault) bool {
		by := m.Caught[f.ID]
		return m.Shipped[f.Pkg] && (by == "" || by == p.Name)
	})
	x.Inputs = p.inputs()
	if p.Programs {
		x.AddResidue(p, m.Faults, m.Caught)
	} else {
		if err := m.Kills(ctx, p, x); err != nil {
			return nil, err
		}
		if err := m.Choose(ctx, p, x); err != nil {
			return nil, err
		}
		m.note(x)
	}
	x.Wall, x.CPU = time.Since(start), m.Used()-cpu+p.Journal.CPU
	x.Resumed = p.Journal.Resumed
	if err := x.Write(m.Out); err != nil {
		return x, err
	}
	return x, p.Journal.Finish()
}

// pin keeps every test of a package that holds no fault, and refuses two
// tests of one name: a process's ending tells tests apart by their names.
func (m *Measurer) pin(p *Pack) error {
	seen := map[string]bool{}
	holds := p.Programs || slices.ContainsFunc(m.Faults, func(f redundancy.Fault) bool { return f.Pkg == p.Name })
	for _, c := range p.Tests {
		if seen[c.Name] {
			return fmt.Errorf("measure: %s holds two tests named %q", p.Name, c.Name)
		}
		seen[c.Name] = true
		if !holds && c.Pinned == "" {
			c.Pinned = "its package holds no fault, so nothing says what it catches"
		}
	}
	return nil
}

// note records what a measured package's kept tests were proved to catch. Its
// passes under other tags are asked again: each keeps tests of its own. A fault
// only several catch together is asked of the packages after it, one of whose
// tests may catch it alone.
func (m *Measurer) note(x *Matrix) {
	if m.Caught == nil {
		m.Caught = map[int]string{}
	}
	for _, f := range x.Faults {
		if f.Proof != nil && f.Proof.Test != several && !f.Proof.Weak && m.Caught[f.ID] == "" {
			m.Caught[f.ID] = x.Package
		}
	}
}

// traceOnce traces p's tests unless a measurement this one goes on from did:
// what each costs decides which processes are asked for.
func (m *Measurer) traceOnce(ctx context.Context, p *Pack, a Adapter) error {
	if done, err := p.Journal.AnswerTraces(p); done || err != nil {
		return err
	}
	if err := m.trace(ctx, p, a); err != nil {
		return err
	}
	if t, ok := a.(Together); ok {
		t.Together(p.Tests)
	}
	return p.Journal.RecordTraces(p)
}

// trace runs each test alone, Runs times, with no fault active. A test it
// learns nothing of is kept, and no fault is asked of it: one that fails with
// no fault active would seem to catch every one.
func (m *Measurer) trace(ctx context.Context, p *Pack, a Adapter) error {
	n := len(m.Faults)
	started, err := a.Trace(ctx, "")
	if err != nil {
		return err
	}
	if started.Unmeasured != "" {
		return fmt.Errorf("measure: %s: a process running no test: %s", p.Name, started.Unmeasured)
	}
	p.Started = Candidate{Reached: redundancy.NewIndexSet(n), Changed: redundancy.NewIndexSet(n)}
	p.Started.Reached.Union(started.Reached)
	p.Started.Changed.Union(started.Changed)
	return m.Each(ctx, len(p.Tests), p.Name+": tracing tests", func(ctx context.Context, i int) error {
		c := p.Tests[i]
		reached, changed := redundancy.NewIndexSet(n), redundancy.NewIndexSet(n)
		started := redundancy.NewIndexSet(n)
		started.Union(p.Started.Changed)
		var costs []time.Duration
		for range m.Runs {
			t, err := a.Trace(ctx, c.Name)
			if err != nil {
				return err
			}
			if t.Unmeasured != "" {
				c.Pinned = t.Unmeasured
				return nil
			}
			if t.Started != nil {
				started.Union(t.Started)
			}
			costs = append(costs, t.Cost)
			reached.Union(t.Reached)
			changed.Union(t.Changed)
		}
		c.Reached, c.Changed, c.Cost = reached, changed, redundancy.Median(costs)
		if c.Pinned == "" && c.Changed.Within(started) {
			c.Pinned = "no fault changes anything in its run but what starts every process, so nothing says what it catches"
		}
		return nil
	})
}
