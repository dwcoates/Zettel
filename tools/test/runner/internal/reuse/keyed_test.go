package reuse

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/run"
)

// keyedSubject is the fixture's one keyed subject: the file prompts/p.md.
func keyedSubject(t *testing.T, f fixture) (*confine.InputSet, Facts) {
	t.Helper()
	set := confine.NewInputSet()
	if err := errors.Join(set.AddTree("prompts"), set.AddMarkdown("prompts")); err != nil {
		t.Fatal(err)
	}
	return set, Facts{Suite: "subject", Toolchain: map[string]string{"go": "go1.24"}}
}

func TestDecideKeyed(t *testing.T) {
	tests := []struct {
		name    string
		mode    Mode
		before  func(t *testing.T, f fixture, set *confine.InputSet, facts Facts)
		reused  bool
		wantWhy string
	}{
		{"no record", Reusing, nil, false, "never recorded"},
		{"a failure on the same key", Reusing, func(t *testing.T, f fixture, set *confine.InputSet, facts Facts) {
			dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: true}); err != nil || !ok {
				t.Fatalf("record = %v, %v", ok, err)
			}
		}, false, "failed before, inputs unchanged"},
		{"a record of the same key", Reusing, recordSubject, true, ""},
		{"a record of an earlier key", Reusing, func(t *testing.T, f fixture, set *confine.InputSet, facts Facts) {
			recordSubject(t, f, set, facts)
			write(t, f.d.Repo, "prompts/p.md", "changed")
		}, false, "inputs changed since its newest green record: " + "prompts/p.md"},
		{"--no-reuse", NoReuse, recordSubject, false, "this run reuses nothing (--no-reuse, --record or --coverage)"},
		{"a targeted run", Targeted, recordSubject, false, "a targeted run neither reuses nor records"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			set, facts := keyedSubject(t, f)
			if tt.before != nil {
				tt.before(t, f, set, facts)
			}

			// Act
			dec, err := decideKeyed(f.d, "subject", set, facts, tt.mode)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if (dec.Reused != nil) != tt.reused || (!tt.reused && dec.Why.String() != tt.wantWhy) {
				t.Fatalf("decision = reused %v why %q, want reused %v why %q", dec.Reused != nil, dec.Why, tt.reused, tt.wantWhy)
			}
			if dec.Profile != filepath.Join(f.d.ProfileDir, "subject.sb") {
				t.Fatalf("profile = %s, want the subject's own file in the profile directory", dec.Profile)
			}
			if _, err := os.Stat(dec.Profile); err != nil {
				t.Fatalf("the profile was not written: %v", err)
			}
		})
	}
}

// recordOne records one outcome through r, answering whether it was recorded.
func recordOne(r *recorder, o outcomeRecord) (bool, error) {
	recorded, err := r.record([]outcomeRecord{o})
	return recorded[0], err
}

// recordSubject records a pass of the keyed subject on its current inputs.
func recordSubject(t *testing.T, f fixture, set *confine.InputSet, facts Facts) {
	t.Helper()
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false}); err != nil || !ok {
		t.Fatalf("record = %v, %v", ok, err)
	}
}

