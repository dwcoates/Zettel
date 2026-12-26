package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

var raceTest = RaceFindingRef{Suite: "e2e", Test: "TestLanding"}

// failedIn is LANDING's gate failure under DIGEST in MERGE at AT.
func failedIn(merge, digest string, at time.Time) GateTestFailure {
	return GateTestFailure{Ref: raceTest, InputsDigest: digest, Merge: merge, GateBegunAt: at, Failure: "boom in " + merge, Artifacts: "/archive/" + merge}
}

// recordFailures records FAILURES in REPO, failing the test on an error.
func recordFailures(t *testing.T, s *store, repo RepoKey, failures ...GateTestFailure) {
	t.Helper()
	if err := s.RecordGateFailures(context.Background(), repo, failures); err != nil {
		t.Fatalf("RecordGateFailures: %v", err)
	}
}

// promote passes LANDING under DIGEST in REPO, answering its promotions.
func promote(t *testing.T, s *store, repo RepoKey, digest string) []Promotion {
	t.Helper()
	got, err := s.PromoteRaces(context.Background(), repo, []TestPass{{Ref: raceTest, InputsDigest: digest}})
	if err != nil {
		t.Fatalf("PromoteRaces: %v", err)
	}
	return got.Promoted
}

func TestAPassThatMatchesNoCandidateOfItsTestIsAnsweredUnmatched(t *testing.T) {
	other := RaceFindingRef{Suite: "daemon", Test: "TestOther"}
	tests := []struct {
		name          string
		failures      []GateTestFailure
		passDigest    string
		wantUnmatched []UnmatchedPass
	}{
		{name: "candidates under other digests answer the pass with their digests and merges",
			failures:   []GateTestFailure{failedIn("merge-b", "d2", instant), failedIn("merge-a", "d1", instant), failedIn("merge-c", "d1", instant)},
			passDigest: "d3",
			wantUnmatched: []UnmatchedPass{{Pass: TestPass{Ref: raceTest, InputsDigest: "d3"},
				CandidateDigests: []string{"d1", "d2"}, Merges: []string{"merge-a", "merge-b", "merge-c"}}}},
		{name: "a pass that promotes is not unmatched",
			failures: []GateTestFailure{failedIn("merge-a", "d1", instant), failedIn("merge-b", "d2", instant)}, passDigest: "d1"},
		{name: "a test with no candidate is not unmatched", passDigest: "d1"},
		{name: "another test's candidate leaves the pass alone",
			failures: []GateTestFailure{{Ref: other, InputsDigest: "d1", Merge: "merge-a", GateBegunAt: instant}}, passDigest: "d2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			if len(tt.failures) > 0 {
				recordFailures(t, s, repo, tt.failures...)
			}

			// Act
			got, err := s.PromoteRaces(context.Background(), repo, []TestPass{{Ref: raceTest, InputsDigest: tt.passDigest}})

			// Assert
			if err != nil {
				t.Fatalf("PromoteRaces: %v", err)
			}
			if !slices.EqualFunc(got.Unmatched, tt.wantUnmatched, func(a, b UnmatchedPass) bool {
				return a.Pass == b.Pass && slices.Equal(a.CandidateDigests, b.CandidateDigests) && slices.Equal(a.Merges, b.Merges)
			}) {
				t.Fatalf("Unmatched = %+v, want %+v", got.Unmatched, tt.wantUnmatched)
			}
		})
	}
}

