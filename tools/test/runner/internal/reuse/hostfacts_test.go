package reuse

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/command/commandtest"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/internal/run"
	"zettel/testrun/roster"
)

// factSuite is the fixture's harness suite with one host fact, whose command
// reads the variable FACT_VAR.
var factSuite = roster.Suite{Name: "harness", Kind: roster.Script, Path: "bin/test-x.sh", Reuse: &roster.Reuse{
	HostFacts: map[string][]roster.HostFact{"": {{Name: "clamp", Command: []string{"ask-clamp", "now"}, Env: []string{"FACT_VAR"}}}},
}}

// answering is a Deps.HostFact that answers what *answer holds.
func answering(answer *string) func(roster.HostFact) (string, error) {
	return func(roster.HostFact) (string, error) { return *answer, nil }
}

func TestAChangedHostFactRunsItsUnitAgain(t *testing.T) {
	tests := []struct {
		name   string
		later  string
		reused bool
	}{
		{name: "the same answer reuses the pass", later: "unclamped", reused: true},
		{name: "another answer runs it and says which fact", later: "clamped"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			answer := "unclamped"
			f.d.HostFact = answering(&answer)
			f.record(t, Reusing, run.Passed, f.decide(t, Reusing, factSuite, harnessUnits()))
			answer = tt.later

			// Act
			u := f.decide(t, Reusing, factSuite, harnessUnits()).Units[0]

			// Assert
			if (u.Reused != nil) != tt.reused {
				t.Fatalf("reused = %v, want %v", u.Reused != nil, tt.reused)
			}
			if !tt.reused && (u.Why.Kind != WhyInputsChanged || !slices.Equal(u.Why.Changed, []string{"@host clamp"})) {
				t.Fatalf("why = %+v, want the fact alone changed", u.Why)
			}
		})
	}
}

