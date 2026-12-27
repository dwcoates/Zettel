package reuse

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/internal/verdict"
	"zettel/testrun/reusewhy"
	"zettel/testrun/roster"
)

// REUSE IS PER UNIT. A suite is cut into the units the runner records one
// pass for (roster.Reuse): a Go package, a vitest or ERT test file, an
// source to check, a suite-wide check, or a whole script suite. Each unit has its own input set
// (Derive), its own key, its own profile and its own records, so a run skips
// every unit whose inputs an earlier run passed it on, a suite whose every
// unit is reused never starts, and a unit that passed is recorded even when
// its suite as a whole failed.

// Unit is one reusable unit of a suite, before its decision.
type Unit struct {
	// Suite is the suite's name; Name the unit's within it ("" for a whole
	// suite).
	Suite, Name string
	// Specs are the split groups and atomic unit IDs whose verdicts are the
	// unit's: every one passed is the unit passed.
	Specs []string
	// Set is what the unit reads; nil for a unit that is never reused.
	Set *confine.InputSet
	// Desc is what of the unit's key no file holds: its name and how it runs
	// (unitDesc). "" for a batch, whose every member has its own.
	Desc string
	// Never is why the unit is never reused, "" for a keyed one.
	Never string
	// Members are the files a batched unit runs (a vitest or ERT batch,
	// suites.BatchFiles), each of which the roster may name for what it
	// reads; nil for every other unit.
	Members []string
	// MemberSets and MemberDescs are each member's own inputs and
	// description: a keyed batch's reuse is PER FILE (decideBatch), so a member is
	// keyed, reused and recorded on what it reads, whichever batch runs it.
	// Nil for every other unit, and for a batch that is never reused.
	MemberSets  map[string]*confine.InputSet
	MemberDescs map[string]string
}

// MemberRecordName is a batch member's record name in the store: the
// suite, "@file%", and the file with each "/" spelled "%", apart from every
// batch's and every other unit's.
func MemberRecordName(suite, file string) string {
	return UnitRecordName(suite, "file/"+file)
}

// RecordName is the unit's name in the store.
func (u Unit) RecordName() string { return UnitRecordName(u.Suite, u.Name) }

// Label names the unit in a log line: "unit <name>", or the suite for a
// whole-suite unit.
func (u Unit) Label() string {
	if u.Name == "" {
		return "the whole suite"
	}
	return "unit " + u.Name
}

// UnitRecordName is unit's record name in suite: the suite's own name for a
// whole-suite unit, else the suite, "@", and the unit with each "/" spelled
// "%", so every unit's records sit in one flat directory of their own.
func UnitRecordName(suite, unit string) string {
	if unit == "" {
		return suite
	}
	return suite + "@" + strings.ReplaceAll(unit, "/", "%")
}

// SuiteUnits is one suite cut into units.
type SuiteUnits struct {
	Suite roster.Suite
	Units []Unit
	// Infra are the atomic units that serve the units rather than test
	// anything (a module build, the ERT fake daemon's build, an integration
	// bundle): each runs only while a unit that depends on it runs, under
	// the envelope, and is never recorded.
	Infra []string
	// Envelope is what the suite as a whole reads: the infra units' profile,
	// and the placement check's set.
	// Nil for a narrowed run's Go module and Emacs suite (Derive).
	Envelope *confine.InputSet
	// Start is what every unit reads, nil where the suite has no shared start:
	// the profile of a start its units share (suites.Prepared). Whatever it
	// reads, every unit started from it has read, so it may read only what
	// each of their keys covers.
	Start *confine.InputSet
}

// WhyKind is why a unit runs rather than being reused.
type WhyKind int

const (
	// WhyNeverRecorded: no run has recorded an outcome of the unit.
	WhyNeverRecorded WhyKind = iota
	// WhyFailedBefore: its last outcome was a failure.
	WhyFailedBefore
	// WhyInputsChanged: its inputs differ from every green record's.
	WhyInputsChanged
	// WhyNoReuse: the run reuses nothing (--no-reuse, --record, coverage).
	WhyNoReuse
	// WhyTargeted: a run narrowed below whole units neither reuses nor
	// records.
	WhyTargeted
	// WhyNever: the unit, or its suite, is never reused (roster).
	WhyNever
	// WhyNoSandbox: the host cannot confine a unit, so nothing is reused.
	WhyNoSandbox
)