func TestUnpromotedGateFailuresAnswersTheMergesFailuresNoPassPromoted(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, s *store, repo RepoKey)
		want    []RaceFindingRef
	}{
		{name: "a failure still a candidate is unpromoted",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			},
			want: []RaceFindingRef{raceTest}},
		{name: "a failure a pass promoted is not",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
				promote(t, s, repo, "d1")
			}},
		{name: "another merge's candidate under the same digest leaves this merge's failure promoted",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
				promote(t, s, repo, "d1")
				recordFailures(t, s, repo, failedIn("merge-b", "d1", instant))
			}},
		{name: "a failure never recorded is unpromoted",
			arrange: func(*testing.T, *store, RepoKey) {}, want: []RaceFindingRef{raceTest}},
		{name: "a finding promoted from another merge leaves this merge's failure unpromoted",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-b", "d1", instant))
				promote(t, s, repo, "d1")
			},
			want: []RaceFindingRef{raceTest}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			tt.arrange(t, s, repo)

			// Act
			got, err := s.UnpromotedGateFailures(context.Background(), repo, "merge-a", []TestPass{{Ref: raceTest, InputsDigest: "d1"}})

			// Assert
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("UnpromotedGateFailures = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// raceFixed is when fixedThenFailed's fix deployed.
var raceFixed = instant.Add(2 * time.Minute)

// fixedThenFailed arranges LANDING's race found, taken on and fixed at
// raceFixed, with a failure under d2 of merge-b's gate begun at BEGUN awaiting
// a pass.
func fixedThenFailed(begun time.Time) func(t *testing.T, s *store, repo RepoKey) {
	return func(t *testing.T, s *store, repo RepoKey) {
		t.Helper()
		recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
		promote(t, s, repo, "d1")
		if err := s.TakeOnRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, instant.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.FixRaceFindings(context.Background(), repo, raceFixed); err != nil {
			t.Fatal(err)
		}
		recordFailures(t, s, repo, failedIn("merge-b", "d2", begun))
	}
}

func TestAPassUnderAFailuresDigestPromotesItToARaceFinding(t *testing.T) {
	tests := []struct {
		name         string
		arrange      func(t *testing.T, s *store, repo RepoKey)
		passDigest   string
		wantPromoted bool
		wantNew      bool
		wantReopened bool
		wantFixed    bool
		wantMerges   []string
		wantRecur    int
		wantFailure  string
	}{
		{name: "a pass under the same digest is a new finding",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			},
			passDigest: "d1", wantPromoted: true, wantNew: true, wantMerges: []string{"merge-a"}, wantRecur: 1, wantFailure: "boom in merge-a"},
		{name: "a pass under another digest promotes nothing",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			},
			passDigest: "d2"},
		{name: "a pass with no failure behind it promotes nothing",
			arrange:    func(t *testing.T, s *store, repo RepoKey) {},
			passDigest: "d1"},
		{name: "another merge's failure is a recurrence of the same finding",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
				promote(t, s, repo, "d1")
				recordFailures(t, s, repo, failedIn("merge-b", "d2", instant.Add(time.Hour)))
			},
			passDigest: "d2", wantPromoted: true, wantMerges: []string{"merge-a", "merge-b"}, wantRecur: 2, wantFailure: "boom in merge-b"},
		{name: "a gate begun after the fix deployed reopens it",
			arrange:    fixedThenFailed(instant.Add(time.Hour)),
			passDigest: "d2", wantPromoted: true, wantReopened: true, wantMerges: []string{"merge-a", "merge-b"}, wantRecur: 2, wantFailure: "boom in merge-b"},
		{name: "a gate begun before the fix deployed leaves it fixed, however late its failure is promoted",
			arrange:    fixedThenFailed(raceFixed.Add(-time.Nanosecond)),
			passDigest: "d2", wantPromoted: true, wantFixed: true, wantMerges: []string{"merge-a", "merge-b"}, wantRecur: 2, wantFailure: "boom in merge-b"},
		{name: "a gate begun as the fix's deploy did leaves it fixed",
			arrange:    fixedThenFailed(raceFixed),
			passDigest: "d2", wantPromoted: true, wantFixed: true, wantMerges: []string{"merge-a", "merge-b"}, wantRecur: 2, wantFailure: "boom in merge-b"},
		{name: "failures from both sides of the fix reopen it",
			arrange: func(t *testing.T, s *store, repo RepoKey) {
				fixedThenFailed(instant.Add(time.Second))(t, s, repo)
				recordFailures(t, s, repo, failedIn("merge-c", "d2", instant.Add(time.Hour)))
			},
			passDigest: "d2", wantPromoted: true, wantReopened: true, wantMerges: []string{"merge-a", "merge-b", "merge-c"}, wantRecur: 3, wantFailure: "boom in merge-c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			tt.arrange(t, s, repo)

			// Act
			got := promote(t, s, repo, tt.passDigest)

			// Assert
			if !tt.wantPromoted {
				if len(got) != 0 {
					t.Fatalf("promotions = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("promotions = %+v, want one", got)
			}
			p := got[0]
			if p.New != tt.wantNew || p.Reopened != tt.wantReopened {
				t.Fatalf("promotion new %v reopened %v, want %v %v", p.New, p.Reopened, tt.wantNew, tt.wantReopened)
			}
			f := p.Finding
			if !slices.Equal(f.Merges, tt.wantMerges) || f.Recurrences != tt.wantRecur || f.Failure != tt.wantFailure || f.Open() == tt.wantFixed || (f.FixedAt != nil) != tt.wantFixed {
				t.Fatalf("finding = %+v, want fixed %v and open otherwise, merges %v, %d recurrences, failure %q", f, tt.wantFixed, tt.wantMerges, tt.wantRecur, tt.wantFailure)
			}
		})
	}
}

// TestAGatesPassesAreAnsweredInTheirOrder is one gate's passes together:
// those of tests with no candidate change nothing, and the rest answer in the
// order they were given.
func TestAGatesPassesAreAnsweredInTheirOrder(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo, elsewhere := RepoKey(t.TempDir()), RepoKey(t.TempDir())
	ref := func(test string) RaceFindingRef { return RaceFindingRef{Suite: "daemon", Test: test} }
	failure := func(test, digest string) GateTestFailure {
		return GateTestFailure{Ref: ref(test), InputsDigest: digest, Merge: "merge-a", GateBegunAt: instant}
	}
	recordFailures(t, s, repo, failure("TestB", "b1"), failure("TestA", "a1"), failure("TestC", "c1"), failure("TestD", "d1"))
	recordFailures(t, s, elsewhere, failure("TestNeverFailed", "n1"))
	passes := []TestPass{
		{Ref: ref("TestNeverFailed"), InputsDigest: "n1"},
		{Ref: ref("TestD"), InputsDigest: "d2"},
		{Ref: ref("TestB"), InputsDigest: "b1"},
		{Ref: RaceFindingRef{Suite: "e2e", Test: "TestA"}, InputsDigest: "a1"},
		{Ref: ref("TestA"), InputsDigest: "a1"},
		{Ref: ref("TestC"), InputsDigest: "c2"},
	}

	// Act
	got, err := s.PromoteRaces(context.Background(), repo, passes)

	// Assert
	if err != nil {
		t.Fatalf("PromoteRaces: %v", err)
	}
	var promoted, unmatched []string
	for _, p := range got.Promoted {
		promoted = append(promoted, p.Finding.Ref.String())
	}
	for _, u := range got.Unmatched {
		unmatched = append(unmatched, u.Pass.Ref.String())
	}
	if want := []string{"daemon/TestB", "daemon/TestA"}; !slices.Equal(promoted, want) {
		t.Errorf("promoted = %v, want %v", promoted, want)
	}
	if want := []string{"daemon/TestD", "daemon/TestC"}; !slices.Equal(unmatched, want) {
		t.Errorf("unmatched = %v, want %v", unmatched, want)
	}
}

