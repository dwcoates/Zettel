package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"

	"zettel/testrun/internal/confine"
)

// A KEYED SUBJECT is one reuse unit of a suite (units.go): a Go package, a
// test file, a suite-wide check, or a whole suite. Every one is keyed,
// confined, looked up and recorded the same way, through decideKeyed and
// recorder.

// keyedDecision is one keyed subject's decision.
type keyedDecision struct {
	Key Key
	// Profile is the file confining the subject's units to its inputs.
	Profile string
	// Reused is the record a run reuses instead of running the subject.
	Reused *Record
	// Why says why a subject that runs is not reused.
	Why Why
}

// decideKeyed keys set under facts as name (the subject's record name in the
// store), writes the profile confining it, and answers the record a run in
// mode reuses, or why the subject runs: it failed before, its inputs changed
// since its newest green record, or it was never recorded.
func decideKeyed(d Deps, name string, set *confine.InputSet, facts Facts, mode Mode) (keyedDecision, error) {
	key, err := ComputeKeyCached(d.Repo, set, facts, d.keyEnv(d.Hashes))
	if err != nil {
		return keyedDecision{}, fmt.Errorf("reuse: key %s: %w", name, err)
	}
	profile, err := writeProfile(d, name, set)
	if err != nil {
		return keyedDecision{}, err
	}
	out := keyedDecision{Key: key, Profile: profile}
	switch mode {
	case NoReuse:
		out.Why = Why{Kind: WhyNoReuse}
		return out, nil
	case Targeted:
		out.Why = Why{Kind: WhyTargeted}
		return out, nil
	}
	rec, ok, err := d.Store.Lookup(name, key.Digest)
	if err != nil {
		return keyedDecision{}, err
	}
	if ok {
		out.Reused = &rec
		return out, nil
	}
	last, hasLast, err := d.Store.Last(name)
	if err != nil {
		return keyedDecision{}, err
	}
	if hasLast && last.Failed {
		var changed []string
		var env []EnvChange
		if last.Key != key.Digest {
			changed = key.Manifest.Changed(last.Manifest)
			env = EnvChanges(last, facts.Env, changed)
		}
		out.Why = Why{Kind: WhyFailedBefore, Changed: changed, Env: env}
		return out, nil
	}
	newest, ok, err := d.Store.Newest(name)
	if err != nil {
		return keyedDecision{}, err
	}
	if !ok {
		out.Why = Why{Kind: WhyNeverRecorded}
		return out, nil
	}
	changed := key.Manifest.Changed(newest.Manifest)
	out.Why = Why{Kind: WhyInputsChanged, Changed: changed, Env: EnvChanges(newest, facts.Env, changed)}
	return out, nil
}

// outcomeRecord is one keyed subject's outcome to record: name on key, when
// re-keying set under facts still gives key. label names the subject in the
// run's log, and units is how many units ran for it.
type outcomeRecord struct {
	name, label string
	set         *confine.InputSet
	facts       Facts
	key         Key
	units       int
	failed      bool
}

// recorder stores the outcomes of one run's keyed subjects. It reads the
// checkout's HEAD once, for the first subject it stores, and every input
// afresh through its own cache, made after the subjects ended and never the
// decision's (HashCache), so a re-key sees what changed while they ran. What
// it alone lists is judged by git before it moves a key (judgeAppeared).
//
// A RECORDER RECORDS ONCE. Its cache answers from its first read, so a second
// group's re-key would not see what changed while that group ran: each group
// of units takes a recorder of its own, made after the group ended.
type recorder struct {
	d     Deps
	cache *HashCache
	// installs holds what differs between each generated node_modules and its
	// package's lock (NodeModulesMismatch), "" for nothing.
	installs       *memo[string, string]
	branch, commit string
	dirty          bool
	// recorded is set once record was called.
	recorded bool
	// ignored is what git ignored before the run, what it ignores at the first
	// record, and what of the paths that appeared it ignores, together; nil
	// until the first record lists it.
	ignored Ignored
	// bindings is the generated protobuf code's symbols at the first record.
	bindings *Bindings
}

// newRecorder is a recorder over d that has read nothing yet.
func newRecorder(d Deps) *recorder {
	return &recorder{d: d, cache: NewHashCache(), installs: newMemo[string, string]()}
}

// recordWidth is how many subjects are re-keyed, and then stored, side by
// side. Both wait on the file system more than they compute, and each holds a
// whole manifest while it lasts, so they are bounded whatever a run holds.
const recordWidth = 8

