// Package validate holds `testrun redundancy vitest`'s verdicts to vitest's
// own: it measures a few test files, then runs them whole under each fault in
// processes nothing ran in before (oracle.mjs), and says where the two differ.
// Every process a fault runs in is fenced, as the measurement's are.
//
//	tools/test/background.sh go run . redundancy validate \
//	  -package ../src/webapp -mutate src/sidebar/tones.ts -tests test/sidebar/tones.test.ts -out DIR
package validate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/fence"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/redundancy/vitestmeasure"
	"zettel/testrun/internal/run"
)

// bound is how long one test may take in the oracle, and life how long the
// whole of one of its processes. Neither is measured yet.
const (
	bound = 5 * time.Second
	life  = 5 * time.Minute
)

// Command is `testrun redundancy validate`, which takes the flags of
// `testrun redundancy vitest`. Its processes hold their core seats as that
// one's do.
func Command(ctx context.Context, log *run.Log, argv []string, exec proc.Exec, seats *proc.Seats) int {
	if code := redundancy.RefusedAtNormalPriority(log); code != 0 {
		return code
	}
	if err := validate(ctx, log, argv, exec, seats); err != nil {
		log.Errorf("validate: %v", err)
		return 1
	}
	return 0
}

// said is what the oracle says of one fault.
type said struct {
	Count int `json:"count"`
	Tests []struct {
		Name  string `json:"name"`
		State string `json:"state"`
		Error string `json:"error"`
	} `json:"tests"`
	Errors []struct {
		File string `json:"file"`
		// Tests are the tests of the suite it broke, none where it broke the file.
		Tests   []string `json:"tests"`
		Message string   `json:"message"`
	} `json:"errors"`
}

// state is how each test ended, "failed" where any of a name's did.
func (s said) state() map[string]string {
	ended := map[string]string{}
	for _, t := range s.Tests {
		if ended[t.Name] == "" || t.State == "failed" {
			ended[t.Name] = t.State
		}
	}
	return ended
}

// late says a failure is of a test or a hook that ran out of time, by vitest's
// own bound or by a loop's (js/runtime.mjs, Hang).
func late(message string) bool {
	return strings.Contains(message, "timed out in") || strings.Contains(message, "a loop outlived its test's bound")
}

// timedOut says every failure there is, one at least, ran out of time, as load
// alone makes one.
func (s said) timedOut() bool {
	some := false
	for _, t := range s.Tests {
		if t.State != "failed" {
			continue
		}
		if !late(t.Error) {
			return false
		}
		some = true
	}
	for _, e := range s.Errors {
		if !late(e.Message) {
			return false
		}
		some = true
	}
	return some
}

// fails are the tests of all that fail. A file that fails outside its tests
// fails each of them, and a suite each of its own. Such a failure may be the
// doing of any test that ran beside them.
func (s said) fails(all []string) []string {
	failed, _ := s.sort(all)
	return failed
}

// gone are the tests of all that did not run, though nothing broke their file:
// a fault in what a test's name is made from renames it, and nobody notices.
func (s said) gone(all []string) []string {
	_, gone := s.sort(all)
	return gone
}

func (s said) sort(all []string) (failed, gone []string) {
	ended := s.state()
	for _, name := range all {
		file, _, _ := strings.Cut(name, " > ")
		broken := false
		for _, e := range s.Errors {
			broken = broken || slices.Contains(e.Tests, name) || len(e.Tests) == 0 && (e.File == "" || e.File == file)
		}
		switch state := ended[name]; {
		case broken || state == "failed":
			failed = append(failed, name)
		case state != "passed" && state != "skipped":
			gone = append(gone, name)
		}
	}
	return failed, gone
}

// part is what the oracle's process of one config says, which ran files.
type part struct {
	said
	files []string
}

// together is what the processes say as one. An error no file is named for is
// each file's that ran in the same process, and no other's.
func together(parts []part) said {
	var all said
	for _, p := range parts {
		all.Tests = append(all.Tests, p.Tests...)
		for _, e := range p.Errors {
			files := []string{e.File}
			if e.File == "" {
				files = p.files
			}
			for _, f := range files {
				e.File = f
				all.Errors = append(all.Errors, e)
			}
		}
	}
	return all
}

// errEndless is a fault that hung where no loop's bound could end it.
var errEndless = fmt.Errorf("the oracle did not end within %s", life)