// TestOnlyAPassWhoseTestFailedInAGateGoesOn pins what keeps a gate of 95,000
// passes to one read: the passes that go on to a step are those whose test has
// a candidate in the repository.
func TestOnlyAPassWhoseTestFailedInAGateGoesOn(t *testing.T) {
	// Arrange
	candidates := []raceCandidate{{ref: raceTest, digest: "d1", merge: "merge-a"}, {ref: raceTest, digest: "d2", merge: "merge-b"}}
	other := TestPass{Ref: RaceFindingRef{Suite: "daemon", Test: "TestOther"}, InputsDigest: "d1"}
	matching, stale := passUnder("d2"), passUnder("d3")

	// Act
	steps := planRaces(candidates, []TestPass{other, stale, other, matching})

	// Assert
	var got []TestPass
	for _, step := range steps {
		got = append(got, step.pass)
	}
	if !slices.Equal(got, []TestPass{stale, matching}) {
		t.Fatalf("the passes that go on = %+v, want the two of the failed test", got)
	}
}

func TestAPromotedFailureIsForgottenAsACandidate(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
	promote(t, s, repo, "d1")

	// Act
	again := promote(t, s, repo, "d1")

	// Assert
	findings, err := s.RaceFindings(context.Background(), repo)
	if err != nil || len(findings) != 1 || findings[0].Recurrences != 1 || len(again) != 0 {
		t.Fatalf("findings = (%+v, %v), second promotions %+v; want one recurrence, a candidate promoted once", findings, err, again)
	}
}

func TestAFindingTakenOnStaysAtWorkAcrossARecurrence(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
	promote(t, s, repo, "d1")
	if err := s.TakeOnRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, instant.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	recordFailures(t, s, repo, failedIn("merge-b", "d2", instant.Add(time.Hour)))

	// Act
	got := promote(t, s, repo, "d2")

	// Assert
	if len(got) != 1 || got[0].Finding.Open() || got[0].Finding.Recurrences != 2 {
		t.Fatalf("promotions = %+v, want the finding still taken on, with its recurrence", got)
	}
}

func TestFixingRaceFindingsMarksOnlyThoseTakenOn(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	other := RaceFindingRef{Suite: "daemon", Test: "TestOther"}
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant),
		GateTestFailure{Ref: other, InputsDigest: "o1", Merge: "merge-a", GateBegunAt: instant})
	promote(t, s, repo, "d1")
	if _, err := s.PromoteRaces(context.Background(), repo, []TestPass{{Ref: other, InputsDigest: "o1"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.TakeOnRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, instant.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Act
	n, err := s.FixRaceFindings(context.Background(), repo, instant.Add(time.Hour))

	// Assert
	findings, _ := s.RaceFindings(context.Background(), repo)
	fixed := map[string]bool{}
	for _, f := range findings {
		fixed[f.Ref.String()] = f.FixedAt != nil && f.Fixes == 1
	}
	if err != nil || n != 1 || !fixed[raceTest.String()] || fixed[other.String()] {
		t.Fatalf("FixRaceFindings = (%d, %v), fixed %v; want only the taken-on finding fixed", n, err, fixed)
	}
}

func TestClosingARaceFindingMarksItFixed(t *testing.T) {
	takenOn, deployed := instant.Add(time.Minute), instant.Add(time.Hour)
	tests := []struct {
		name        string
		arrange     func(t *testing.T, s *store, repo RepoKey)
		wantTakenOn time.Time
		wantFixed   time.Time
	}{
		{name: "an open one", arrange: func(*testing.T, *store, RepoKey) {}, wantTakenOn: deployed, wantFixed: deployed},
		{name: "one a dispatch took on", arrange: func(t *testing.T, s *store, repo RepoKey) {
			if err := s.TakeOnRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, takenOn); err != nil {
				t.Fatal(err)
			}
		}, wantTakenOn: takenOn, wantFixed: deployed},
		{name: "one fixed already", arrange: func(t *testing.T, s *store, repo RepoKey) {
			if err := s.CloseRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, takenOn); err != nil {
				t.Fatal(err)
			}
		}, wantTakenOn: takenOn, wantFixed: takenOn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			promote(t, s, repo, "d1")
			tt.arrange(t, s, repo)

			// Act
			err := s.CloseRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, deployed)

			// Assert
			findings, readErr := s.RaceFindings(context.Background(), repo)
			if err != nil || readErr != nil || len(findings) != 1 {
				t.Fatalf("CloseRaceFindings = %v, findings (%+v, %v)", err, findings, readErr)
			}
			f := findings[0]
			if f.TakenOnAt == nil || !f.TakenOnAt.Equal(tt.wantTakenOn) || f.FixedAt == nil || !f.FixedAt.Equal(tt.wantFixed) || f.Fixes != 1 {
				t.Fatalf("finding %+v, want taken on at %v and fixed once at %v", f, tt.wantTakenOn, tt.wantFixed)
			}
		})
	}
}

func TestClosingAnUnknownRaceFindingWritesNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
	promote(t, s, repo, "d1")
	unknown := RaceFindingRef{Suite: "daemon", Test: "TestNobodySaw"}

	// Act
	err := s.CloseRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest, unknown}, instant.Add(time.Minute))

	// Assert
	var refused *UnknownRaceFindingError
	findings, _ := s.RaceFindings(context.Background(), repo)
	if !errors.As(err, &refused) || refused.Ref != unknown || !findings[0].Open() {
		t.Fatalf("CloseRaceFindings = %v, findings %+v; want the unknown one refused and nothing closed", err, findings)
	}
}