// record re-keys every outcome, then stores each: a pass record when it
// passed, and its last outcome either way, answering which it recorded. Each
// step works side by side, since every subject's records are its own
// directory's. A subject whose inputs moved while it ran, or that passed on a
// node_modules its lock did not install, records nothing, and its label names
// it in the run's log, in the outcomes' order.
//
// A git that cannot judge what appeared changes no other answer: what matched
// is stored, what did not is refused, and the failure is answered beside them.
//
// A re-key that fails ends the recording there: what comes before it is
// stored, and nothing after it. A record that cannot be written keeps no other
// from being written, since each is true by itself. The answer joins every
// failure.
func (r *recorder) record(outcomes []outcomeRecord) ([]bool, error) {
	recorded := make([]bool, len(outcomes))
	if r.recorded {
		panic("reuse: a recorder recorded twice: its reads of the checkout are of the first time")
	}
	r.recorded = true
	if len(outcomes) == 0 {
		return recorded, nil
	}
	if err := r.readNow(outcomes[0].name); err != nil {
		return recorded, err
	}
	refused := make([]string, len(outcomes))
	errs := make([]error, len(outcomes))
	again := make([]int, len(outcomes))
	for i := range again {
		again[i] = i
	}
	var judgeErr error
	for len(again) > 0 {
		SideBySide(recordWidth, len(again), func(at int) {
			i := again[at]
			refused[i], errs[i] = r.rekey(outcomes[i])
		})
		again = slices.DeleteFunc(again, func(i int) bool { return refused[i] == "" && errs[i] == nil })
		if len(again) == 0 {
			break
		}
		var found bool
		if found, judgeErr = r.judgeAppeared(); !found {
			break
		}
	}
	var keep []int
	var rekeyErr error
	for i, o := range outcomes {
		if errs[i] != nil {
			rekeyErr = errors.Join(errs[i:]...)
			break
		}
		if refused[i] != "" {
			r.d.Log.Errorf("%s: not recorded, %s", o.label, refused[i])
			continue
		}
		keep = append(keep, i)
	}
	if len(keep) > 0 {
		if err := r.readHead(); err != nil {
			return recorded, errors.Join(judgeErr, rekeyErr, err)
		}
	}
	storeErrs := make([]error, len(keep))
	SideBySide(recordWidth, len(keep), func(at int) {
		storeErrs[at] = r.store(outcomes[keep[at]])
		recorded[keep[at]] = storeErrs[at] == nil
	})
	return recorded, errors.Join(judgeErr, rekeyErr, errors.Join(storeErrs...))
}

// readNow reads what git ignores and the generated protobuf code's symbols
// now, before the first re-key, which name is the subject of.
//
// WHAT GIT IGNORES IS RE-READ AFTER THE RUN. An ignored path a unit made
// while it ran is no input either, and the list read before the run cannot
// name it: on 2026-11-14 the tree-sitter-tldr suite's npm install made
// tree-sitter-tldr/node_modules/ while the testrun unit that reads
// tree-sitter-tldr/ ran, and that unit's pass was refused as "its inputs
// changed while it ran", at ERROR.
func (r *recorder) readNow(name string) error {
	if r.d.ListIgnored == nil {
		return fmt.Errorf("reuse: re-key %s after its run: no ListIgnored to read what git ignores now", name)
	}
	now, err := r.d.ListIgnored()
	if err != nil {
		return fmt.Errorf("reuse: re-key %s after its run: %w", name, err)
	}
	if r.d.ReadBindings == nil {
		return fmt.Errorf("reuse: re-key %s after its run: no ReadBindings to read the generated protobuf code by", name)
	}
	if r.bindings, err = r.d.ReadBindings(); err != nil {
		return fmt.Errorf("reuse: re-key %s after its run: %w", name, err)
	}
	r.ignored = append(append(Ignored{}, r.d.Ignored...), now...)
	return nil
}

// judgeAppeared asks git about every path the re-keys listed that the decision
// did not, and reports whether it ignores any that the re-keys took for an
// input. Those are ignored from then on, over the same reads of the checkout.
//
// A PATH IS JUDGED AFTER IT WAS SEEN. No list of what git ignores, however late
// it is read, names a path made between it and the walk that keys an input, as
// a build beside the recording makes one: the walk would refuse the pass for
// it. A path that is gone again by now is judged all the same (gitinfo.Ignores).
//
// Each round ignores at least one more of the paths listed, and the reads are
// kept, so the rounds end.
func (r *recorder) judgeAppeared() (bool, error) {
	if r.d.IgnoredAmong == nil {
		return false, errors.New("reuse: record the run: no IgnoredAmong to ask git about the paths that appeared while it ran")
	}
	top, below := r.cache.appeared(r.d.Hashes)
	now := slices.Clone(r.ignored)
	// What lies in an ignored directory needs no question of its own, and an
	// installed node_modules holds thousands.
	for _, paths := range [][]string{top, below} {
		paths = slices.DeleteFunc(paths, func(p string) bool { return now.Has(strings.TrimSuffix(p, "/")) })
		if len(paths) == 0 {
			continue
		}
		ignored, err := r.d.IgnoredAmong(paths)
		if err != nil {
			return false, fmt.Errorf("reuse: record the run: ask git about the paths that appeared while it ran: %w", err)
		}
		now = append(now, ignored...)
	}
	if len(now) == len(r.ignored) {
		return false, nil
	}
	r.ignored, r.cache = now, r.cache.ignoring()
	return true, nil
}