// Why is a running unit's reason.
type Why struct {
	Kind WhyKind
	// Changed are the inputs that differ from the record compared against,
	// sorted (WhyInputsChanged, and WhyFailedBefore after an edit).
	Changed []string
	// Env are the environment variables among Changed, each with the
	// record's value and this run's (EnvChanges).
	Env []EnvChange
	// Detail is the never-reused reason (WhyNever).
	Detail string
}

// String spells the reason for a log line, naming one changed input.
func (w Why) String() string {
	switch w.Kind {
	case WhyNeverRecorded:
		return reusewhy.NeverRecorded
	case WhyFailedBefore:
		if len(w.Changed) == 0 {
			return "failed before, inputs unchanged"
		}
		return "failed before, inputs changed since: " + oneChanged(w.Changed)
	case WhyInputsChanged:
		return "inputs changed since its newest green record: " + oneChanged(w.Changed)
	case WhyNoReuse:
		return "this run reuses nothing (--no-reuse, --record or --coverage)"
	case WhyTargeted:
		return "a targeted run neither reuses nor records"
	case WhyNever:
		return "never reused: " + w.Detail
	case WhyNoSandbox:
		return "reuse unavailable: no sandbox"
	}
	panic(fmt.Sprintf("reuse: no spelling for the reason kind %d", w.Kind))
}

// oneChanged names the first changed input and how many more there are.
func oneChanged(names []string) string {
	if len(names) == 0 {
		panic("reuse: a changed-inputs reason names no input")
	}
	if len(names) == 1 {
		return names[0]
	}
	return fmt.Sprintf("%s and %d more", names[0], len(names)-1)
}

// UnitVerdict is one unit's decision.
type UnitVerdict struct {
	Unit
	// Keyed is a unit this run confines to its own inputs and may record.
	Keyed   bool
	Key     Key
	Profile string
	// Reused is the record this run reuses instead of running the unit.
	Reused *Record
	// Why is why a unit that runs is not reused.
	Why Why
	// Members are a keyed batch's members decided one by one (decideBatch),
	// in the batch's order; nil for every other unit.
	Members []MemberVerdict
}

// MemberVerdict is one member of a batch, decided on its own inputs.
type MemberVerdict struct {
	File string
	Key  Key
	// Reused is the member's own record this run reuses, nil when it runs.
	Reused *Record
	// Why is why a member that runs is not reused.
	Why Why
}

// RunMembers are the members of a batch that run, in order: every member
// not reused.
func (v UnitVerdict) RunMembers() []string {
	var out []string
	for _, m := range v.Members {
		if m.Reused == nil {
			out = append(out, m.File)
		}
	}
	return out
}

// SuiteVerdict is one suite's units decided.
type SuiteVerdict struct {
	SuiteUnits
	Units []UnitVerdict
	// Confined is a suite whose units run under profiles: a keyed suite on a
	// host that can confine.
	Confined bool
	// EnvelopeProfile is the envelope's profile file (confined suites only);
	// empty when the run derived no envelope (Derive), whose infra units then
	// run unconfined.
	EnvelopeProfile string
	// StartProfile is the shared start's profile file (a confined suite with
	// a Start only).
	StartProfile string
}

// AllReused reports whether every unit of the suite is reused: the suite
// does not run at all.
func (v SuiteVerdict) AllReused() bool {
	if len(v.Units) == 0 {
		return false
	}
	for _, u := range v.Units {
		if u.Reused == nil {
			return false
		}
	}
	return true
}

// Reused counts the reused units.
func (v SuiteVerdict) Reused() int {
	n := 0
	for _, u := range v.Units {
		if u.Reused != nil {
			n++
		}
	}
	return n
}