func TestTakingOnAnUnknownRaceFindingWritesNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
	promote(t, s, repo, "d1")
	unknown := RaceFindingRef{Suite: "daemon", Test: "TestNobodySaw"}

	// Act
	err := s.TakeOnRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest, unknown}, instant.Add(time.Minute))

	// Assert
	var refused *UnknownRaceFindingError
	findings, _ := s.RaceFindings(context.Background(), repo)
	if !errors.As(err, &refused) || refused.Ref != unknown || !findings[0].Open() {
		t.Fatalf("TakeOnRaceFindings = %v, findings %+v; want the unknown one refused and nothing taken on", err, findings)
	}
}

func TestCheckRaceFindingsNamesTheFirstUnknownOne(t *testing.T) {
	tests := []struct {
		name string
		refs []RaceFindingRef
		want *RaceFindingRef
	}{
		{name: "every finding held", refs: []RaceFindingRef{raceTest}},
		{name: "an unknown one", refs: []RaceFindingRef{raceTest, {Suite: "daemon", Test: "TestX"}}, want: &RaceFindingRef{Suite: "daemon", Test: "TestX"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			promote(t, s, repo, "d1")

			// Act
			err := s.CheckRaceFindings(context.Background(), repo, tt.refs)

			// Assert
			var refused *UnknownRaceFindingError
			if tt.want == nil && err != nil || tt.want != nil && (!errors.As(err, &refused) || refused.Ref != *tt.want) {
				t.Fatalf("CheckRaceFindings = %v, want unknown %v", err, tt.want)
			}
		})
	}
}

func TestAGateFailurePastItsKeepIsForgotten(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))

	// Act
	recordFailures(t, s, repo, failedIn("merge-b", "d2", instant.Add(GateFailureKeep+time.Hour)))

	// Assert
	if got := promote(t, s, repo, "d1"); len(got) != 0 {
		t.Fatalf("promotions = %+v, want the aged-out failure forgotten", got)
	}
}

func TestIncompleteRaceRecordsAreRefusedAtError(t *testing.T) {
	tests := []struct {
		name string
		op   string
		call func(s *store, repo RepoKey) error
	}{
		{name: "a gate failure with no digest", op: "daemon.wsm.record_gate_failures", call: func(s *store, repo RepoKey) error {
			return s.RecordGateFailures(context.Background(), repo, []GateTestFailure{{Ref: raceTest, Merge: "m", GateBegunAt: instant}})
		}},
		{name: "a gate failure with no test", op: "daemon.wsm.record_gate_failures", call: func(s *store, repo RepoKey) error {
			return s.RecordGateFailures(context.Background(), repo, []GateTestFailure{{Ref: RaceFindingRef{Suite: "e2e"}, InputsDigest: "d", Merge: "m", GateBegunAt: instant}})
		}},
		{name: "a gate failure with no merge", op: "daemon.wsm.record_gate_failures", call: func(s *store, repo RepoKey) error {
			return s.RecordGateFailures(context.Background(), repo, []GateTestFailure{{Ref: raceTest, InputsDigest: "d", GateBegunAt: instant}})
		}},
		{name: "a pass with no digest", op: "daemon.wsm.promote_races", call: func(s *store, repo RepoKey) error {
			_, err := s.PromoteRaces(context.Background(), repo, []TestPass{{Ref: raceTest}})
			return err
		}},
		{name: "a take-on naming nothing", op: "daemon.wsm.take_on_race_findings", call: func(s *store, repo RepoKey) error {
			return s.TakeOnRaceFindings(context.Background(), repo, nil, instant)
		}},
		{name: "a close naming nothing", op: "daemon.wsm.close_race_findings", call: func(s *store, repo RepoKey) error {
			return s.CloseRaceFindings(context.Background(), repo, nil, instant)
		}},
		{name: "a close with no instant", op: "daemon.wsm.close_race_findings", call: func(s *store, repo RepoKey) error {
			return s.CloseRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, time.Time{})
		}},
		{name: "a fix with no instant", op: "daemon.wsm.fix_race_findings", call: func(s *store, repo RepoKey) error {
			_, err := s.FixRaceFindings(context.Background(), repo, time.Time{})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, logs := testStore(t)
			repo := RepoKey(t.TempDir())

			// Act
			err := tt.call(s, repo)

			// Assert
			findings, _ := s.RaceFindings(context.Background(), repo)
			if err == nil || len(findings) != 0 {
				t.Fatalf("err = %v, findings %+v; want a refusal and nothing written", err, findings)
			}
			if _, ok := dlog.FindRecord(logs.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: tt.op}); !ok {
				t.Fatalf("no ERROR record under %s: %+v", tt.op, logs.Records())
			}
		})
	}
}

func TestTheRaceFindingsLayoutStartsEmpty(t *testing.T) {
	for _, table := range []string{"queue_gate_failures", "queue_race_findings", "queue_race_finding_merges"} {
		t.Run(table, func(t *testing.T) {
			// Arrange
			path := fixtureAt(t, 213)
			execRaw(t, path, `INSERT INTO merge_queue_repos (repo_key, paused) VALUES ('/repos/zettel/.git', 0)`)

			// Act
			execRaw(t, path, raceFindingsDDL)

			// Assert
			if got := rawScalar[int](t, path, "SELECT count(*) FROM "+table); got != 0 {
				t.Fatalf("%s holds %d rows, want none", table, got)
			}
		})
	}
}

// otherRaceTest is a second test, whose candidates are its own.
var otherRaceTest = RaceFindingRef{Suite: "daemon", Test: "TestOther"}

// passUnder is LANDING's pass under DIGEST.
func passUnder(digest string) TestPass { return TestPass{Ref: raceTest, InputsDigest: digest} }

// unmatchedUnder is LANDING's pass under DIGEST, unmatched among DIGESTS and
// MERGES.
func unmatchedUnder(digest string, digests, merges []string) UnmatchedPass {
	return UnmatchedPass{Pass: passUnder(digest), CandidateDigests: digests, Merges: merges}
}