// TestTheKeyedEnvironmentDecidesReuse pins the canonical environment end to
// end: a record made by a run the daemon started is reused by a run the
// tests service started, whose inherited module-fetch and locale settings
// differ, while a Go setting that changes a build reruns and says so.
func TestTheKeyedEnvironmentDecidesReuse(t *testing.T) {
	recorded := []string{"HOME=/h", "PATH=/bin", "GOFLAGS=-p=1", "GOPRIVATE=example.com/*", "LANG=en_US.UTF-8"}
	tests := []struct {
		name    string
		now     []string
		reused  bool
		wantWhy string
		wantEnv []EnvChange
	}{
		{"a different inherited GOPRIVATE", []string{"HOME=/h", "PATH=/bin", "GOFLAGS=-p=1", "GOPRIVATE=other.example/*"}, true, "", nil},
		{"no inherited GOPRIVATE or LANG", []string{"HOME=/h", "PATH=/bin", "GOFLAGS=-p=1"}, true, "", nil},
		{"a changed GOFLAGS", []string{"HOME=/h", "PATH=/bin", "GOFLAGS=-race", "GOPRIVATE=example.com/*"}, false,
			"inputs changed since its newest green record: @env GOFLAGS",
			[]EnvChange{{Name: "GOFLAGS", Old: "-p=1", OldSet: true, OldKnown: true, New: "-race", NewSet: true}}},
		{"an unset GOFLAGS", []string{"HOME=/h", "PATH=/bin"}, false,
			"inputs changed since its newest green record: @env GOFLAGS",
			[]EnvChange{{Name: "GOFLAGS", Old: "-p=1", OldSet: true, OldKnown: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			set, facts := keyedSubject(t, f)
			facts.Env = confine.KeyedEnv(recorded)
			recordSubject(t, f, set, facts)
			facts.Env = confine.KeyedEnv(tt.now)

			// Act
			dec, err := decideKeyed(f.d, "subject", set, facts, Reusing)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if (dec.Reused != nil) != tt.reused || (!tt.reused && dec.Why.String() != tt.wantWhy) {
				t.Fatalf("decision = reused %v why %q, want reused %v why %q", dec.Reused != nil, dec.Why, tt.reused, tt.wantWhy)
			}
			if !slices.Equal(dec.Why.Env, tt.wantEnv) {
				t.Fatalf("Why.Env = %+v, want %+v", dec.Why.Env, tt.wantEnv)
			}
		})
	}
}

// TestAFailedUnitSaysWhichEnvironmentValuesChanged pins that a rerun of a
// failed unit names its environment's changes against its last outcome.
func TestAFailedUnitSaysWhichEnvironmentValuesChanged(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	facts.Env = confine.KeyedEnv([]string{"GOFLAGS=-p=1"})
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: true}); err != nil || !ok {
		t.Fatalf("record = %v, %v", ok, err)
	}
	facts.Env = confine.KeyedEnv([]string{"GOFLAGS=-race"})

	// Act
	dec, err = decideKeyed(f.d, "subject", set, facts, Reusing)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []EnvChange{{Name: "GOFLAGS", Old: "-p=1", OldSet: true, OldKnown: true, New: "-race", NewSet: true}}
	if dec.Why.Kind != WhyFailedBefore || !slices.Equal(dec.Why.Env, want) {
		t.Fatalf("Why = %+v, want failed before with %+v", dec.Why, want)
	}
}

// TestARecordStoresItsEnvironmentRedacted pins that the recorder stores the
// key's environment through RedactedEnv, so a secret never reaches the store.
func TestARecordStoresItsEnvironmentRedacted(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	facts.Env = map[string]string{"GOFLAGS": "-p=1", "GO_TOKEN": "hunter2"}

	// Act
	recordSubject(t, f, set, facts)

	// Assert
	got, ok, err := f.d.Store.Newest("subject")
	if err != nil || !ok {
		t.Fatalf("Newest = %v, %v", ok, err)
	}
	if want := RedactedEnv(facts.Env); !maps.Equal(got.Env, want) {
		t.Fatalf("record's Env = %v, want %v", got.Env, want)
	}
}