// rekey keys o's inputs as they are now, and answers why o is not to be
// recorded, "" when it is.
func (r *recorder) rekey(o outcomeRecord) (string, error) {
	env := r.d.keyEnv(r.cache)
	env.Ignored, env.Bindings = r.ignored, r.bindings
	after, err := fullManifest(r.d.Repo, o.set, o.facts, env)
	// An input removed while the subject ran moved like any other.
	var missing *MissingInputError
	if errors.As(err, &missing) {
		return fmt.Sprintf("its inputs changed while it ran: %s was removed", missing.Path), nil
	}
	var unreadable *UnreadableBindingError
	if errors.As(err, &unreadable) {
		return fmt.Sprintf("its inputs changed while it ran: the symbols of %s can no longer be read", unreadable.Path), nil
	}
	// So did one a walk listed and then could not find, or found to be no
	// directory any more.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Sprintf("its inputs changed while it ran: %v", err), nil
	}
	if err != nil {
		return "", fmt.Errorf("reuse: re-key %s after its run: %w", o.name, err)
	}
	if after.digest() != o.key.Digest {
		return "its inputs changed while it ran: " + nameEntries(after.compact().Changed(o.key.Manifest)), nil
	}
	for _, p := range o.set.Absent() {
		there, err := lookFor(r.d.Repo, p)
		if err != nil {
			return "", fmt.Errorf("reuse: re-key %s after its run: %w", o.name, err)
		}
		if there {
			return fmt.Sprintf("its inputs changed while it ran: %s, which its key says is absent, appeared", p), nil
		}
	}
	if o.failed {
		return "", nil
	}
	stale, err := r.staleInstall(o.set)
	if err != nil {
		return "", fmt.Errorf("reuse: check %s's installed packages: %w", o.name, err)
	}
	if stale != "" {
		return "it ran on packages its key does not name: " + stale, nil
	}
	return "", nil
}

// staleInstall names the first generated node_modules tree of set that was
// not installed from its package's lock (NodeModulesMismatch), or "".
func (r *recorder) staleInstall(set *confine.InputSet) (string, error) {
	for _, g := range set.Generated() {
		if path.Base(g) != "node_modules" {
			continue
		}
		why, err := r.installs.get(g, func() (string, error) { return NodeModulesMismatch(r.d.Repo, g) })
		if err != nil {
			return "", err
		}
		if why != "" {
			return g + ": " + why, nil
		}
	}
	return "", nil
}

// readHead reads the checkout's HEAD, once.
func (r *recorder) readHead() error {
	var err error
	if r.branch, r.commit, r.dirty, err = r.d.Head(); err != nil {
		return fmt.Errorf("reuse: read the checkout's HEAD: %w", err)
	}
	return nil
}

// store writes o's records, with the HEAD readHead read.
func (r *recorder) store(o outcomeRecord) error {
	rec := Record{Suite: o.name, Key: o.key.Digest, PassedAt: r.d.Now(), Failed: o.failed, Checkout: r.d.Repo,
		Branch: r.branch, Commit: r.commit, Dirty: r.dirty, Units: o.units, Manifest: o.key.Manifest, Env: RedactedEnv(o.facts.Env)}
	if !o.failed {
		if err := r.d.Store.Put(rec); err != nil {
			return err
		}
	}
	return r.d.Store.PutLast(rec)
}

// SideBySide calls do with every index below n, at most width at a time, and
// answers when all have returned.
func SideBySide(width, n int, do func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(width, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				do(i)
			}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// confinedRefusal says how a read the subject's declaration (field, the
// roster field: Reuse) omits shows in a confined failure: the kernel's
// refusal, or a directory listing it emptied silently.
func confinedRefusal(field string) string {
	return `a failure reading a checkout file with "operation not permitted", or a listing of a checkout directory that comes back empty (filepath.Glob drops the refusal), is a read its ` + field + ` does not declare`
}

// passedClause names the inputs a reused subject's record passed on, and when
// and where it passed, as every reuse report says it.
func passedClause(key Key, r Record) string {
	return fmt.Sprintf("inputs %s, passed %s on %s", key.Short(), r.PassedAt.Local().Format("2006-01-02 15:04"), Source(r))
}

// reusedOnes is the name of every verdict reused, in order: name answers a
// verdict's name and whether it was reused.
func reusedOnes[V any](verdicts []V, name func(V) (string, bool)) []string {
	var out []string
	for _, v := range verdicts {
		if n, reused := name(v); reused {
			out = append(out, n)
		}
	}
	return out
}