func TestPassesOfOneCallAreSettledInOrder(t *testing.T) {
	twoDigests := []GateTestFailure{failedIn("merge-a", "d1", instant), failedIn("merge-b", "d2", instant.Add(time.Hour))}
	both := unmatchedUnder("d3", []string{"d1", "d2"}, []string{"merge-a", "merge-b"})
	tests := []struct {
		name     string
		failures []GateTestFailure
		passes   []TestPass
		// wantRecurrences are the promotions' tests and recurrences, in order.
		wantRecurrences []string
		wantUnmatched   []UnmatchedPass
	}{
		{name: "a pass after a match is judged against what the match left",
			failures: twoDigests, passes: []TestPass{passUnder("d1"), passUnder("d3")},
			wantRecurrences: []string{"e2e/TestLanding 1"},
			wantUnmatched:   []UnmatchedPass{unmatchedUnder("d3", []string{"d2"}, []string{"merge-b"})}},
		{name: "a pass before a match is judged against every candidate",
			failures: twoDigests, passes: []TestPass{passUnder("d3"), passUnder("d1")},
			wantRecurrences: []string{"e2e/TestLanding 1"}, wantUnmatched: []UnmatchedPass{both}},
		{name: "a pass under each digest promotes each",
			failures: twoDigests, passes: []TestPass{passUnder("d2"), passUnder("d1")},
			wantRecurrences: []string{"e2e/TestLanding 1", "e2e/TestLanding 2"}},
		{name: "a pass after its test's only candidate was promoted is nothing",
			failures: twoDigests[:1], passes: []TestPass{passUnder("d1"), passUnder("d3")},
			wantRecurrences: []string{"e2e/TestLanding 1"}},
		{name: "a matching pass repeated is unmatched among the candidates left",
			failures: twoDigests, passes: []TestPass{passUnder("d1"), passUnder("d1")},
			wantRecurrences: []string{"e2e/TestLanding 1"},
			wantUnmatched:   []UnmatchedPass{unmatchedUnder("d1", []string{"d2"}, []string{"merge-b"})}},
		{name: "a matching pass repeated with no candidate left is nothing",
			failures: twoDigests[:1], passes: []TestPass{passUnder("d1"), passUnder("d1")},
			wantRecurrences: []string{"e2e/TestLanding 1"}},
		{name: "an unmatched pass repeated is unmatched twice",
			failures: twoDigests, passes: []TestPass{passUnder("d3"), passUnder("d3")},
			wantUnmatched: []UnmatchedPass{both, both}},
		{name: "a merge that failed under two digests is named once",
			failures: []GateTestFailure{failedIn("merge-a", "d1", instant), failedIn("merge-a", "d2", instant)}, passes: []TestPass{passUnder("d3")},
			wantUnmatched: []UnmatchedPass{unmatchedUnder("d3", []string{"d1", "d2"}, []string{"merge-a"})}},
		{name: "one pass promotes every merge that failed under its digest",
			failures:        []GateTestFailure{failedIn("merge-a", "d1", instant), failedIn("merge-b", "d1", instant.Add(time.Hour))},
			passes:          []TestPass{passUnder("d1")},
			wantRecurrences: []string{"e2e/TestLanding 2"}},
		{name: "each test is judged by its own candidates, in the order of the passes",
			failures: append([]GateTestFailure{
				{Ref: otherRaceTest, InputsDigest: "o1", Merge: "merge-c", GateBegunAt: instant},
				{Ref: otherRaceTest, InputsDigest: "o2", Merge: "merge-d", GateBegunAt: instant},
			}, twoDigests...),
			passes:          []TestPass{passUnder("o1"), {Ref: otherRaceTest, InputsDigest: "o1"}, passUnder("d1"), {Ref: otherRaceTest, InputsDigest: "d1"}},
			wantRecurrences: []string{"daemon/TestOther 1", "e2e/TestLanding 1"},
			wantUnmatched: []UnmatchedPass{
				unmatchedUnder("o1", []string{"d1", "d2"}, []string{"merge-a", "merge-b"}),
				{Pass: TestPass{Ref: otherRaceTest, InputsDigest: "d1"}, CandidateDigests: []string{"o2"}, Merges: []string{"merge-d"}},
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			recordFailures(t, s, repo, tt.failures...)

			// Act
			got, err := s.PromoteRaces(context.Background(), repo, tt.passes)

			// Assert
			if err != nil {
				t.Fatalf("PromoteRaces: %v", err)
			}
			var recurrences []string
			for _, p := range got.Promoted {
				recurrences = append(recurrences, fmt.Sprintf("%s %d", p.Finding.Ref, p.Finding.Recurrences))
			}
			if !slices.Equal(recurrences, tt.wantRecurrences) {
				t.Errorf("promoted = %q, want %q", recurrences, tt.wantRecurrences)
			}
			if !reflect.DeepEqual(got.Unmatched, tt.wantUnmatched) {
				t.Errorf("Unmatched = %+v, want %+v", got.Unmatched, tt.wantUnmatched)
			}
		})
	}
}

func TestAnotherRepositorysCandidateIsNeverMatched(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	repo, foreign := RepoKey(t.TempDir()), RepoKey(t.TempDir())
	recordFailures(t, s, foreign, failedIn("merge-a", "d1", instant))

	// Act
	got, err := s.PromoteRaces(context.Background(), repo, []TestPass{passUnder("d1"), passUnder("d2")})

	// Assert
	if err != nil || len(got.Promoted) != 0 || len(got.Unmatched) != 0 {
		t.Fatalf("PromoteRaces = %+v, %v; want nothing of another repository's candidate", got, err)
	}
}