func TestDecideKeyedFails(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, f *fixture, set *confine.InputSet)
		subj  string
		want  string
	}{
		{"an input that is not there", func(t *testing.T, f *fixture, set *confine.InputSet) {
			if err := set.AddFile("missing.md"); err != nil {
				t.Fatal(err)
			}
		}, "subject", "reuse: key subject: "},
		{"a profile directory that cannot be written", func(t *testing.T, f *fixture, _ *confine.InputSet) {
			f.d.ProfileDir = filepath.Join(f.d.ProfileDir, "absent")
		}, "subject", "reuse: write subject's profile: "},
		{"a name the store refuses", func(*testing.T, *fixture, *confine.InputSet) {}, "not/a name", "is not a suite name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			set, facts := keyedSubject(t, f)
			tt.setup(t, &f, set)
			if strings.Contains(tt.subj, "/") {
				// The profile file must still be writable for the store's
				// refusal to be reached.
				if err := os.MkdirAll(filepath.Join(f.d.ProfileDir, "not"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			_, err := decideKeyed(f.d, tt.subj, set, facts, Reusing)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("decideKeyed = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestTheRecorderReadsHeadOnceForEveryRecord(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	heads := 0
	head := f.d.Head
	f.d.Head = func() (string, string, bool, error) { heads++; return head() }
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	var outcomes []outcomeRecord
	for _, name := range []string{"subject", "subject@a", "subject@b"} {
		outcomes = append(outcomes, outcomeRecord{name: name, label: name, set: set, facts: facts, key: dec.Key, units: 2})
	}

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	if err != nil || slices.Contains(recorded, false) {
		t.Fatalf("record = %v, %v, want every outcome recorded", recorded, err)
	}
	if heads != 1 {
		t.Fatalf("HEAD read %d times, want once", heads)
	}
	rec, ok, err := f.d.Store.Lookup("subject@b", dec.Key.Digest)
	if err != nil || !ok || rec.Branch != "feature" || rec.Commit != "c0ffee" || rec.Units != 2 {
		t.Fatalf("record = %+v, %v, %v; want feature c0ffee with 2 units", rec, ok, err)
	}
}

// A second group's re-key would be answered by what the first one read.
func TestARecorderRecordsOnce(t *testing.T) {
	// Arrange
	r := newRecorder(newFixture(t).d)
	if _, err := r.record(nil); err != nil {
		t.Fatal(err)
	}
	defer func() {
		// Assert
		if got := fmt.Sprint(recover()); !strings.Contains(got, "a recorder recorded twice") {
			t.Fatalf("panic = %v, want the second call refused", got)
		}
	}()

	// Act
	_, _ = r.record(nil)
}

func TestAGitThatCannotJudgeWhatAppearedChangesNoOtherAnswer(t *testing.T) {
	// Arrange: one of three subjects reads a tree a file appeared in.
	f := newFixture(t)
	write(t, f.d.Repo, "other/o.md", "o")
	other := confine.NewInputSet()
	if err := other.AddTree("other"); err != nil {
		t.Fatal(err)
	}
	moved, facts := keyedSubject(t, f)
	var outcomes []outcomeRecord
	for _, s := range []struct {
		name string
		set  *confine.InputSet
	}{{"before", other}, {"moved", moved}, {"after", other}} {
		dec, err := decideKeyed(f.d, s.name, s.set, facts, NoReuse)
		if err != nil {
			t.Fatal(err)
		}
		outcomes = append(outcomes, outcomeRecord{name: s.name, label: s.name, set: s.set, facts: facts, key: dec.Key, units: 1})
	}
	write(t, f.d.Repo, "prompts/q.md", "new")
	f.d.IgnoredAmong = func([]string) ([]string, error) { return nil, errors.New("check-ignore failed") }

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "check-ignore failed") {
		t.Fatalf("err = %v, want git's failure", err)
	}
	if !slices.Equal(recorded, []bool{true, false, true}) {
		t.Fatalf("recorded = %v, want the two that did not move", recorded)
	}
	if len(f.log.errs) != 1 || !strings.Contains(f.log.errs[0], "moved: not recorded, its inputs changed while it ran") || !strings.Contains(f.log.errs[0], "prompts/q.md") {
		t.Fatalf("errors = %q, want the refusal and its reason", f.log.errs)
	}
}

func TestTheRecorderRecordsNothingForAnInputThatBecameAFile(t *testing.T) {
	// Arrange: prompts/more was a directory when the walk listed prompts/.
	f := newFixture(t)
	write(t, f.d.Repo, "prompts/more/m.md", "m")
	set, facts := keyedSubject(t, f)
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	r := newRecorder(f.d)
	if _, err := (hasher{repo: f.d.Repo, cache: r.cache}).readDir("prompts"); err != nil {
		t.Fatal(err)
	}
	removeAll(t, f.d.Repo, "prompts/more")
	write(t, f.d.Repo, "prompts/more", "a file now")

	// Act
	ok, err := recordOne(r, outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1})

	// Assert
	if err != nil || ok || len(f.log.errs) != 1 || !strings.Contains(f.log.errs[0], "its inputs changed while it ran") {
		t.Fatalf("record = %v, %v, errors %q, want one refusal and no failure of the run", ok, err, f.log.errs)
	}
}

func TestTheRecorderRecordsNothingOnceAPathKnownToBeAbsentAppeared(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	if err := set.AddAbsent("aside/tsconfig.json"); err != nil {
		t.Fatal(err)
	}
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.d.Repo, "aside/tsconfig.json", "written mid-run")

	// Act
	ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

	// Assert
	if err != nil || ok {
		t.Fatalf("record = %v, %v; want nothing recorded and no error", ok, err)
	}
	if want := "the subject: not recorded, its inputs changed while it ran: aside/tsconfig.json (known to be absent)"; !slices.Contains(f.log.errs, want) {
		t.Fatalf("errors = %q, want %q", f.log.errs, want)
	}
}

func TestAPathThatCannotBeLookedForAgainRecordsNothing(t *testing.T) {
	// Arrange: a directory that may not be searched once the unit ran.
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	write(t, f.d.Repo, "shut/a.ts", "export {}")
	if err := set.AddAbsent("shut/tsconfig.json"); err != nil {
		t.Fatal(err)
	}
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	chmod(t, f.d.Repo, "shut", 0)
	t.Cleanup(func() { chmod(t, f.d.Repo, "shut", 0o755) })

	// Act
	ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

	// Assert
	if ok || err == nil || !strings.Contains(err.Error(), "shut/tsconfig.json") {
		t.Fatalf("record = %v, %v; want the lookup that failed named and nothing recorded", ok, err)
	}
}

func TestTheRecorderRecordsNothingForInputsThatMoved(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.d.Repo, "prompts/p.md", "edited mid-run")

	// Act
	ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

	// Assert
	if err != nil || ok {
		t.Fatalf("record = %v, %v; want nothing recorded and no error", ok, err)
	}
	if want := "the subject: not recorded, its inputs changed while it ran: " + "prompts/p.md"; !slices.Contains(f.log.errs, want) {
		t.Fatalf("errors = %q, want %q", f.log.errs, want)
	}
	if _, found, _ := f.d.Store.Newest("subject"); found {
		t.Fatal("a record was stored for inputs that moved")
	}
}

func TestTheRecorderRecordsNothingForAnInputRemovedWhileItRan(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.d.Repo, "prompts")); err != nil {
		t.Fatal(err)
	}

	// Act
	ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

	// Assert
	if err != nil || ok {
		t.Fatalf("record = %v, %v; want nothing recorded and no error", ok, err)
	}
	if want := "the subject: not recorded, its inputs changed while it ran: " + "prompts was removed"; !slices.Contains(f.log.errs, want) {
		t.Fatalf("errors = %q, want %q", f.log.errs, want)
	}
	if _, found, _ := f.d.Store.Last("subject"); found {
		t.Fatal("a last outcome was stored for an input that was removed")
	}
}