// Decide keys every unit of one suite and decides which this run reuses.
// sandboxErr is the host's ProbeSandbox answer: without a sandbox nothing is
// confined, so nothing is reused or recorded.
//
// EVERY MODE CONFINES, a targeted run included. A test's digest names what it
// could read, and a pass and a failure of it under one digest are the proof of
// a race (testrun.v1.TestRunTestResult.inputs_digest), so the digest is only
// ever reported by a run that held the test to it. A repair's rerun of a failed
// gate test is always targeted, so its tests name their digests like any
// other's (owner ruling, 2026-12-03). On 2026-12-25 a gate's
// confined unit failed on two files it did not declare, a targeted rerun
// passed unconfined under the same digest, and the failure was recorded as a
// race.
//
// WHAT A TARGETED RUN LEAVES UNCONFINED IS A SUITE'S INFRA, its builds, where
// Derive made no envelope for them. They name no digest and are no test, so
// nothing rests on what they read; the tests they build for are held to their
// own units' inputs.
func Decide(d Deps, su SuiteUnits, mode Mode, sandboxErr error) (SuiteVerdict, error) {
	v := SuiteVerdict{SuiteUnits: su, Units: make([]UnitVerdict, len(su.Units))}
	for i, u := range su.Units {
		v.Units[i] = UnitVerdict{Unit: u}
	}
	s := su.Suite
	switch {
	case s.Reuse == nil:
		for i := range v.Units {
			v.Units[i].Why = Why{Kind: WhyNever, Detail: s.NeverReused}
		}
		return v, nil
	case sandboxErr != nil:
		for i := range v.Units {
			v.Units[i].Why = Why{Kind: WhyNoSandbox}
		}
		return v, nil
	}
	v.Confined = true
	switch {
	case su.Envelope != nil:
		profile, err := writeProfile(d, s.Name+".envelope", su.Envelope)
		if err != nil {
			return SuiteVerdict{}, err
		}
		v.EnvelopeProfile = profile
	case mode != Targeted:
		return SuiteVerdict{}, fmt.Errorf("reuse: %s has no envelope to confine its builds to, which only a targeted run may lack", s.Name)
	}
	if su.Start != nil {
		profile, err := writeProfile(d, s.Name+".start", su.Start)
		if err != nil {
			return SuiteVerdict{}, err
		}
		v.StartProfile = profile
	}
	tools, err := d.Toolchain(s.Kind)
	if err != nil {
		return SuiteVerdict{}, fmt.Errorf("reuse: %s's toolchain: %w", s.Name, err)
	}
	errs := make([]error, len(v.Units))
	var wg sync.WaitGroup
	for i := range v.Units {
		if v.Units[i].Never != "" {
			v.Units[i].Why = Why{Kind: WhyNever, Detail: v.Units[i].Never}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = decideUnit(d, s, &v.Units[i], mode, tools)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return SuiteVerdict{}, err
		}
	}
	return v, nil
}

// unitFacts are a unit of suite s's non-file inputs.
func unitFacts(d Deps, s roster.Suite, u Unit, tools map[string]string) (Facts, error) {
	host, err := hostFacts(d, s, u.Name)
	if err != nil {
		return Facts{}, err
	}
	return Facts{Suite: u.Desc, Toolchain: tools, Env: confine.KeyedEnv(d.Environ), Host: host,
		BindingBytes: slices.Contains(s.Reuse.BindingBytes, u.Name)}, nil
}

func decideUnit(d Deps, s roster.Suite, v *UnitVerdict, mode Mode, tools map[string]string) error {
	if v.MemberSets != nil {
		return decideBatch(d, v, mode, tools)
	}
	facts, err := unitFacts(d, s, v.Unit, tools)
	if err != nil {
		return err
	}
	dec, err := decideKeyed(d, v.RecordName(), v.Set, facts, mode)
	if err != nil {
		return err
	}
	v.Keyed, v.Key, v.Profile, v.Reused, v.Why = true, dec.Key, dec.Profile, dec.Reused, dec.Why
	return nil
}

// memberFacts are one batch member's non-file inputs.
func memberFacts(d Deps, u Unit, member string, tools map[string]string) Facts {
	return Facts{Suite: u.MemberDescs[member], Toolchain: tools, Env: confine.KeyedEnv(d.Environ)}
}