// TestOnlyAMatchOpensATransaction pins what a run's passes cost the state
// database: one operation, and no commit, unless one of them matched.
func TestOnlyAMatchOpensATransaction(t *testing.T) {
	tests := []struct {
		name       string
		passes     []TestPass
		wantOps    int
		wantCommit bool
	}{
		{name: "no pass", wantOps: 0},
		{name: "passes of tests with no candidate", passes: []TestPass{{Ref: otherRaceTest, InputsDigest: "d1"}, {Ref: otherRaceTest, InputsDigest: "d2"}}, wantOps: 1},
		{name: "passes under other digests alone", passes: []TestPass{passUnder("d2"), passUnder("d3")}, wantOps: 1},
		{name: "a pass that matches", passes: []TestPass{passUnder("d2"), passUnder("d1")}, wantOps: 2, wantCommit: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			repo := RepoKey(t.TempDir())
			recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			before, commit := s.conns.next, s.nextCommit()

			// Act
			_, err := s.PromoteRaces(context.Background(), repo, tt.passes)

			// Assert
			if err != nil {
				t.Fatalf("PromoteRaces: %v", err)
			}
			if ops := s.conns.next - before; ops != tt.wantOps {
				t.Errorf("operations on the connection = %d, want %d", ops, tt.wantOps)
			}
			committed := false
			select {
			case <-commit:
				committed = true
			default:
			}
			if committed != tt.wantCommit {
				t.Errorf("committed = %v, want %v", committed, tt.wantCommit)
			}
			if wantRecord := len(tt.passes) > 0; loggedOperation(log, "daemon.wsm.promote_races", "debug") != wantRecord {
				t.Errorf("a DEBUG record of the call = %v, want %v: %+v", !wantRecord, wantRecord, log.Records())
			}
		})
	}
}

// planAgainst plans PASSES against the candidates KEY holds now, as
// PromoteRaces does before its write.
func planAgainst(t *testing.T, s *store, key RepoKey, passes []TestPass) []raceStep {
	t.Helper()
	candidates, err := raceCandidatesIn(context.Background(), s.db(), string(key))
	if err != nil {
		t.Fatalf("raceCandidatesIn: %v", err)
	}
	return planRaces(candidates, passes)
}

// TestAPassWithNoCandidateIsNoStep pins that the write's work follows what
// matched, never how many tests the run passed.
func TestAPassWithNoCandidateIsNoStep(t *testing.T) {
	// Arrange
	candidates := []raceCandidate{{ref: raceTest, digest: "d1", merge: "merge-a"}}
	var passes []TestPass
	for i := range 100 {
		passes = append(passes, TestPass{Ref: RaceFindingRef{Suite: "daemon", Test: fmt.Sprintf("Test%d", i)}, InputsDigest: "d1"})
	}

	// Act
	steps := planRaces(candidates, append(passes, passUnder("d1")))

	// Assert
	if want := []raceStep{{pass: passUnder("d1")}}; !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps = %+v, want the match alone", steps)
	}
}

// TestACandidateRecordedAfterThePlanIsPromotedWithItsDigest pins that the write
// promotes what stands, never what was planned: it forgets every candidate
// under the digest, so one it did not promote would be lost.
func TestACandidateRecordedAfterThePlanIsPromotedWithItsDigest(t *testing.T) {
	// Arrange
	ctx := context.Background()
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
	key, err := s.normalizedRepoKey("test.key", repo, dlog.Context{})
	if err != nil {
		t.Fatal(err)
	}
	steps := planAgainst(t, s, key, []TestPass{passUnder("d1")})
	recordFailures(t, s, repo, failedIn("merge-b", "d1", instant.Add(time.Hour)))

	// Act
	got, err := s.settleRaces(ctx, "daemon.wsm.promote_races", dlog.Context{}, string(key), steps)

	// Assert
	if err != nil || len(got.Promoted) != 1 || len(got.Unmatched) != 0 {
		t.Fatalf("settleRaces = %+v, %v; want one promotion", got, err)
	}
	if f := got.Promoted[0].Finding; f.Recurrences != 2 || !slices.Equal(f.Merges, []string{"merge-a", "merge-b"}) {
		t.Fatalf("finding = %+v, want both merges' failures promoted", f)
	}
	if left, err := raceCandidatesIn(ctx, s.db(), string(key)); err != nil || len(left) != 0 {
		t.Fatalf("candidates left = %+v, %v; want none", left, err)
	}
}