// A path git ignores that a unit made while the run ran (an npm install's
// node_modules inside an input tree) is no input, so the pass is recorded
// (2026-11-14: src/tree-sitter-tldr/node_modules/ refused a testrun unit's pass).
func TestTheRecorderRecordsPastAnIgnoredPathMadeWhileTheRunRan(t *testing.T) {
	// Arrange
	f := newFixture(t)
	set, facts := keyedSubject(t, f)
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.d.Repo, "prompts/node_modules/.bin/tool", "installed mid-run")
	f.d.ListIgnored = func() (Ignored, error) { return Ignored{"prompts/node_modules/"}, nil }

	// Act
	ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

	// Assert
	if err != nil || !ok || len(f.log.errs) != 0 {
		t.Fatalf("record = %v, %v, errors %q; want the pass recorded", ok, err, f.log.errs)
	}
}

// A build beside the recording makes a path after what git ignores was listed
// and before a walk meets it, so the walk's own listing is what git judges.
func TestTheRecorderJudgesWhatAppearedAfterItSawIt(t *testing.T) {
	tests := []struct {
		name string
		// made are written while the unit ran, and gone removed again once the
		// re-key listed them.
		made, gone []string
		ignored    []string
		// asked is every question put to git, in order.
		asked [][]string
		// refused is what the refusal names, "" for a recorded pass.
		refused string
	}{
		{name: "nothing appeared"},
		{name: "a build's output directory", made: []string{"prompts/dist/a.js", "prompts/dist/b/c.js"}, ignored: []string{"prompts/dist/"},
			asked: [][]string{{"prompts/dist/"}}},
		{name: "an ignored file", made: []string{"prompts/x.log"}, ignored: []string{"prompts/x.log"}, asked: [][]string{{"prompts/x.log"}}},
		{name: "an ignored file that is gone again", made: []string{"prompts/x.log"}, gone: []string{"prompts/x.log"}, ignored: []string{"prompts/x.log"},
			asked: [][]string{{"prompts/x.log"}}},
		{name: "a source file", made: []string{"prompts/q.md"}, asked: [][]string{{"prompts/q.md"}}, refused: "prompts/q.md"},
		{name: "a source file that is gone again", made: []string{"prompts/q.md"}, gone: []string{"prompts/q.md"},
			asked: [][]string{{"prompts/q.md"}}, refused: "prompts/q.md"},
		{name: "a source file beside an ignored one", made: []string{"prompts/q.md", "prompts/x.log"}, ignored: []string{"prompts/x.log"},
			asked: [][]string{{"prompts/q.md", "prompts/x.log"}, {"prompts/q.md"}}, refused: "prompts/q.md"},
		{name: "a new source directory holding an ignored file", made: []string{"prompts/new/q.md", "prompts/new/x.log"}, ignored: []string{"prompts/new/x.log"},
			asked:   [][]string{{"prompts/new/"}, {"prompts/new/q.md", "prompts/new/x.log"}, {"prompts/new/"}, {"prompts/new/q.md"}},
			refused: "prompts/new/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.d.Hashes = NewHashCache()
			set, facts := keyedSubject(t, f)
			dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range tt.made {
				write(t, f.d.Repo, p, "made while it ran")
			}
			var asked [][]string
			f.d.IgnoredAmong = func(paths []string) ([]string, error) {
				asked = append(asked, slices.Clone(paths))
				var out []string
				for _, p := range paths {
					if slices.Contains(tt.ignored, p) {
						out = append(out, p)
					}
				}
				return out, nil
			}
			r := newRecorder(f.d)
			if len(tt.gone) > 0 {
				if _, err := (hasher{repo: f.d.Repo, cache: r.cache}).readDir("prompts"); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range tt.gone {
				removeAll(t, f.d.Repo, p)
			}

			// Act
			ok, err := recordOne(r, outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1})

			// Assert
			if err != nil || ok != (tt.refused == "") {
				t.Fatalf("record = %v, %v, errors %q, want recorded = %v", ok, err, f.log.errs, tt.refused == "")
			}
			if !slices.EqualFunc(asked, tt.asked, slices.Equal[[]string]) {
				t.Errorf("git was asked about %q, want %q", asked, tt.asked)
			}
			for _, e := range f.log.errs {
				if tt.refused == "" || !strings.Contains(e, "its inputs changed while it ran") || !strings.Contains(e, tt.refused) || strings.Contains(e, "x.log") {
					t.Errorf("logged %q, want one refusal naming %q alone", e, tt.refused)
				}
			}
			if tt.refused != "" && len(f.log.errs) != 1 {
				t.Errorf("errors = %q, want one refusal", f.log.errs)
			}
		})
	}
}

