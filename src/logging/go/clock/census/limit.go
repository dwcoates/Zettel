package census

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// THE RULE OF UNIT TESTS: a passing one sits through no one-shot wait of Limit
// or more. The test runner asks it of every unit of a package whose tests run
// no other program of ours (run.Spec.UnitTier), and a unit it refuses failed.
//
// It lives beside the record it judges because only a process that links this
// package writes one, so a changed limit or excuse judges again exactly the
// units it could judge otherwise.

// Limit is the shortest one-shot wait a unit test may not sit through. Measured
// 2026-12-26 over the week before: the waits that ran out at only three sites
// added up to this much in a unit of unit tests, and all three were removed.
const Limit = time.Second

// limitDoc says how a wait is removed.
const limitDoc = "docs/optimization/WAITS.md"

// Excuse is why unit tests may sit through a wait of Limit or more.
type Excuse struct {
	// File holds the function that arms the wait, from the repository's root.
	File string
	Why  string
}

// Excused are the waits of Limit or more that unit tests may sit through, by
// site as the census names it. src/daemon/reposcans' TestEveryExcusedWaitIsArmed
// refuses an entry whose function is gone or arms no wait any more.
var Excused = map[string]Excuse{}

// Refuse is why a passing unit of unit tests fails by its census, or nil.
func Refuse(counts []Count) error { return refuse(counts, Excused) }

func refuse(counts []Count, excused map[string]Excuse) error {
	var over []string
	for _, c := range counts {
		if _, ok := excused[c.Site]; !ok && c.Longest >= Limit && c.Kind.ranOut() {
			over = append(over, fmt.Sprintf("%s (%s) at %s", c.Longest.Round(time.Millisecond), c.Kind, c.Site))
		}
	}
	if len(over) == 0 {
		return nil
	}
	slices.Sort(over)
	return fmt.Errorf("a unit test may sit through no wait of %s or more, and this unit's ran out: %s. End each on its event, or let the test move its clock (%s)", Limit, strings.Join(over, "; "), limitDoc)
}

// ranOut is whether a fire of the kind says that somebody sat through a wait: a
// tick is work on a schedule, and an After fires though nobody waits any more.
func (k Kind) ranOut() bool { return k != Ticker && k != After }