// TestACandidateTakenAfterThePlanPromotesNothing pins the write's second look:
// a candidate another call promoted between the read and the transaction is not
// promoted twice, and its pass is settled by what still stands.
func TestACandidateTakenAfterThePlanPromotesNothing(t *testing.T) {
	tests := []struct {
		name          string
		failures      []GateTestFailure
		passes        []TestPass
		wantPromoted  int
		wantUnmatched []UnmatchedPass
		// wantRecurrences is LANDING's, the other call's promotion included.
		wantRecurrences int
	}{
		{name: "no candidate of its test left is nothing",
			failures: []GateTestFailure{failedIn("merge-a", "d1", instant)}, passes: []TestPass{passUnder("d1")}, wantRecurrences: 1},
		{name: "candidates left under other digests make it unmatched, in its place",
			failures:        []GateTestFailure{failedIn("merge-a", "d1", instant), failedIn("merge-b", "d2", instant)},
			passes:          []TestPass{passUnder("d1"), passUnder("d3")},
			wantRecurrences: 1,
			wantUnmatched: []UnmatchedPass{
				unmatchedUnder("d1", []string{"d2"}, []string{"merge-b"}),
				unmatchedUnder("d3", []string{"d2"}, []string{"merge-b"}),
			}},
		{name: "a later match of the same call still promotes",
			failures:     []GateTestFailure{failedIn("merge-a", "d1", instant), failedIn("merge-b", "d2", instant)},
			passes:       []TestPass{passUnder("d1"), passUnder("d2")},
			wantPromoted: 1, wantRecurrences: 2,
			wantUnmatched: []UnmatchedPass{unmatchedUnder("d1", []string{"d2"}, []string{"merge-b"})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx := context.Background()
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			recordFailures(t, s, repo, tt.failures...)
			key, err := s.normalizedRepoKey("test.key", repo, dlog.Context{})
			if err != nil {
				t.Fatal(err)
			}
			steps := planAgainst(t, s, key, tt.passes)
			if taken := promote(t, s, repo, "d1"); len(taken) != 1 {
				t.Fatalf("the other call promoted %+v, want the candidate taken", taken)
			}

			// Act
			got, err := s.settleRaces(ctx, "daemon.wsm.promote_races", dlog.Context{}, string(key), steps)

			// Assert
			if err != nil {
				t.Fatalf("settleRaces: %v", err)
			}
			if len(got.Promoted) != tt.wantPromoted || !reflect.DeepEqual(got.Unmatched, tt.wantUnmatched) {
				t.Errorf("settleRaces = %+v, want %d promoted and unmatched %+v", got, tt.wantPromoted, tt.wantUnmatched)
			}
			findings, err := s.RaceFindings(ctx, repo)
			if err != nil || len(findings) != 1 || findings[0].Recurrences != tt.wantRecurrences {
				t.Errorf("findings = %+v, %v; want one with %d recurrences", findings, err, tt.wantRecurrences)
			}
		})
	}
}

// TestAReadOnlyHandleRefusesAPromotionThatWouldMatchNothing pins that the
// refusal never depends on what the passes match.
func TestAReadOnlyHandleRefusesAPromotionThatWouldMatchNothing(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	ro, err := OpenReadOnly(context.Background(), writableStore(t), WithUnsyncedWrites(), WithLogger(log))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	// Act
	_, err = ro.PromoteRaces(context.Background(), RepoKey(t.TempDir()), []TestPass{passUnder("d1")})

	// Assert
	if !errors.Is(err, ErrReadOnly) {
		t.Fatalf("PromoteRaces on a read-only handle = %v, want ErrReadOnly", err)
	}
	if !loggedOperation(log, "daemon.wsm.promote_races", "error") {
		t.Fatalf("the read-only refusal was not logged at error: %v", log.Records())
	}
}

func TestARaceStatementThatFailsIsAnsweredAndRecorded(t *testing.T) {
	promoteOne := func(s *store, repo RepoKey) error {
		got, err := s.PromoteRaces(context.Background(), repo, []TestPass{passUnder("d1")})
		if len(got.Promoted) != 0 {
			return fmt.Errorf("promoted %+v beside its error %w", got.Promoted, err)
		}
		return err
	}
	unpromoted := func(s *store, repo RepoKey) error {
		_, err := s.UnpromotedGateFailures(context.Background(), repo, "merge-a", []TestPass{passUnder("d1")})
		return err
	}
	findings := func(s *store, repo RepoKey) error {
		_, err := s.RaceFindings(context.Background(), repo)
		return err
	}
	tests := []struct {
		name string
		// gone is the table the failing statement reads or writes.
		gone string
		op   string
		call func(s *store, repo RepoKey) error
	}{
		{name: "the candidates' read", gone: "queue_gate_failures", op: "daemon.wsm.promote_races", call: promoteOne},
		{name: "the promotion's transaction", gone: "queue_race_finding_merges", op: "daemon.wsm.promote_races", call: promoteOne},
		{name: "the unpromoted failures' candidates", gone: "queue_gate_failures", op: "daemon.wsm.unpromoted_gate_failures", call: unpromoted},
		{name: "the unpromoted failures' findings", gone: "queue_race_finding_merges", op: "daemon.wsm.unpromoted_gate_failures", call: unpromoted},
		{name: "the findings", gone: "queue_race_findings", op: "daemon.wsm.race_findings", call: findings},
		{name: "the findings' merges", gone: "queue_race_finding_merges", op: "daemon.wsm.race_findings", call: findings},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			repo := RepoKey(t.TempDir())
			recordFailures(t, s, repo, failedIn("merge-a", "d1", instant))
			if _, err := s.db().Exec(`ALTER TABLE ` + tt.gone + ` RENAME TO set_aside`); err != nil {
				t.Fatal(err)
			}

			// Act
			err := tt.call(s, repo)

			// Assert
			if err == nil || !strings.Contains(err.Error(), "no such table: "+tt.gone) {
				t.Fatalf("err = %v, want the statement's failure on %s", err, tt.gone)
			}
			if !loggedOperation(log, tt.op, "error") {
				t.Fatalf("no ERROR record under %s: %+v", tt.op, log.Records())
			}
			if _, err := s.db().Exec(`ALTER TABLE set_aside RENAME TO ` + tt.gone); err != nil {
				t.Fatal(err)
			}
			var candidates, promoted int
			if err := s.db().QueryRow(`SELECT (SELECT count(*) FROM queue_gate_failures), (SELECT count(*) FROM queue_race_findings)`).Scan(&candidates, &promoted); err != nil {
				t.Fatal(err)
			}
			if candidates != 1 || promoted != 0 {
				t.Fatalf("%d candidates and %d findings stand, want the candidate alone", candidates, promoted)
			}
		})
	}
}