func validate(ctx context.Context, log *run.Log, argv []string, exec proc.Exec, seats *proc.Seats) (err error) {
	a, err := vitestmeasure.ParseArgs(argv, os.Stderr)
	if err != nil {
		return err
	}
	if len(a.Only) == 0 {
		return errors.New("-tests is required: the oracle runs each file whole under every fault")
	}
	files, configs, err := vitestmeasure.TestFiles(a.Config)
	if err != nil {
		return err
	}
	scratch, remove, err := redundancy.Scratch(log, a.KeepScratch)
	if err != nil {
		return err
	}
	defer remove()
	a.Scratch, a.Seats = scratch, seats
	workers := vitestmeasure.WorkersDir(scratch)
	if err := os.MkdirAll(workers, 0o755); err != nil {
		return err
	}
	f, err := fence.New(ctx, log)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	fenced := vitestmeasure.Short(f, exec, workers)

	start := time.Now()
	x, err := vitestmeasure.Measure(ctx, a.Config, exec, fenced, f.Refresh, log)
	if err != nil {
		return err
	}
	log.Infof("validate: measured in %s and %s CPU: %s", time.Since(start).Round(time.Second), x.CPU.Round(time.Second), x.Summary())

	var sources []string
	for _, r := range x.Faults {
		if at := filepath.Join(a.Package, r.File); !slices.Contains(sources, at) {
			sources = append(sources, at)
		}
	}
	slices.Sort(sources)
	host := &proc.Counter{Exec: exec, Name: "validate", Procs: 1}
	quiet := &proc.Watch{Gate: proc.Gate{Run: host.Run, Log: log, MaxLoad: a.MaxLoad, QuietWait: a.QuietWait, Clock: a.Clock}}
	oracle := &proc.Counter{Exec: fenced, Name: "validate", Procs: a.Procs, Seats: seats}
	of := func(config string, tests, only []string, id int) (said, error) {
		// A loaded host would have tests run out of time, which reads as a catch.
		if err := quiet.Await(ctx, "the oracle is asked"); err != nil {
			return said{}, err
		}
		base := filepath.Join(workers, fmt.Sprintf("oracle-%d", id))
		plan, err := json.Marshal(map[string]any{"package": a.Package, "config": config, "sources": sources, "tests": tests, "only": only, "fault": id, "bound": bound.Milliseconds(), "out": base + ".out"})
		if err != nil {
			return said{}, err
		}
		if err := os.WriteFile(base+".json", plan, 0o644); err != nil {
			return said{}, err
		}
		script := filepath.Join(a.Root, "tools", "test", "runner", "internal", "redundancy", "vitestmeasure", "validate", "oracle.mjs")
		res, err := oracle.Run(ctx, proc.Cmd{Dir: a.Package, Path: "node", Args: []string{script, base + ".json"}, Env: []string{redundancy.EnvBackground + "=" + os.Getenv(redundancy.EnvBackground)}, Timeout: life})
		if err != nil {
			return said{}, err
		}
		if res.TimedOut {
			return said{}, errEndless
		}
		b, err := os.ReadFile(base + ".out")
		// Another config's answer goes by the same name.
		err = errors.Join(err, os.Remove(base+".out"))
		if err != nil {
			return said{}, fmt.Errorf("the oracle of fault %d answered nothing (%w, exit %d): %s", id, err, res.Exit, res.Text())
		}
		var s said
		if err := json.Unmarshal(b, &s); err != nil {
			return said{}, fmt.Errorf("read the oracle of fault %d: %w", id, err)
		}
		// Unread sources would number the faults otherwise.
		if s.Count != len(x.Faults) {
			return said{}, fmt.Errorf("the oracle laid out %d faults, the measurement %d", s.Count, len(x.Faults))
		}
		return s, nil
	}
	ask := func(id int, only []string) (said, error) {
		var parts []part
		for _, config := range a.Configs {
			tests := slices.DeleteFunc(slices.Clone(files), func(f string) bool {
				return configs[f] != config || only != nil && !slices.ContainsFunc(only, func(t string) bool { return strings.HasPrefix(t, f+" > ") })
			})
			if len(tests) == 0 {
				continue
			}
			s, err := of(config, tests, only, id)
			if err != nil {
				return said{}, err
			}
			parts = append(parts, part{s, tests})
		}
		return together(parts), nil
	}

	differ, err := compare(log, x.Tests, x.Faults, ask)
	if err != nil {
		return err
	}
	log.Infof("validate: %d faults, %d differences, the oracle cost %s CPU", len(x.Faults), differ, oracle.Used().Round(time.Second))
	if differ > 0 {
		return fmt.Errorf("%d differences", differ)
	}
	return nil
}