// The fact answers the same throughout: only what the roster says it asks
// changes.
func TestAUnitIsKeyedOnWhatItsHostFactsAsk(t *testing.T) {
	clamp := roster.HostFact{Name: "clamp", Command: []string{"ask-clamp", "now"}, Env: []string{"FACT_VAR", "OTHER_VAR"}}
	power := roster.HostFact{Name: "power", Command: []string{"ask-power"}}
	tests := []struct {
		name  string
		after []roster.HostFact
		moves bool
	}{
		{name: "a variable dropped", after: []roster.HostFact{{Name: clamp.Name, Command: clamp.Command, Env: []string{"FACT_VAR"}}, power}, moves: true},
		{name: "a variable added", after: []roster.HostFact{{Name: clamp.Name, Command: clamp.Command, Env: []string{"FACT_VAR", "NEW_VAR", "OTHER_VAR"}}, power}, moves: true},
		{name: "another command", after: []roster.HostFact{{Name: clamp.Name, Command: []string{"ask-clamp", "later"}, Env: clamp.Env}, power}, moves: true},
		{name: "the same facts in another order", after: []roster.HostFact{power, {Name: clamp.Name, Command: clamp.Command, Env: []string{"OTHER_VAR", "FACT_VAR"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			answer := "unclamped"
			f.d.HostFact = answering(&answer)
			asking := func(facts []roster.HostFact) roster.Suite {
				s := factSuite
				reuse := *s.Reuse
				reuse.HostFacts = map[string][]roster.HostFact{"": facts}
				s.Reuse = &reuse
				return s
			}

			// Act
			was := digests(f.decide(t, Reusing, asking([]roster.HostFact{clamp, power}), harnessUnits()))
			now := digests(f.decide(t, Reusing, asking(tt.after), harnessUnits()))

			// Assert
			if moved := was[""] != now[""]; moved != tt.moves {
				t.Fatalf("the unit's key moved = %v, want %v", moved, tt.moves)
			}
		})
	}
}

// A fact that moved between the decision and the pass is not what the pass was
// made under, so the pass is recorded under neither answer.
func TestAHostFactThatMovedWhileItsUnitRanRecordsNoPass(t *testing.T) {
	// Arrange
	f := newFixture(t)
	answer := "unclamped"
	f.d.HostFact = answering(&answer)
	v := f.decide(t, Reusing, factSuite, harnessUnits())
	answer = "clamped"

	// Act
	err := RecordOutcomes(f.d, Reusing, []SuiteVerdict{v}, outcome([]SuiteVerdict{v}, run.Passed))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, now := range []string{"unclamped", "clamped"} {
		answer = now
		if f.decide(t, Reusing, factSuite, harnessUnits()).Units[0].Reused != nil {
			t.Fatalf("the pass was recorded under %q", now)
		}
	}
}

// broken is a Deps.HostFact that never answers.
func broken(roster.HostFact) (string, error) { return "", errors.New("no python3") }

func TestAHostFactThatCannotBeReadFailsItsSuitesDecisionNamingIt(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.d.HostFact = broken
	su, err := derive(f.d, factSuite, harnessUnits(), true)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = Decide(f.d, su, Reusing, nil)

	// Assert: the type is what lets a run fail this suite alone.
	var unread *HostFactError
	if !errors.As(err, &unread) || !strings.Contains(err.Error(), `harness's host fact "clamp": no python3`) {
		t.Fatalf("err = %v, want a HostFactError naming the suite, the fact and the cause", err)
	}
}

// A fact unread after the run leaves its own unit unrecorded, says so, and
// keeps no other unit's pass from being recorded.
func TestAHostFactUnreadAfterTheRunLeavesOnlyItsUnitUnrecorded(t *testing.T) {
	// Arrange: the suite with the fact is recorded before the one without.
	f := newFixture(t)
	answer := "unclamped"
	f.d.HostFact = answering(&answer)
	facts, plain := f.decide(t, Reusing, factSuite, harnessUnits()), f.decide(t, Reusing, lockSuite, lockUnits())
	f.d.HostFact = broken

	// Act
	f.record(t, Reusing, run.Passed, facts, plain)

	// Assert
	f.d.HostFact = answering(&answer)
	if f.decide(t, Reusing, factSuite, harnessUnits()).Units[0].Reused != nil {
		t.Error("the unit whose fact could not be read again was recorded")
	}
	if !f.decide(t, Reusing, lockSuite, lockUnits()).AllReused() {
		t.Error("another suite's passes were not recorded")
	}
	if !slices.ContainsFunc(f.log.errs, func(l string) bool { return strings.Contains(l, "not recorded") && strings.Contains(l, "no python3") }) {
		t.Errorf("errors logged = %q, want the unread fact and its cause", f.log.errs)
	}
}

func TestAUnitWithNoHostFactAsksNothing(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.d.HostFact = func(fact roster.HostFact) (string, error) {
		t.Errorf("asked %q for a unit that declares no fact", fact.Name)
		return "", nil
	}

	// Act
	u := f.decide(t, Reusing, harnessSuite, harnessUnits()).Units[0]

	// Assert
	for name := range u.Key.Manifest {
		if strings.HasPrefix(name, hostEntryPrefix) {
			t.Fatalf("the key holds %s", name)
		}
	}
}

// The unit reads what its fact was asked with, so the fact's variables pass
// its confinement, which drops every variable it does not keep.
func TestConfineKeepsTheVariablesAUnitsHostFactsRead(t *testing.T) {
	// Arrange
	f := newFixture(t)
	answer := "unclamped"
	f.d.HostFact = answering(&answer)
	v := f.decide(t, Reusing, factSuite, harnessUnits())

	// Act
	got := Confine("/bin/testrun", "/repo", v, harnessUnits())

	// Assert
	args, err := confine.ParseConfine(got.Atomic[0].Argv[2:])
	if err != nil {
		t.Fatal(err)
	}
	if !args.Keep["FACT_VAR"] || !args.Keep["GOMAXPROCS"] {
		t.Fatalf("keeps %v, want the fact's FACT_VAR beside the unit's own GOMAXPROCS", args.Keep)
	}
}

func TestExecHostFactAnswersTheDigestOfWhatItsCommandPrints(t *testing.T) {
	// Arrange
	commandtest.OnPath(t, "ask-clamp", "#!/bin/sh\nprintf 'ada@example.com %s in %s\\n' \"$1\" \"$PWD\"\n")
	repo := confinetest.WriteTree(t, map[string]string{"a": ""})

	// Act
	got, err := execHostFact(repo)(factSuite.Reuse.HostFacts[""][0])

	// Assert: the text itself never leaves the call.
	sum := sha256.Sum256([]byte("ada@example.com now in " + repo + "\n"))
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("execHostFact = %q, %v, want the digest of the command's output at the repository root", got, err)
	}
}

func TestExecHostFactRefusesACommandThatAnswersNothing(t *testing.T) {
	tests := []struct{ name, script, want string }{
		{name: "it prints nothing", script: "#!/bin/sh\nexit 0\n", want: "printed nothing"},
		{name: "it prints a blank line", script: "#!/bin/sh\necho\n", want: "printed nothing"},
		{name: "it fails", script: "#!/bin/sh\necho partial\necho broke >&2\nexit 3\n", want: "broke"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			commandtest.OnPath(t, "ask-clamp", tt.script)

			// Act
			got, err := execHostFact(t.TempDir())(factSuite.Reuse.HostFacts[""][0])

			// Assert
			if got != "" || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("execHostFact = %q, %v, want an error holding %q", got, err, tt.want)
			}
		})
	}
}

// A host fact is asked as its unit runs: with the variables it declares, and
// without whatever else started the run.
func TestExecHostFactAsksInTheEnvironmentItsUnitGets(t *testing.T) {
	// Arrange
	commandtest.OnPath(t, "ask", "#!/bin/sh\necho \"${FACT_DECLARED:-unset} ${LANG:-unset}\"\n")
	t.Setenv("FACT_DECLARED", "kept")
	t.Setenv("LANG", "en_US.UTF-8")
	fact := roster.HostFact{Name: "the environment", Command: []string{"ask"}, Env: []string{"FACT_DECLARED"}}

	// Act
	got, err := execHostFact(t.TempDir())(fact)

	// Assert
	sum := sha256.Sum256([]byte("kept unset\n"))
	if want := hex.EncodeToString(sum[:]); err != nil || got != want {
		t.Fatalf("execHostFact = %q, %v, want %q, the digest of the declared variable alone", got, err, want)
	}
}
