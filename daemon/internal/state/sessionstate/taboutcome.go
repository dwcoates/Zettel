package sessionstate

import "fmt"

// TabOutcome is how a merge round's tab closed (TabInterval.Outcome). The zero
// value is a round still running.
//
// IT IS A CLOSED SET, AND EACH OUTCOME SAYS ITSELF WHETHER ITS ROUND
// SUCCEEDED. Its fields are unexported, so no other package can write an
// outcome that is not declared here, and one declared here is drawn by every
// view of the merge from Succeeded, with no list of its own to fall behind
// (2026-12-26: a broken gate closed its tab "gate_broken", a word the merge's
// view did not list, and the roster was told nothing of a queue of 40 merges).
type TabOutcome struct {
	word      string
	succeeded bool
}

var (
	// TabOutcomeSucceeded is a round that did its work.
	TabOutcomeSucceeded = TabOutcome{word: "succeeded", succeeded: true}
	// TabOutcomeFailed is a round that ended without doing it.
	TabOutcomeFailed = TabOutcome{word: "failed"}
	// TabOutcomeRestarted is a round a later step cut before it settled
	// (wsm's RecordTabInterval).
	TabOutcomeRestarted = TabOutcome{word: "restarted"}
	// TabOutcomeAbandoned is a round whose merge was given up under it.
	TabOutcomeAbandoned = TabOutcome{word: "abandoned"}
	// TabOutcomeGateBroken is a tests round whose gate itself could not be
	// read as passed or failed, which is no verdict on the branch.
	TabOutcomeGateBroken = TabOutcome{word: "gate_broken"}
)

// TabOutcomes is every outcome a round closes with.
func TabOutcomes() []TabOutcome {
	return []TabOutcome{TabOutcomeSucceeded, TabOutcomeFailed, TabOutcomeRestarted, TabOutcomeAbandoned, TabOutcomeGateBroken}
}

// retiredPassed is a word no build writes any more: the handover probe's
// corpus closed a round with it until 2026-12-26 (wsm's corpusMergeRows), and
// a build reads every row an earlier one wrote. It reads as a success.
const retiredPassed = "passed"

// ParseTabOutcome reads the stored word of a closed round's outcome. A word
// outside the set is an error, the empty one included.
func ParseTabOutcome(word string) (TabOutcome, error) {
	if word == retiredPassed {
		return TabOutcomeSucceeded, nil
	}
	for _, o := range TabOutcomes() {
		if o.word == word {
			return o, nil
		}
	}
	return TabOutcome{}, fmt.Errorf("%q is no outcome a merge round closes with", word)
}

// String is the outcome's stored word, empty for a round still running.
func (o TabOutcome) String() string { return o.word }

// IsZero reports whether the round still runs.
func (o TabOutcome) IsZero() bool { return o == TabOutcome{} }

// Succeeded reports whether the round did its work.
func (o TabOutcome) Succeeded() bool { return o.succeeded }