func TestUnpromotedGateFailuresJudgesEachFailureByItsDigestInOrder(t *testing.T) {
	// Arrange: LANDING was promoted under d1 and still stands under d2, OTHER
	// was promoted, and the last test was never recorded.
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	never := RaceFindingRef{Suite: "daemon", Test: "TestNever"}
	recordFailures(t, s, repo, failedIn("merge-a", "d1", instant), failedIn("merge-a", "d2", instant),
		GateTestFailure{Ref: otherRaceTest, InputsDigest: "o1", Merge: "merge-a", GateBegunAt: instant})
	if _, err := s.PromoteRaces(context.Background(), repo, []TestPass{passUnder("d1"), {Ref: otherRaceTest, InputsDigest: "o1"}}); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := s.UnpromotedGateFailures(context.Background(), repo, "merge-a",
		[]TestPass{{Ref: never, InputsDigest: "n1"}, {Ref: otherRaceTest, InputsDigest: "o1"}, passUnder("d1"), passUnder("d2")})

	// Assert
	if want := []RaceFindingRef{never, raceTest}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("UnpromotedGateFailures = %v, %v; want %v", got, err, want)
	}
}

// TestRaceFindingsAnswersEachFindingWhole pins every field of the listing,
// each finding with its own merges, oldest first.
func TestRaceFindingsAnswersEachFindingWhole(t *testing.T) {
	// Arrange: OTHER was seen first, and LANDING's later merge was recorded
	// before its earlier one.
	s, _ := testStore(t)
	repo := RepoKey(t.TempDir())
	recordFailures(t, s, repo, failedIn("merge-a-late", "d1", instant.Add(2*time.Hour)), failedIn("merge-z-early", "d2", instant.Add(time.Hour)),
		GateTestFailure{Ref: otherRaceTest, InputsDigest: "o1", Merge: "merge-z-early", GateBegunAt: instant, Failure: "other", Artifacts: "/o"})
	passes := []TestPass{passUnder("d2"), passUnder("d1"), {Ref: otherRaceTest, InputsDigest: "o1"}}
	if got, err := s.PromoteRaces(context.Background(), repo, passes); err != nil || len(got.Promoted) != 3 {
		t.Fatalf("PromoteRaces = %+v, %v; want three promotions", got, err)
	}
	takenOn, fixed := instant.Add(3*time.Hour), instant.Add(4*time.Hour)
	if err := s.TakeOnRaceFindings(context.Background(), repo, []RaceFindingRef{raceTest}, takenOn); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FixRaceFindings(context.Background(), repo, fixed); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := s.RaceFindings(context.Background(), repo)

	// Assert
	takenOn, fixed = takenOn.UTC(), fixed.UTC()
	want := []RaceFinding{
		{Ref: otherRaceTest, FirstSeen: instant.UTC(), LastSeen: instant.UTC(), Recurrences: 1, Merges: []string{"merge-z-early"}, Failure: "other", Artifacts: "/o"},
		{Ref: raceTest, FirstSeen: instant.Add(time.Hour).UTC(), LastSeen: instant.Add(2 * time.Hour).UTC(), Recurrences: 2, Merges: []string{"merge-z-early", "merge-a-late"},
			Failure: "boom in merge-a-late", Artifacts: "/archive/merge-a-late", TakenOnAt: &takenOn, FixedAt: &fixed, Fixes: 1},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("RaceFindings = %+v, %v; want %+v", got, err, want)
	}
}

// countingQuerier counts the statements run through it.
type countingQuerier struct {
	sqlrows.Querier
	statements int
}

func (c *countingQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.statements++
	return c.Querier.QueryContext(ctx, query, args...)
}

// TestARaceReadsStatementsDoNotGrowWithItsRows pins that no read of the race
// tables runs a statement per row.
func TestARaceReadsStatementsDoNotGrowWithItsRows(t *testing.T) {
	const rows = 5
	tests := []struct {
		name string
		read func(ctx context.Context, q sqlrows.Querier, repo string, asked []TestPass) (int, error)
		want int
	}{
		{name: "the candidates", want: 1, read: func(ctx context.Context, q sqlrows.Querier, repo string, _ []TestPass) (int, error) {
			got, err := raceCandidatesIn(ctx, q, repo)
			return len(got), err
		}},
		{name: "the findings", want: 2, read: func(ctx context.Context, q sqlrows.Querier, repo string, _ []TestPass) (int, error) {
			got, err := raceFindingsIn(ctx, q, repo)
			return len(got), err
		}},
		{name: "the unpromoted failures", want: 2, read: func(ctx context.Context, q sqlrows.Querier, repo string, asked []TestPass) (int, error) {
			got, err := unpromotedIn(ctx, q, repo, "merge-a", asked)
			return len(got), err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: ROWS tests, each with a finding and a candidate.
			ctx := context.Background()
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			var promoted, standing []TestPass
			var failures []GateTestFailure
			for i := range rows {
				ref := RaceFindingRef{Suite: "daemon", Test: fmt.Sprintf("Test%d", i)}
				promoted = append(promoted, TestPass{Ref: ref, InputsDigest: "d1"})
				standing = append(standing, TestPass{Ref: ref, InputsDigest: "d2"})
				for _, digest := range []string{"d1", "d2"} {
					failures = append(failures, GateTestFailure{Ref: ref, InputsDigest: digest, Merge: "merge-a", GateBegunAt: instant})
				}
			}
			recordFailures(t, s, repo, failures...)
			if _, err := s.PromoteRaces(ctx, repo, promoted); err != nil {
				t.Fatal(err)
			}
			key, err := s.normalizedRepoKey("test.key", repo, dlog.Context{})
			if err != nil {
				t.Fatal(err)
			}
			q := &countingQuerier{Querier: s.db()}

			// Act
			n, err := tt.read(ctx, q, string(key), standing)

			// Assert
			if err != nil || n != rows {
				t.Fatalf("read = %d rows, %v; want %d", n, err, rows)
			}
			if q.statements != tt.want {
				t.Fatalf("statements = %d for %d rows, want %d", q.statements, rows, tt.want)
			}
		})
	}
}