// Generated code written while a unit ran is not what the unit was compiled
// from, though its bytes are no part of a key.
func TestTheRecorderRefusesAPassWhoseGeneratedCodeWasWrittenWhileItRan(t *testing.T) {
	tests := []struct {
		name  string
		after []string
		want  bool
	}{
		{name: "the same symbols", after: []string{"id"}, want: true},
		{name: "a field added to a symbol the unit names", after: []string{"id", "added"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			write(t, f.d.Repo, "gen/go/x/v1/x.pb.go", "package xv1\n")
			write(t, f.d.Repo, "prompts/use.go", "package use\nvar _ xv1.Outer\n")
			f.d.Bindings = mustBindings(t, bindingSet("id"))
			set, facts := keyedSubject(t, f)
			for _, tree := range []string{"gen", "prompts"} {
				if err := set.AddTree(tree); err != nil {
					t.Fatal(err)
				}
			}
			dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
			if err != nil {
				t.Fatal(err)
			}
			f.d.ReadBindings = func() (*Bindings, error) { return mustBindings(t, bindingSet(tt.after...)), nil }

			// Act
			ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

			// Assert
			if err != nil || ok != tt.want {
				t.Fatalf("record = %v, %v, want recorded = %v", ok, err, tt.want)
			}
		})
	}
}

func TestAPassWhoseGeneratedCodeCanNoLongerBeReadIsNotRecorded(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "gen/go/x/v1/x.pb.go", "package xv1\n")
	f.d.Bindings = mustBindings(t, bindingSet("id"))
	set, facts := keyedSubject(t, f)
	if err := set.AddTree("gen"); err != nil {
		t.Fatal(err)
	}
	dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
	if err != nil {
		t.Fatal(err)
	}
	f.d.ReadBindings = func() (*Bindings, error) {
		b := mustBindings(t, bindingSet("id"))
		b.unreadable = map[string]error{"gen/go/x/v1/x.pb.go": errors.New("it holds no raw descriptor")}
		return b, nil
	}

	// Act
	ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

	// Assert
	if err != nil || ok {
		t.Fatalf("record = %v, %v, want no record and no failure of the run", ok, err)
	}
}

