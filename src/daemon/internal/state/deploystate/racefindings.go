package deploystate

import (
	"fmt"
	"time"
)

// GateFailureKeep is how long a gate's failure waits for a pass under its
// digest before it is forgotten: a digest no run reaches again in a month
// belongs to a tree nobody tests any more.
const GateFailureKeep = 30 * 24 * time.Hour

// RaceFindingRef names one race finding of a repository: its test, in the
// suite that ran it (zettel.v1.QueueRaceFindingRef).
type RaceFindingRef struct {
	Suite string
	Test  string
}

// String names the finding as briefs and records do: "suite/test".
func (r RaceFindingRef) String() string { return r.Suite + "/" + r.Test }

// GateTestFailure is one test that failed in a merge gate, under the digest
// of the inputs it read.
type GateTestFailure struct {
	Ref          RaceFindingRef
	InputsDigest string
	// Merge is the merge's name, as the queue lists it.
	Merge string
	// GateBegunAt is when the gate it failed in began. A failure is dated by
	// its gate's start, never its end: the code the gate ran is no newer, so
	// a fix deployed since is one the failure says nothing of.
	GateBegunAt time.Time
	// Failure is the failure's text: the end of its unit's output.
	Failure string
	// Artifacts is where the run's archive and preserved artifacts are.
	Artifacts string
}

// TestPass is one test that passed, under the digest of the inputs it read.
type TestPass struct {
	Ref          RaceFindingRef
	InputsDigest string
}

// RaceFinding is one test's race, as the repository keeps it.
type RaceFinding struct {
	Ref RaceFindingRef
	// FirstSeen and LastSeen are when its first and latest failing gate
	// began.
	FirstSeen, LastSeen time.Time
	// Recurrences is how many gate failures were promoted to it.
	Recurrences int
	// Merges is every merge it failed in, oldest first.
	Merges []string
	// Failure and Artifacts are its latest recurrence's.
	Failure, Artifacts string
	// TakenOnAt is when a dispatch took it on, nil while it is open.
	TakenOnAt *time.Time
	// FixedAt is when the fix's deploy marked it fixed, nil until then.
	FixedAt *time.Time
	// Fixes is how many fixes of it deployed.
	Fixes int
}

// Open reports whether the finding waits for a dispatch: never taken on, or
// failed again in a gate begun after its fix.
func (f RaceFinding) Open() bool { return f.TakenOnAt == nil }

// Promotion is a race finding a pass just made or updated.
type Promotion struct {
	Finding RaceFinding
	// New is a finding the repository did not hold before.
	New bool
	// Reopened is a finding a gate begun after its fix's deploy failed: the
	// fix did not end it.
	Reopened bool
}

// UnmatchedPass is a pass that promoted nothing while candidates of its test
// stand under other digests: the test failed in a gate on inputs this pass
// did not run, so no race is proven, and the mismatch is what to look at
// when a race a rerun proved goes unrecorded.
type UnmatchedPass struct {
	Pass TestPass
	// CandidateDigests are the digests its test's candidates failed under,
	// sorted.
	CandidateDigests []string
	// Merges are the merges those candidates failed in, sorted.
	Merges []string
}

// RacePromotions is what one PromoteRaces did.
type RacePromotions struct {
	// Promoted are the findings the passes made or updated, in the order of
	// the passes.
	Promoted []Promotion
	// Unmatched are the passes that matched no candidate of their test,
	// in the order of the passes.
	Unmatched []UnmatchedPass
}

// UnknownRaceFindingError is a reference to a race finding the repository
// does not hold.
type UnknownRaceFindingError struct{ Ref RaceFindingRef }

func (e *UnknownRaceFindingError) Error() string {
	return fmt.Sprintf("wsm: the repository holds no race finding %s", e.Ref)
}
