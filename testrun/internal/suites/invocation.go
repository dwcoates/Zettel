package suites

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"zettel/testrun/internal/run"
	"zettel/testrun/roster"
)

// Invocation is how a unit runs, apart from any one run of it: its own
// command line and that of every unit it waits for (its module's build, the
// programs it starts), each spelled the same in every run, checkout and plan.
// It is what a unit's reuse key holds of the runner's choices
// (reuse.unitDesc), so a runner that starts a unit another way reruns it, and
// one that only plans, orders or bounds it otherwise does not.
//
// WHAT ONE RUN CHOSE IS LEFT OUT: its directories, by name; which of its items
// the planner put in a chunk, which comes from timing history and the seats
// open; the packages left for a module's build once others were reused; and a
// spec's width, bound and expected cost.
//
// WHAT THE PLAN FOUND TO RUN IS KEPT: every item of a split whose items are
// parts of the unit (a Go package's tests, a harness's groups). An item the
// plan misses is never run and nothing reports it, so a unit that passed
// without one runs again once the runner finds it.
type Invocation struct {
	// Specs are the command lines, sorted, each once, with which reports of
	// its own each unit is held to (run.Spec.Items, run.Spec.Tests), and a
	// split's with its items.
	Specs []string
	// Commands are the testrun subcommands they run, sorted, each once.
	Commands []string
}

// Invocations are a suite's, by atomic unit ID and split group, or, for a
// batched suite, by file (FileInvocation): a file is spelled as it runs by
// itself, so neither its batch nor its batch-mates show in how it runs. They are
// computed over the WHOLE suite's plan (Planned), so a run narrowed to some
// tests of a unit spells the unit as the merge gate does.
type Invocations map[string]Invocation

// join is i's invocations and o's. Each unit is of one pass, so an ID in both
// is a bug in what named them, never one to pick between.
func (i Invocations) join(o Invocations) Invocations {
	out := make(Invocations, len(i)+len(o))
	maps.Copy(out, i)
	for id, inv := range o {
		if _, held := out[id]; held {
			panic(fmt.Sprintf("suites: two passes of one suite both run unit %s", id))
		}
		out[id] = inv
	}
	return out
}

// FileInvocation is the ID a batched suite's Invocations hold file by.
func FileInvocation(file string) string { return "file:" + file }

// Merge is the invocations of several units as one, a unit named twice
// counting once.
func (i Invocations) Merge(ids []string) (Invocation, error) {
	if len(ids) == 0 {
		return Invocation{}, fmt.Errorf("suites: how no unit runs was asked for")
	}
	var specs, commands []string
	for _, id := range ids {
		one, ok := i[id]
		if !ok {
			return Invocation{}, fmt.Errorf("suites: the plan holds no unit %s, so how it runs is unknown", id)
		}
		specs, commands = append(specs, one.Specs...), append(commands, one.Commands...)
	}
	return Invocation{Specs: sortedOnce(specs), Commands: sortedOnce(commands)}, nil
}