func TestTheRecorderFails(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		want  string
	}{
		{"an unreadable HEAD", func(t *testing.T, f *fixture) {
			f.d.Head = func() (string, string, bool, error) { return "", "", false, errors.New("no git") }
		}, "reuse: read the checkout's HEAD: no git"},
		{"a store that cannot be written", func(t *testing.T, f *fixture) {
			f.d.Store.Dir = filepath.Join(f.d.Repo, "prompts", "p.md")
		}, "reuse: create "},
		{"no way to read what git ignores now", func(t *testing.T, f *fixture) {
			f.d.ListIgnored = nil
		}, "no ListIgnored to read what git ignores now"},
		{"what git ignores now cannot be read", func(t *testing.T, f *fixture) {
			f.d.ListIgnored = func() (Ignored, error) { return nil, errors.New("ls-files failed") }
		}, "reuse: re-key subject after its run: ls-files failed"},
		{"no way to read the generated code now", func(t *testing.T, f *fixture) {
			f.d.ReadBindings = nil
		}, "no ReadBindings to read the generated protobuf code by"},
		{"no way to judge a path that appeared", func(t *testing.T, f *fixture) {
			write(t, f.d.Repo, "prompts/q.md", "new")
			f.d.IgnoredAmong = nil
		}, "reuse: record the run: no IgnoredAmong"},
		{"a path that appeared cannot be judged", func(t *testing.T, f *fixture) {
			write(t, f.d.Repo, "prompts/q.md", "new")
			f.d.IgnoredAmong = func([]string) ([]string, error) { return nil, errors.New("check-ignore failed") }
		}, "while it ran: check-ignore failed"},
		{"the generated code cannot be read now", func(t *testing.T, f *fixture) {
			f.d.ReadBindings = func() (*Bindings, error) { return nil, errors.New("no raw descriptor") }
		}, "reuse: re-key subject after its run: no raw descriptor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			set, facts := keyedSubject(t, f)
			dec, err := decideKeyed(f.d, "subject", set, facts, NoReuse)
			if err != nil {
				t.Fatal(err)
			}
			tt.setup(t, &f)

			// Act
			ok, err := recordOne(newRecorder(f.d), outcomeRecord{name: "subject", label: "the subject", set: set, facts: facts, key: dec.Key, units: 1, failed: false})

			// Assert
			if ok || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("record = %v, %v; want %q", ok, err, tt.want)
			}
		})
	}
}

// TestEveryUnitKindIsDecidedAndRecordedAlike pins that a whole-suite unit
// and a package unit are decided and recorded through the one shape
// (decideKeyed, recorder): a site that keyed, looked up or recorded on its own
// would answer differently here.
func TestEveryUnitKindIsDecidedAndRecordedAlike(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "bin/lib-x.sh", "x() { :; }")
	harness := f.decide(t, Reusing, harnessSuite, harnessUnits())
	lock := f.decide(t, Reusing, lockSuite, lockUnits())
	f.record(t, Reusing, run.Passed, harness, lock)
	write(t, f.d.Repo, "bin/lib-x.sh", "x() { true; }")
	write(t, f.d.Repo, "prompts/p.md", "changed")

	// Act
	harnessAfter := f.decide(t, Reusing, harnessSuite, harnessUnits())
	lockAfter := f.decide(t, Reusing, lockSuite, lockUnits())

	// Assert
	whole, pkg := harness.Units[0], lock.Units[0]
	if whole.Why.Kind != WhyNeverRecorded || pkg.Why.Kind != WhyNeverRecorded {
		t.Fatalf("first reasons %s and %s, want both never recorded", whole.Why, pkg.Why)
	}
	for _, u := range []UnitVerdict{whole, pkg} {
		if filepath.Dir(u.Profile) != f.d.ProfileDir || filepath.Base(u.Profile) != u.RecordName()+".sb" {
			t.Fatalf("profile %s, want <record name>.sb in the profile directory", u.Profile)
		}
	}
	if harnessAfter.Units[0].Why.Kind != WhyInputsChanged || lockAfter.Units[0].Why.Kind != WhyInputsChanged {
		t.Fatalf("reasons after the change %s and %s, want both inputs changed", harnessAfter.Units[0].Why, lockAfter.Units[0].Why)
	}
	s, _, _ := f.d.Store.Newest(whole.RecordName())
	p, _, _ := f.d.Store.Newest(pkg.RecordName())
	if s.Branch != p.Branch || s.Commit != p.Commit || s.Checkout != p.Checkout || !s.PassedAt.Equal(p.PassedAt) {
		t.Fatalf("records %+v and %+v name different runs", s, p)
	}
}

func TestConfinedRefusal(t *testing.T) {
	tests := []struct {
		name  string
		field string
	}{
		{name: "a suite's declaration", field: "Reuse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := confinedRefusal(tt.field)

			// Assert
			for _, want := range []string{
				`"operation not permitted"`,
				"a listing of a checkout directory that comes back empty",
				"is a read its " + tt.field + " does not declare",
			} {
				if !strings.Contains(got, want) {
					t.Fatalf("confinedRefusal(%q) = %q, want it to say %q", tt.field, got, want)
				}
			}
		})
	}
}

// TestAFailedUnitIsToldItsConfinedRefusal pins that the record of a failed
// confined unit tells its hint through confinedRefusal, so a hand-rolled hint
// fails here.
func TestAFailedUnitIsToldItsConfinedRefusal(t *testing.T) {
	// Arrange
	f := newFixture(t)
	v := f.decide(t, Reusing, lockSuite, lockUnits())
	want := confinedRefusal("Reuse")

	// Act
	f.record(t, Reusing, run.Failed, v)

	// Assert
	if !slices.ContainsFunc(f.log.info, func(l string) bool { return strings.Contains(l, want) }) {
		t.Fatalf("info = %q, want a line carrying %q", f.log.info, want)
	}
}

