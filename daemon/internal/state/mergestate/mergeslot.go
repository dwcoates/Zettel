package mergestate

import (
	"fmt"
)

// MergeSlot is the place a merge queue entry holds, as the roster draws it.
// A queue has TWO EXCLUSIVE SLOTS, each held by at most one merge (owner
// rulings, 2026-11-11): the HEAD, the one merge that runs the test gate and
// lands, and FIXING TESTS, the one merge fixing its failing tests out of
// line. A merge that steps aside for its tests while that slot is taken
// AWAITS it, in order, and is granted it by the holder's release. RESOLVING
// CONFLICTS is held by every merge resolving its rebase's conflicts out of
// line, all at once, and nobody awaits it (owner ruling, 2026-11-14).
//
// THE SLOT IS DERIVED, NEVER CHOSEN (mergeSlotsOf), from the entry's state,
// its aside reason and its order, and stored beside the moment the entry took
// it (MergeQueueEntry.SlotSince) in the same write that moved it there. The
// store's partial unique index (mergeQueueOneHolderDDL) refuses a second
// holder of any active slot, so a derivation that ever produced one fails
// the write that recorded it, loudly, rather than standing.
type MergeSlot int

// The merge slots. The zero value is the slot of a merge only requested, in
// nobody's line. Slot 3 is retired: it was the slot of a merge racing behind
// the head, which no queue has any more, and layout 126 restamped every row.
// Slot 7 is retired: it was a merge awaiting the resolving-conflicts slot,
// which nobody awaits any more, and layout 133 restamped every row.
const (
	// MergeSlotNone is a merge only requested: in no line.
	MergeSlotNone MergeSlot = 0
	// MergeSlotWaiting is a merge waiting its turn behind the head.
	MergeSlotWaiting MergeSlot = 1
	// MergeSlotHead is the front of the line, admitted or waiting to be: the
	// queue's testing slot.
	MergeSlotHead MergeSlot = 2
	// MergeSlotFixingTests is the merge fixing its failing tests out of line.
	MergeSlotFixingTests MergeSlot = 4
	// MergeSlotResolvingConflicts is a merge resolving its rebase's
	// conflicts out of line, beside every other merge doing so.
	MergeSlotResolvingConflicts MergeSlot = 5
	// MergeSlotAwaitingFixingTests is a merge out of line waiting for the
	// fixing-tests slot.
	MergeSlotAwaitingFixingTests MergeSlot = 6
)

// String names the slot in log records and errors.
func (s MergeSlot) String() string {
	switch s {
	case MergeSlotNone:
		return "none"
	case MergeSlotWaiting:
		return "waiting"
	case MergeSlotHead:
		return "head"
	case MergeSlotFixingTests:
		return "fixing_tests"
	case MergeSlotResolvingConflicts:
		return "resolving_conflicts"
	case MergeSlotAwaitingFixingTests:
		return "awaiting_fixing_tests"
	}
	return fmt.Sprintf("slot(%d)", int(s))
}

func (s MergeSlot) Valid() bool {
	switch s {
	case MergeSlotNone, MergeSlotWaiting, MergeSlotHead, MergeSlotFixingTests, MergeSlotResolvingConflicts,
		MergeSlotAwaitingFixingTests:
		return true
	}
	return false
}

// Active reports whether the slot is worked in: the head, fixing tests, or
// resolving conflicts. The roster draws a slot clock for each.
func (s MergeSlot) Active() bool {
	return s == MergeSlotHead || s == MergeSlotFixingTests || s == MergeSlotResolvingConflicts
}

// Exclusive reports whether at most one merge of a queue holds the slot:
// the head and fixing tests. Resolving conflicts is held by every merge
// resolving at once.
func (s MergeSlot) Exclusive() bool {
	return s == MergeSlotHead || s == MergeSlotFixingTests
}

// Awaiting reports whether the slot is a merge out of line waiting for a
// repair slot another merge holds.
func (s MergeSlot) Awaiting() bool {
	return s == MergeSlotAwaitingFixingTests
}

// MergeAside is why a remediating entry is out of line: the repair it waits
// on, and so the repair slot it holds or awaits. It is durable on the entry
// (merge_queue.aside) because the slot derivation reads it in the store's own
// transaction. The zero value is no aside: every entry not remediating.
type MergeAside int

// The asides.
const (
	// MergeAsideNone is an entry that is not remediating.
	MergeAsideNone MergeAside = 0
	// MergeAsideTests is a merge whose whole suite failed at the head: it
	// fixes its tests out of line.
	MergeAsideTests MergeAside = 1
	// MergeAsideConflicts is a merge whose rebase conflicted at the head: its
	// session resolves the conflicts out of line.
	MergeAsideConflicts MergeAside = 2
	// MergeAsideWaitingConflicts is a merge waiting in line whose background
	// rebase met a conflict: it holds no lease and no progress record, and the
	// holder of the resolving-conflicts slot runs its resolving rebase.
	MergeAsideWaitingConflicts MergeAside = 3
)

// String names the aside in log records and errors.
func (a MergeAside) String() string {
	switch a {
	case MergeAsideNone:
		return "none"
	case MergeAsideTests:
		return "tests"
	case MergeAsideConflicts:
		return "conflicts"
	case MergeAsideWaitingConflicts:
		return "waiting_conflicts"
	}
	return fmt.Sprintf("aside(%d)", int(a))
}

func (a MergeAside) Valid() bool { return a >= MergeAsideNone && a <= MergeAsideWaitingConflicts }

// Slots answers the repair slot a remediating entry of this aside holds, and
// the one it awaits while another holds that: MergeSlotNone for a repair any
// number of merges work at once (resolving conflicts), which nobody awaits.
func (a MergeAside) Slots() (holds, awaits MergeSlot, err error) {
	switch a {
	case MergeAsideTests:
		return MergeSlotFixingTests, MergeSlotAwaitingFixingTests, nil
	case MergeAsideConflicts, MergeAsideWaitingConflicts:
		return MergeSlotResolvingConflicts, MergeSlotNone, nil
	}
	return 0, 0, fmt.Errorf("wsm: a remediating merge queue entry carries the aside %s, which names no repair slot", a)
}