// REUSE OF A BATCH IS PER FILE. A batch (suites.BatchFiles) is only how its
// files share a process: each member is keyed, looked up and recorded on its
// own inputs (MemberSets) under its own record (MemberRecordName), so the
// batch runs only the members whose inputs changed since each last passed,
// and moving a file to another batch reruns nothing. The batch runs confined
// to the inputs of the members it runs, together.
//
// THE ACCEPTED CAVEAT: a member that passed beside some files is taken to
// pass beside any others. A cross-file leak that this hides (one file's
// state breaking another's in their shared process) is a defect, fixed at its
// source, as for every shared process (AGENTS.md "Integration tests share one
// canonical process, each case on its own slice").
func decideBatch(d Deps, v *UnitVerdict, mode Mode, tools map[string]string) error {
	v.Keyed = true
	v.Members = make([]MemberVerdict, 0, len(v.Unit.Members))
	run := confine.NewInputSet()
	var lines []string
	var newest *Record
	for _, m := range v.Unit.Members {
		set, ok := v.MemberSets[m]
		if !ok {
			return fmt.Errorf("reuse: %s's batch %s has no input set for its member %s", v.Suite, v.Name, m)
		}
		dec, err := decideKeyed(d, MemberRecordName(v.Suite, m), set, memberFacts(d, v.Unit, m, tools), mode)
		if err != nil {
			return err
		}
		v.Members = append(v.Members, MemberVerdict{File: m, Key: dec.Key, Reused: dec.Reused, Why: dec.Why})
		lines = append(lines, m+"="+dec.Key.Digest)
		if dec.Reused != nil {
			if newest == nil || dec.Reused.PassedAt.After(newest.PassedAt) {
				newest = dec.Reused
			}
			continue
		}
		if len(v.RunMembers()) == 1 {
			// The batch runs for its first running member's reason.
			v.Why = dec.Why
		}
		run.AddAll(set)
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	v.Key = Key{Digest: hex.EncodeToString(sum[:])}
	if len(v.RunMembers()) == 0 {
		v.Reused = newest
		return nil
	}
	profile, err := writeProfile(d, v.RecordName(), run)
	if err != nil {
		return err
	}
	v.Profile = profile
	return nil
}

// writeProfile writes set's profile into the run's profile directory, as
// "<name>.sb".
func writeProfile(d Deps, name string, set *confine.InputSet) (string, error) {
	profile, err := confine.Profile(d.Repo, d.DenyRoots, set)
	if err != nil {
		return "", fmt.Errorf("reuse: %s's profile: %w", name, err)
	}
	p := filepath.Join(d.ProfileDir, name+".sb")
	if err := os.WriteFile(p, []byte(profile), 0o644); err != nil {
		return "", fmt.Errorf("reuse: write %s's profile: %w", name, err)
	}
	return p, nil
}

// CombinedKey is a wholly reused suite's key: one digest over its units'
// record names and keys, so the gate's line names one key for the suite.
func (v SuiteVerdict) CombinedKey() Key {
	lines := make([]string, 0, len(v.Units))
	for _, u := range v.Units {
		lines = append(lines, u.RecordName()+"="+u.Key.Digest)
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return Key{Digest: hex.EncodeToString(sum[:])}
}

// newestReused is the most recently passed of the reused units' records.
func (v SuiteVerdict) newestReused() Record {
	var newest *Record
	for _, u := range v.Units {
		if u.Reused != nil && (newest == nil || u.Reused.PassedAt.After(newest.PassedAt)) {
			newest = u.Reused
		}
	}
	if newest == nil {
		panic(fmt.Sprintf("reuse: %s has no reused unit", v.Suite.Name))
	}
	return *newest
}

// Report prints one suite's decision through the run's log. A wholly reused
// suite gets the line the merge gate reads (src/daemon/internal/merge/testgate.go
// suiteReused), naming its newest record; a suite that runs gets its tally
// and one line per running unit, naming why it runs.
func Report(log Logger, v SuiteVerdict) {
	name := v.Suite.Name
	if v.AllReused() {
		r := v.newestReused()
		log.Infof("%s: reused a green run (%s)", name, passedClause(v.CombinedKey(), r))
		log.Infof("%s: reuse: all %d units reused", name, len(v.Units))
		return
	}
	reused := v.Reused()
	log.Infof("%s: reuse: %d units, %d reused, %d run (%s)", name, len(v.Units), reused, len(v.Units)-reused, whyTallyOf([]SuiteVerdict{v}))
	for _, u := range v.Units {
		if u.Reused != nil {
			continue
		}
		if u.Members != nil {
			log.Infof("%s: %s runs %d of its %d files (inputs %s): %s", name, u.Label(), len(u.RunMembers()), len(u.Members), u.Key.Short(), u.Why)
			continue
		}
		if u.Keyed {
			log.Infof("%s: %s runs (inputs %s): %s", name, u.Label(), u.Key.Short(), u.Why)
			continue
		}
		log.Infof("%s: %s runs: %s", name, u.Label(), u.Why)
	}
	reportEnvChanges(log, v)
}

// reportEnvChanges logs each environment value that differs from the records
// of the suite's running units, once per distinct change with how many units
// it reruns, so a drift between the processes that start runs shows at once.
func reportEnvChanges(log Logger, v SuiteVerdict) {
	counts := map[EnvChange]int{}
	var order []EnvChange
	for _, u := range v.Units {
		if u.Reused != nil {
			continue
		}
		for _, c := range u.Why.Env {
			if counts[c] == 0 {
				order = append(order, c)
			}
			counts[c]++
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].Name < order[j].Name })
	for _, c := range order {
		log.Infof("%s: the environment differs from %d units' records: %s", v.Suite.Name, counts[c], c)
	}
}

// whyOrder is the order a tally names the reasons in.
var whyOrder = []WhyKind{WhyFailedBefore, WhyInputsChanged, WhyNeverRecorded, WhyNoReuse, WhyTargeted, WhyNever, WhyNoSandbox}

// whyTallyOf counts the running units of verdicts by reason: "2 failed
// before, 1 inputs changed", or "none" when every unit is reused.
func whyTallyOf(verdicts []SuiteVerdict) string {
	counts := map[WhyKind]int{}
	for _, v := range verdicts {
		for _, u := range v.Units {
			if u.Reused == nil {
				counts[u.Why.Kind]++
			}
		}
	}
	var why []string
	for _, k := range whyOrder {
		if counts[k] > 0 {
			why = append(why, fmt.Sprintf("%d %s", counts[k], whyTally[k]))
		}
	}
	if len(why) == 0 {
		return "none"
	}
	return strings.Join(why, ", ")
}

// whyTally names each reason in a suite's tally, in the vocabulary the
// daemon reads back (reusewhy).
var whyTally = map[WhyKind]string{
	WhyFailedBefore:  reusewhy.FailedBefore,
	WhyInputsChanged: reusewhy.InputsChanged,
	WhyNeverRecorded: reusewhy.NeverRecorded,
	WhyNoReuse:       reusewhy.NoReuse,
	WhyTargeted:      reusewhy.Targeted,
	WhyNever:         reusewhy.Never,
	WhyNoSandbox:     reusewhy.NoSandbox,
}

// unitOfSpec is the unit index owning each of su's specs, and whether each
// spec is infra. Every spec of u is owned by exactly one unit or is infra:
// anything else is a deriver's bug.
func specOwners(su SuiteUnits, u suites.Units) (map[string]int, map[string]bool) {
	owner := map[string]int{}
	for i, unit := range su.Units {
		for _, id := range unit.Specs {
			if j, dup := owner[id]; dup {
				panic(fmt.Sprintf("reuse: %s's %s belongs to both %s and %s", su.Suite.Name, id, su.Units[j].Label(), unit.Label()))
			}
			owner[id] = i
		}
	}
	infra := map[string]bool{}
	for _, id := range su.Infra {
		if _, both := owner[id]; both {
			panic(fmt.Sprintf("reuse: %s's %s is both infra and a unit's", su.Suite.Name, id))
		}
		infra[id] = true
	}
	check := func(id string) {
		if _, ok := owner[id]; !ok && !infra[id] {
			panic(fmt.Sprintf("reuse: %s's %s belongs to no unit and is no infra", su.Suite.Name, id))
		}
	}
	for _, a := range u.Atomic {
		check(a.ID)
	}
	for _, sp := range u.Splits {
		check(sp.Group)
	}
	return owner, infra
}

// SkipReused drops every reused unit's specs from u, narrows every batch to
// the members it runs, then every infra unit no
// remaining spec depends on, and places u's module builds over the packages
// that remain (suites.Units.Finish).
func SkipReused(v SuiteVerdict, u suites.Units) suites.Units {
	owner, infra := specOwners(v.SuiteUnits, u)
	reused := func(id string) bool {
		i, ok := owner[id]
		return ok && v.Units[i].Reused != nil
	}
	var splits []suites.Split
	for _, sp := range u.Splits {
		if reused(sp.Group) {
			continue
		}
		// A batch runs only its members not reused (decideBatch).
		if i, ok := owner[sp.Group]; ok && v.Units[i].Members != nil {
			sp.Items = v.Units[i].RunMembers()
		}
		splits = append(splits, sp)
	}
	var kept []run.Spec
	for _, a := range u.Atomic {
		if !reused(a.ID) {
			kept = append(kept, a)
		}
	}
	// An infra unit runs only for the specs that remain: the dependency
	// closure from them.
	byID := map[string]run.Spec{}
	for _, a := range kept {
		byID[a.ID] = a
	}
	needed := map[string]bool{}
	var walk func(deps []string)
	walk = func(deps []string) {
		for _, dep := range deps {
			if needed[dep] {
				continue
			}
			needed[dep] = true
			if a, ok := byID[dep]; ok {
				walk(a.Deps)
			}
		}
	}
	for _, sp := range splits {
		walk(sp.Deps)
	}
	for _, a := range kept {
		if !infra[a.ID] {
			walk(a.Deps)
		}
	}
	var atomic []run.Spec
	for _, a := range kept {
		if !infra[a.ID] || needed[a.ID] {
			atomic = append(atomic, a)
		}
	}
	u.Splits, u.Atomic = splits, atomic
	return u.Finish()
}

// Confine starts every spec of a confined suite under its profile and the
// scrubbed environment (`testrun confine`): a keyed unit's specs under the
// unit's own profile, an infra unit (whose output the keyed units run) under
// the envelope's, or unconfined where a targeted run derived no envelope
// (Derive). A never-reused unit's specs run unconfined: it is never
// recorded, so nothing rests on what it reads, and some cannot run inside a
// sandbox at all (a test that applies profiles itself). An unconfined suite's
// units are left as they are.
//
// CONFINE COMES LAST: its Units carry no GoBuilds, so no later Finish can
// place an unconfined build.
//
// A batch's spec that records its files' reads (run.Spec.Reads) is held to each
// file's own inputs once it passes (checkBatchReads).
//
// A DIGEST IS STAMPED ONLY WHERE A PROFILE IS APPLIED, in the one place both
// happen, so no unconfined test can name one.
func Confine(self, repo string, v SuiteVerdict, u suites.Units) suites.Units {
	if !v.Confined {
		return u
	}
	return mapConfinements(v, u, func(c confinement, items []string, sp run.Spec) run.Spec {
		if c.profile == "" {
			return sp
		}
		if c.batch != nil && sp.Reads != "" {
			dir, record := sp.Dir, sp.Reads
			sp.CheckReads = func() error { return checkBatchReads(repo, dir, record, *c.batch, items) }
		}
		sp.Argv = confine.ConfineCommand(self, c.profile, append(slices.Clone(sp.Env), c.hostEnv...), sp.Argv)
		sp.InputsDigest, sp.MemberDigests = c.digest, c.members
		return sp
	})
}

// confinement is one spec's profile and the digest of the inputs it pins: a
// keyed unit's own, and a keyed batch's each member's, none for infra, which
// no test of its own runs in.
type confinement struct {
	profile, digest string
	members         map[string]string
	// batch is the keyed batch the spec runs files of, nil for any other
	// unit's spec.
	batch *UnitVerdict
	// hostEnv names the variables the unit's host facts read (hostFactEnv).
	hostEnv []string
}

// mapConfinements rewrites every spec of U through WRAP, handing it the
// confinement of the unit the spec belongs to, and the items a split's spec
// runs: the plan may cut one split into several.
func mapConfinements(v SuiteVerdict, u suites.Units, wrap func(confinement, []string, run.Spec) run.Spec) suites.Units {
	owner, infra := specOwners(v.SuiteUnits, u)
	confinementOf := func(id string) confinement {
		if i, ok := owner[id]; ok {
			c := confinement{profile: v.Units[i].Profile, hostEnv: hostFactEnv(v.Suite, v.Units[i].Name)}
			if c.profile != "" && v.Units[i].Keyed {
				c.digest = v.Units[i].Key.Digest
				c.members = MemberDigests(v.Units[i])
				if v.Units[i].Members != nil {
					c.batch = &v.Units[i]
				}
			}
			return c
		}
		if !infra[id] {
			panic(fmt.Sprintf("reuse: %s's %s belongs to no unit and is no infra", v.Suite.Name, id))
		}
		return confinement{profile: v.EnvelopeProfile}
	}
	out := suites.Units{Programs: u.Programs}
	for _, sp := range u.Atomic {
		out.Atomic = append(out.Atomic, wrap(confinementOf(sp.ID), nil, sp))
	}
	for _, sp := range u.Splits {
		chunk, c := sp.Chunk, confinementOf(sp.Group)
		sp.Chunk = func(id string, items []string) run.Spec { return wrap(c, items, chunk(id, items)) }
		if named := sp.Named; named != nil {
			sp.Named = func(id string, items []string, names map[string][]string) run.Spec {
				return wrap(c, items, named(id, items, names))
			}
		}
		if p := sp.Prepared; p != nil {
			if v.Confined && v.StartProfile == "" {
				panic(fmt.Sprintf("reuse: %s's shared start %s has no profile", v.Suite.Name, p.Unit.ID))
			}
			// THE SHARED START RUNS UNDER A PROFILE OF ITS OWN (Start), never
			// one split's or the envelope. It runs no test, so it carries no
			// digest.
			sp.Prepared = &suites.Prepared{
				Unit:  wrap(confinement{profile: v.StartProfile}, nil, p.Unit),
				Chunk: func(id string, items []string) run.Spec { return wrap(c, items, p.Chunk(id, items)) },
			}
			// A never-reused split runs unconfined, in an environment the
			// start did not load in, so it makes its own.
			if v.Confined && c.profile == "" {
				sp.Prepared = nil
			}
		}
		out.Splits = append(out.Splits, sp)
	}
	return out
}

// MemberDigests are a keyed batch's members' own digests by file, each the
// key of what that file reads whichever batch runs it (decideBatch); nil for
// a unit that is no batch.
func MemberDigests(v UnitVerdict) map[string]string {
	if v.Members == nil {
		return nil
	}
	out := make(map[string]string, len(v.Members))
	for _, m := range v.Members {
		out[m.File] = m.Key.Digest
	}
	return out
}

// SpecGroup is the split group or atomic unit a run result belongs to: a
// chunk's "<group>#NN", or the unit's own ID.
func SpecGroup(id string) string {
	if i := strings.LastIndex(id, "#"); i >= 0 {
		return id[:i]
	}
	return id
}

// Tally is what one run of a suite's units did, for the run's summary.
type Tally struct {
	Reused, Ran int
}

// RecordOutcomes stores, for every keyed unit of the run that ran, its outcome: a
// pass record when every one of its specs passed, and its last outcome
// either way, so a later run can say it failed before. A unit that passed is
// recorded whatever its suite's other units did. Each is re-keyed first: a
// unit whose inputs changed while it ran passed on bytes no key names, so it
// records nothing and the run says which input moved.
func RecordOutcomes(d Deps, mode Mode, verdicts []SuiteVerdict, results []run.Result) error {
	if mode == Targeted {
		return nil
	}
	ran, failed, cancelled := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, r := range results {
		g := SpecGroup(r.Spec.ID)
		switch r.Outcome {
		case run.Passed:
			ran[g]++
		case run.Failed:
			ran[g]++
			failed[g] = true
		case run.Cancelled:
			cancelled[g] = true
		default:
			panic(fmt.Sprintf("reuse: %s ended with an outcome %d this runner does not know", r.Spec.ID, r.Outcome))
		}
	}
	tools := map[roster.Kind]map[string]string{}
	var outcomes []outcomeRecord
	// ends is where each suite's outcomes end in outcomes.
	ends := make([]int, len(verdicts))
	for at, sv := range verdicts {
		for _, v := range sv.Units {
			if !v.Keyed || v.Reused != nil {
				continue
			}
			n, bad, skipped := 0, false, false
			for _, id := range v.Specs {
				n += ran[id]
				bad = bad || failed[id]
				skipped = skipped || cancelled[id]
			}
			passed, judged := verdict.OfUnit(n, bad, skipped)
			if !judged {
				// Some of its specs never ran (a dependency failed, the run
				// was interrupted) and none failed: no outcome of the unit.
				continue
			}
			if tools[sv.Suite.Kind] == nil {
				t, err := d.Toolchain(sv.Suite.Kind)
				if err != nil {
					return fmt.Errorf("reuse: %s's toolchain: %w", sv.Suite.Name, err)
				}
				tools[sv.Suite.Kind] = t
			}
			if v.Members == nil {
				facts, err := unitFacts(d, sv.Suite, v.Unit, tools[sv.Suite.Kind])
				// Unread, the fact cannot be shown to stand as it did, so this
				// unit records nothing and the rest are recorded.
				var unread *HostFactError
				if errors.As(err, &unread) {
					d.Log.Errorf("%s: %s: not recorded, what it reads of the host could not be read again after it ran: %v", sv.Suite.Name, v.Label(), unread)
					continue
				}
				if err != nil {
					return err
				}
				outcomes = append(outcomes, outcomeRecord{name: v.RecordName(), label: sv.Suite.Name + ": " + v.Label(),
					set: v.Set, facts: facts, key: v.Key, units: n, failed: !passed})
				continue
			}
			// A batch records each member it ran on the member's own inputs
			// (decideBatch), with the batch's outcome.
			for _, m := range v.Members {
				if m.Reused != nil {
					continue
				}
				outcomes = append(outcomes, outcomeRecord{name: MemberRecordName(sv.Suite.Name, m.File),
					label: fmt.Sprintf("%s: %s's file %s", sv.Suite.Name, v.Label(), m.File),
					set:   v.MemberSets[m.File], facts: memberFacts(d, v.Unit, m.File, tools[sv.Suite.Kind]), key: m.Key, units: n, failed: !passed})
			}
		}
		ends[at] = len(outcomes)
	}
	recorded, err := newRecorder(d).record(outcomes)
	if err != nil {
		return err
	}
	from := 0
	for at, sv := range verdicts {
		passes, failures := 0, 0
		for i := from; i < ends[at]; i++ {
			switch {
			case recorded[i] && outcomes[i].failed:
				failures++
			case recorded[i]:
				passes++
			}
		}
		from = ends[at]
		if passes > 0 || failures > 0 {
			d.Log.Infof("%s: reuse: recorded %d passed and %d failed units", sv.Suite.Name, passes, failures)
		}
		if failures > 0 {
			d.Log.Infof("%s ran confined to each unit's own inputs: %s (tools/test/runner/roster; the /zettel-tests skill, \"Every suite declares its inputs; reuse is per unit\")", sv.Suite.Name, confinedRefusal("Reuse"))
		}
	}
	return nil
}

// Summarize prints the run's reuse tally: how many units every selected
// suite was cut into, how many were reused, how many ran, and why they ran.
func Summarize(log Logger, verdicts []SuiteVerdict) {
	total, reused := 0, 0
	for _, v := range verdicts {
		total += len(v.Units)
		reused += v.Reused()
	}
	whole := reusedOnes(verdicts, func(v SuiteVerdict) (string, bool) { return v.Suite.Name, v.AllReused() })
	log.Infof("reuse: %d units, %d reused, %d run (%s)", total, reused, total-reused, whyTallyOf(verdicts))
	if len(whole) > 0 {
		slices.Sort(whole)
		log.Infof("reused an earlier green run of every unit, NOT run: %s (--no-reuse runs them)", strings.Join(whole, " "))
	}
}