// compare says each way the measurement of TESTS under FAULTS differs from what
// the oracle answers, and returns how many there are. The oracle is asked for
// one fault at a time, 0 for none, with every test there is or only those named.
func compare(log *run.Log, tests []measure.TestResult, faults []measure.FaultResult, ask func(fault int, only []string) (said, error)) (int, error) {
	var names, kept []string
	for _, t := range tests {
		names = append(names, t.Name)
		if t.Keep {
			kept = append(kept, t.Name)
		}
	}
	for _, clean := range []struct{ all, only []string }{{names, nil}, {kept, kept}} {
		if len(clean.all) == 0 {
			continue
		}
		s, err := ask(0, clean.only)
		if err != nil {
			return 0, err
		}
		if broken := s.fails(clean.all); len(broken) > 0 {
			return 0, fmt.Errorf("with no fault active the oracle fails %q (%v)", broken, s.Errors)
		}
		if gone := s.gone(clean.all); len(gone) > 0 {
			return 0, fmt.Errorf("with no fault active the oracle does not run %q", gone)
		}
		for _, t := range s.Tests {
			if !slices.Contains(names, t.Name) {
				return 0, fmt.Errorf("the oracle ran %q, which the measurement never saw", t.Name)
			}
		}
	}
	differ := 0
	for _, r := range faults {
		ways, err := differences(r, names, kept, func(only []string) (said, error) { return ask(r.ID, only) })
		if errors.Is(err, errEndless) {
			// Which tests it would fail is not known, so neither is what is lost.
			ways, err = append(ways, fmt.Sprintf("not compared: %v", err)), nil
		}
		for _, way := range ways {
			differ++
			log.Infof("validate: DIFFERS at %s (%s): %s", r.Key(), r.Status, way)
		}
		if err != nil {
			return differ, err
		}
	}
	return differ, nil
}

// differences are the ways r differs from what ask, the oracle of its fault,
// answers.
func differences(r measure.FaultResult, names, kept []string, ask func(only []string) (said, error)) (out []string, err error) {
	s, err := ask(nil)
	if err != nil {
		return nil, err
	}
	fails, state := s.fails(names), s.state()
	if caught := r.Status == measure.Killed || r.Status == measure.Hung; caught != (len(fails) > 0) {
		out = append(out, fmt.Sprintf("the oracle fails %q", fails))
	}
	// A test that failed itself catches the fault. One whose file or suite broke
	// may only have run beside the one that broke it, so it is asked by itself.
	alone := map[string]bool{}
	catches := func(name string) (bool, error) {
		if state[name] == "failed" || !slices.Contains(fails, name) {
			return state[name] == "failed", nil
		}
		if known, ok := alone[name]; ok {
			return known, nil
		}
		one, err := ask([]string{name})
		if err != nil {
			return false, err
		}
		alone[name] = len(one.fails([]string{name})) > 0
		return alone[name], nil
	}
	blamed := slices.Concat(r.Killers, r.Hung)
	if r.Proof != nil && len(r.Proof.Together) > 0 {
		blamed = nil // only suspects, since none of them catches it alone
	}
	for _, i := range blamed {
		ok, err := catches(names[i])
		if err != nil {
			return out, err
		}
		if !ok {
			out = append(out, names[i]+" caught it, and passes in the oracle")
		}
	}
	switch {
	case r.Proof == nil:
	case len(r.Proof.Together) > 0:
		// None of them catches it alone, so they are asked as they proved it.
		var by []string
		for _, i := range r.Proof.Together {
			by = append(by, names[i])
		}
		some, err := ask(by)
		if err != nil {
			return out, err
		}
		if len(some.fails(by)) == 0 {
			out = append(out, fmt.Sprintf("it is proven by %q together, which pass in the oracle", by))
		}
	default:
		ok, err := catches(names[r.Proof.Test])
		if err != nil {
			return out, err
		}
		if !ok {
			out = append(out, "it is proven by "+names[r.Proof.Test]+", which passes in the oracle")
		}
	}
	if len(fails) == 0 || len(kept) == 0 {
		if len(fails) > 0 {
			out = append(out, fmt.Sprintf("LOST: no test is kept, and these catch it: %q", fails))
		}
		return out, nil
	}
	// What the measurement is for: the kept tests, with the others gone, still
	// catch it.
	left, err := ask(kept)
	switch {
	case err != nil:
		return out, err
	case len(left.fails(kept)) == 0 && len(left.gone(kept)) > 0:
		out = append(out, fmt.Sprintf("not compared: no kept test catches it, but under it these do not go by their names: %q", left.gone(kept)))
	case len(left.fails(kept)) == 0:
		out = append(out, fmt.Sprintf("LOST: only removed tests catch it: %q", fails))
	case left.timedOut() && r.Status != measure.Hung:
		out = append(out, "the kept tests catch it only by running out of time")
	}
	return out, nil
}