// All is every unit of the suite, sorted.
func (i Invocations) All() []string {
	ids := make([]string, 0, len(i))
	for id := range i {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// OfPackage is the units of package rel of suite under a pass (tags): its
// tests, its vet, its prebuild or its compiled check, whichever it has.
func (i Invocations) OfPackage(suite, rel, tags string) []string {
	group := packageGroup(suite, rel, tags)
	var ids []string
	for _, id := range i.All() {
		if id == group || strings.HasPrefix(id, group+":") {
			ids = append(ids, id)
		}
	}
	return ids
}

func sortedOnce(in []string) []string {
	out := slices.Clone(in)
	sort.Strings(out)
	return slices.Compact(out)
}

// The names an invocation spells a run's own paths and choices by.
const (
	selfName = "<testrun>"
	workName = "<work>"
	repoName = "<repo>"
	unitName = "<unit>"
	itemName = "<item>"
)

// preparedSuffix names the chunk from the shared start, beside the plain
// chunk's ID.
const preparedSuffix = ":prepared"

// subcommandPattern finds the testrun subcommand after the runner's own path,
// which a shell line quotes.
var subcommandPattern = regexp.MustCompile(regexp.QuoteMeta(selfName) + `"? ([a-z][a-z-]*)`)

// Planned is u, all the units of s, with each unit's Invocation.
func Planned(l Layout, s roster.Suite, u Units) (Units, error) {
	specs, deps, err := invocable(l, s, u)
	if err != nil {
		return Units{}, err
	}
	spelled := map[string]Invocation{}
	for id, sp := range specs {
		if spelled[id], err = invocationOf(l, sp); err != nil {
			return Units{}, err
		}
	}
	// A batch's items are files, each a unit of its own (reuse.decideBatch).
	if !s.Batched() {
		for _, sp := range u.Splits {
			one := spelled[sp.Group]
			one.Specs = []string{fmt.Sprintf("%s items=%q", one.Specs[0], sortedOnce(sp.Items))}
			spelled[sp.Group] = one
		}
	}
	// A unit that waits for a batch (a coverage report) waits for its files.
	filesOf := map[string][]string{}
	if s.Batched() {
		for _, sp := range u.Splits {
			for _, one := range splitInvocables(s, sp) {
				filesOf[sp.Group] = append(filesOf[sp.Group], one.id)
			}
		}
	}
	u.Invocations = Invocations{}
	owned := func(id string) error {
		reached := map[string]bool{}
		queue := []string{id}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			if files, ok := filesOf[next]; ok {
				queue = append(queue, files...)
				continue
			}
			if reached[next] {
				continue
			}
			reached[next] = true
			if _, ok := specs[next]; !ok {
				return fmt.Errorf("suites: %s waits for %s, which the plan does not hold", id, next)
			}
			queue = append(queue, deps[next]...)
		}
		one, err := Invocations(spelled).Merge(sortedNames(reached))
		if err != nil {
			return err
		}
		u.Invocations[id] = one
		return nil
	}
	for _, a := range u.Atomic {
		if err := owned(a.ID); err != nil {
			return Units{}, err
		}
	}
	for _, sp := range u.Splits {
		for _, one := range splitInvocables(s, sp) {
			if err := owned(one.id); err != nil {
				return Units{}, err
			}
		}
	}
	return u, nil
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// splitInvocable is one thing a split's invocations spell: the split whole,
// or one file of a batch.
type splitInvocable struct {
	id    string
	items []string
	deps  []string
}

// splitInvocables is what sp's invocations spell. A BATCH'S FILE IS SPELLED BY
// ITS OWN NAME, never a stand-in's: how a file starts may turn on the file
// (ERT's fake daemon), and its name is in its key anyway.
func splitInvocables(s roster.Suite, sp Split) []splitInvocable {
	if !s.Batched() {
		return []splitInvocable{{id: sp.Group, items: []string{itemName}, deps: sp.Deps}}
	}
	out := make([]splitInvocable, 0, len(sp.Items))
	for _, f := range sp.Items {
		out = append(out, splitInvocable{id: FileInvocation(f), items: []string{f}, deps: sp.depsOf(f)})
	}
	return out
}

// invocable is every unit of u and every program it starts, by ID, as the
// spec an invocation spells, and what each waits for.
func invocable(l Layout, s roster.Suite, u Units) (map[string]run.Spec, map[string][]string, error) {
	specs, deps := map[string]run.Spec{}, map[string][]string{}
	place := func(id string, sp run.Spec, after []string) {
		specs[id], deps[id] = sp, after
	}
	for _, a := range u.Atomic {
		place(a.ID, a, a.Deps)
	}
	// A module's build and vet name the packages this run left them.
	for _, b := range u.GoBuilds {
		if a, ok := specs[b.ID]; ok {
			place(b.ID, b.Spec(nil), a.Deps)
		}
	}
	for _, v := range u.GoVets {
		if a, ok := specs[v.ID]; ok {
			place(v.ID, v.Spec(nil), a.Deps)
		}
	}
	for _, sp := range u.Splits {
		for _, one := range splitInvocables(s, sp) {
			after := one.deps
			if sp.Prepared != nil {
				// THE SHARED START IS SPELLED BESIDE THE PLAIN ONE: a run takes
				// one or the other by how many splits it has left (UsePrepared),
				// and a pass from either stands for both.
				start, chunk := sp.Prepared.Unit, one.id+preparedSuffix
				place(start.ID, start, start.Deps)
				place(chunk, sp.Prepared.Chunk(unitName, one.items), []string{start.ID})
				after = append(slices.Clone(after), chunk)
			}
			place(one.id, sp.Chunk(unitName, one.items), after)
		}
	}
	programs, err := ProgramUnits(l, u.Programs, func(roster.Program) string { return "" })
	if err != nil {
		return nil, nil, err
	}
	for _, p := range programs {
		place(p.ID, p, p.Deps)
	}
	return specs, deps, nil
}

// invocationOf spells one spec. Its Widths are left out: a wider build or vet
// makes the same binaries and verdicts, so no unit's key may tell them apart.
func invocationOf(l Layout, sp run.Spec) (Invocation, error) {
	names := []struct{ path, name string }{{l.Self, selfName}, {l.Work, workName}, {l.Repo, repoName}}
	// The longest path first: one may lie inside another.
	sort.SliceStable(names, func(i, j int) bool { return len(names[i].path) > len(names[j].path) })
	spell := func(s string) string {
		for _, n := range names {
			if n.path != "" {
				s = strings.ReplaceAll(s, n.path, n.name)
			}
		}
		return s
	}
	argv := make([]string, len(sp.Argv))
	for i, a := range sp.Argv {
		argv[i] = spell(a)
	}
	env := make([]string, len(sp.Env))
	for i, kv := range sp.Env {
		env[i] = spell(kv)
		if strings.Contains(env[i], selfName) {
			return Invocation{}, fmt.Errorf("suites: unit %s is told the testrun binary in its environment (%s), so which subcommand it runs cannot be read", sp.ID, env[i])
		}
	}
	line := strings.Join(argv, " ")
	var commands []string
	for _, m := range subcommandPattern.FindAllStringSubmatch(line, -1) {
		commands = append(commands, m[1])
	}
	if runs := strings.Count(line, selfName); runs != len(commands) {
		return Invocation{}, fmt.Errorf("suites: unit %s runs the testrun binary with no subcommand that can be read in %q", sp.ID, line)
	}
	reads := []string{}
	if sp.Items != nil {
		reads = append(reads, "items")
	}
	if sp.Tests != nil {
		reads = append(reads, "tests")
	}
	return Invocation{
		// THE ENVIRONMENT KEEPS ITS ORDER: of two bindings of one name the
		// later wins.
		Specs:    []string{fmt.Sprintf("argv=%q dir=%q env=%q reads=%q", argv, spell(sp.Dir), env, reads)},
		Commands: sortedOnce(commands),
	}, nil
}