func TestPassedClause(t *testing.T) {
	key := Key{Digest: "4ad2933f8e55" + strings.Repeat("0", 52)}
	at := mustTime(t, "2026-11-10 09:30")
	tests := []struct {
		name string
		rec  Record
		want string
	}{
		{name: "a clean checkout names its commit", rec: Record{PassedAt: at, Branch: "master", Commit: "0123456789abcdef"},
			want: "inputs 4ad2933f8e55, passed 2026-11-10 09:30 on master 0123456789"},
		{name: "a dirty checkout never claims its commit", rec: Record{PassedAt: at, Branch: "master", Commit: "0123456789abcdef", Dirty: true},
			want: "inputs 4ad2933f8e55, passed 2026-11-10 09:30 on " + Source(Record{Branch: "master", Commit: "0123456789abcdef", Dirty: true})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := passedClause(key, tt.rec)

			// Assert
			if got != tt.want {
				t.Fatalf("passedClause = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReusedOnes(t *testing.T) {
	type verdict struct {
		name   string
		reused bool
	}
	tests := []struct {
		name     string
		verdicts []verdict
		want     []string
	}{
		{name: "none reused", verdicts: []verdict{{"a", false}, {"b", false}}, want: nil},
		{name: "the reused ones, in order", verdicts: []verdict{{"a", true}, {"b", false}, {"c", true}}, want: []string{"a", "c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := reusedOnes(tt.verdicts, func(v verdict) (string, bool) { return v.name, v.reused })

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("reusedOnes = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAWhollyReusedSuiteIsReportedThroughThePassedClause pins that the
// reused line says its reuse through passedClause, so a hand-written clause
// fails here.
func TestAWhollyReusedSuiteIsReportedThroughThePassedClause(t *testing.T) {
	// Arrange
	rec := Record{PassedAt: mustTime(t, "2026-11-10 09:30"), Branch: "master", Commit: "0123456789abcdef"}
	v := SuiteVerdict{SuiteUnits: SuiteUnits{Suite: lockSuite}, Units: []UnitVerdict{
		{Unit: Unit{Suite: "lock", Name: "."}, Keyed: true, Key: Key{Digest: strings.Repeat("1", 64)}, Reused: &rec},
	}}
	want := passedClause(v.CombinedKey(), rec)
	log := &logLines{}

	// Act
	Report(log, v)

	// Assert
	if len(log.info) == 0 || !strings.Contains(log.info[0], "("+want+")") {
		t.Fatalf("info = %q, want the reuse said through %q", log.info, want)
	}
}

// mustTime parses a local "2006-01-02 15:04" time.
func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// manyOutcomes are n subjects, each reading a file of its own beside the
// shared prompts/, keyed as they stand.
func manyOutcomes(t *testing.T, f fixture, n int) []outcomeRecord {
	t.Helper()
	var out []outcomeRecord
	for i := range n {
		name := fmt.Sprintf("s%02d", i)
		write(t, f.d.Repo, "own/"+name, "own")
		set := setOf(t, []string{"own/" + name}, nil, nil, []string{"prompts"}, nil)
		key, err := ComputeKey(f.d.Repo, set, Facts{Suite: name})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, outcomeRecord{name: name, label: name, set: set, facts: Facts{Suite: name}, key: key, units: 1})
	}
	return out
}

func TestRecordStoresEveryOutcomeAndReportsTheMovedInOrder(t *testing.T) {
	// Arrange: more subjects than are re-keyed at once, three of them moved.
	f := newFixture(t)
	outcomes := manyOutcomes(t, f, 3*recordWidth)
	moved := []int{1, 9, 20}
	for _, i := range moved {
		write(t, f.d.Repo, "own/"+outcomes[i].name, "edited")
	}

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for i, o := range outcomes {
		_, stored, err := f.d.Store.Lookup(o.name, o.key.Digest)
		if err != nil {
			t.Fatal(err)
		}
		if want := !slices.Contains(moved, i); recorded[i] != want || stored != want {
			t.Errorf("%s: recorded %v, stored %v, want both %v", o.name, recorded[i], stored, want)
		}
		if slices.Contains(moved, i) {
			said = append(said, o.name+": not recorded, its inputs changed while it ran: own/"+o.name)
		}
	}
	if !slices.Equal(f.log.errs, said) {
		t.Fatalf("errors = %q, want %q", f.log.errs, said)
	}
}

func TestAFailedRekeyEndsTheRecordingAtItsPlace(t *testing.T) {
	// Arrange
	f := newFixture(t)
	outcomes := manyOutcomes(t, f, 3)
	chmod(t, f.d.Repo, "own/s01", 0o000)

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "re-key s01 after its run") {
		t.Fatalf("err = %v, want s01's refused read", err)
	}
	if !slices.Equal(recorded, []bool{true, false, false}) {
		t.Fatalf("recorded = %v, want only what came before the failure", recorded)
	}
	if _, stored, err := f.d.Store.Last("s02"); err != nil || stored {
		t.Fatalf("s02 has a last outcome (%v, %v) though the recording had ended", stored, err)
	}
}

func TestARecordThatCannotBeWrittenKeepsNoOtherFromBeingWritten(t *testing.T) {
	// Arrange: more subjects than are stored at once, a file standing where two
	// of the first ones' record directories go.
	f := newFixture(t)
	outcomes := manyOutcomes(t, f, 3*recordWidth)
	blocked := []int{1, 4}
	for _, i := range blocked {
		if err := os.WriteFile(filepath.Join(f.d.Store.Dir, outcomes[i].name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	for _, i := range blocked {
		if err == nil || !strings.Contains(err.Error(), outcomes[i].name) {
			t.Errorf("err = %v, want it to name %s's failed write", err, outcomes[i].name)
		}
	}
	for i, o := range outcomes {
		if want := !slices.Contains(blocked, i); recorded[i] != want {
			t.Errorf("%s: recorded %v, want %v", o.name, recorded[i], want)
		}
		if !recorded[i] {
			continue
		}
		if _, stored, err := f.d.Store.Lookup(o.name, o.key.Digest); err != nil || !stored {
			t.Errorf("%s: stored %v (%v), want its pass", o.name, stored, err)
		}
	}
}

func TestAFailedRekeyAndAnUnreadableHeadAreBothReported(t *testing.T) {
	// Arrange: s00 is to be stored, so HEAD is read, and s01 cannot be re-keyed.
	f := newFixture(t)
	outcomes := manyOutcomes(t, f, 2)
	chmod(t, f.d.Repo, "own/s01", 0o000)
	f.d.Head = func() (string, string, bool, error) { return "", "", false, errors.New("no git") }

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	if err == nil {
		t.Fatal("err = nil, want both failures")
	}
	for _, want := range []string{"read the checkout's HEAD: no git", "re-key s01 after its run"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to say %q", err, want)
		}
	}
	if !slices.Equal(recorded, []bool{false, false}) {
		t.Fatalf("recorded = %v, want nothing", recorded)
	}
}

func TestAFailedRekeyHidesNoFailedWrite(t *testing.T) {
	// Arrange: s00 cannot be written, s01 and s02 cannot be re-keyed.
	f := newFixture(t)
	outcomes := manyOutcomes(t, f, 3)
	if err := os.WriteFile(filepath.Join(f.d.Store.Dir, "s00"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	chmod(t, f.d.Repo, "own/s01", 0o000)
	chmod(t, f.d.Repo, "own/s02", 0o000)

	// Act
	recorded, err := newRecorder(f.d).record(outcomes)

	// Assert
	if err == nil {
		t.Fatal("err = nil, want all three failures")
	}
	for _, want := range []string{"s00", "re-key s01 after its run", "re-key s02 after its run"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to say %q", err, want)
		}
	}
	if !slices.Equal(recorded, []bool{false, false, false}) {
		t.Fatalf("recorded = %v, want nothing", recorded)
	}
}

func TestSideBySideRunsEveryIndexOnceWithinItsWidth(t *testing.T) {
	tests := []struct{ width, n int }{{width: 3, n: 10}, {width: 8, n: 2}, {width: 1, n: 4}, {width: 4, n: 0}}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d of %d", tt.width, tt.n), func(t *testing.T) {
			// Arrange: every worker the width allows must be under way at once
			// before any returns.
			var mu sync.Mutex
			under, most := 0, 0
			calls := make([]int, tt.n)
			full := make(chan struct{})
			want := min(tt.width, tt.n)

			// Act
			SideBySide(tt.width, tt.n, func(i int) {
				mu.Lock()
				calls[i]++
				under++
				if under > most {
					most = under
					if most == want {
						close(full)
					}
				}
				mu.Unlock()
				<-full
				mu.Lock()
				under--
				mu.Unlock()
			})

			// Assert
			if most != want {
				t.Errorf("%d ran at once, want %d", most, want)
			}
			for i, c := range calls {
				if c != 1 {
					t.Errorf("index %d ran %d times, want once", i, c)
				}
			}
		})
	}
}
