package mergeapi

import (
	"fmt"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// MergeMode is how a merge in line was asked for, as the merge-queue skill
// names its modes.
type MergeMode int

// The modes. The zero value is no mode.
const (
	// MergeModeOneShot is a workspace's own branch merged in place, closing
	// the workspace once it lands.
	MergeModeOneShot MergeMode = iota + 1
	// MergeModeInPlace is any other merge run in the workspace that asked,
	// which stays open once it lands.
	MergeModeInPlace
)

// String names the mode as a notice states it.
func (m MergeMode) String() string {
	switch m {
	case MergeModeOneShot:
		return "one-shot"
	case MergeModeInPlace:
		return "in place"
	}
	return fmt.Sprintf("MergeMode(%d)", int(m))
}

// QueueMember is one merge in line.
type QueueMember struct {
	// Workspace is the workspace the merge runs in: the merge workspace of an
	// async merge.
	Workspace ids.WorkspaceID
	// Name is that workspace's name.
	Name string
	// Branch is the branch the merge lands.
	Branch string
	// Mode is how the merge was asked for.
	Mode MergeMode
	// Started reports whether the merge is being worked on: admitted, and
	// not back from a repair out of line waiting to be taken up
	// (backInLine). Only a started merge carries a step.
	Started bool
	// Front reports that the merge asked to be put at the front of its queue.
	Front bool
	// Step is a started merge's step, empty while it waits and before its
	// first step is published.
	Step MergeStep
	// Repair is the repair slot a merge out of line holds or awaits, the
	// store's stamped slot as every surface draws it; RepairNone for every
	// merge in line.
	Repair RepairSlot
	// Elsewhere is why the merge waits when another daemon serves a workspace
	// it touches, nil when it waits for no such workspace. Only Status fills
	// it: a change notice tells the queue's changes, and this is none.
	Elsewhere *WaitElsewhere
}

// RepairSlot is the repair slot a merge out of line holds or awaits: the
// store's stamped slot (mergestate.MergeSlot) as every surface reads it.
type RepairSlot int

// The repair slots.
const (
	// RepairNone is a merge in line.
	RepairNone RepairSlot = iota
	// RepairFixingTests holds the fixing-tests slot.
	RepairFixingTests
	// RepairResolvingConflicts resolves its rebase's conflicts, beside every
	// other merge doing so.
	RepairResolvingConflicts
	// RepairAwaitingFixingTests awaits the fixing-tests slot.
	RepairAwaitingFixingTests
)

// String names the repair in log records.
func (r RepairSlot) String() string {
	switch r {
	case RepairNone:
		return "none"
	case RepairFixingTests:
		return "fixing_tests"
	case RepairResolvingConflicts:
		return "resolving_conflicts"
	case RepairAwaitingFixingTests:
		return "awaiting_fixing_tests"
	}
	return fmt.Sprintf("repair(%d)", int(r))
}

// QueueSnapshot is one repository's queue as it stands.
type QueueSnapshot struct {
	// Repo is the queue's key.
	Repo mergestate.RepoKey
	// Paused reports whether the queue is paused.
	Paused bool
	// Members are the merges in line, front first. A merge only requested
	// (its asking turn still running) is not in line.
	Members []QueueMember
	// Remediating are the merges out of line (remediate.go), in the order
	// they stepped aside, each with the repair slot it holds or awaits. They
	// are in no place in line.
	Remediating []QueueMember
}
