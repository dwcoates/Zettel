package merge

import (
	"reflect"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// broughtMember is a member brought in on BASE, its branch at head-WS and its
// merge commit merge-WS.
func broughtMember(ws ids.WorkspaceID, base string) mergestate.BatchMember {
	return mergestate.BatchMember{Workspace: ws, Branch: string(ws), Base: base, Head: "head-" + string(ws), MergeCommit: "merge-" + string(ws)}
}

func TestWalkBatchFindsTheMergeThatRunsNext(t *testing.T) {
	waiting := func(ws ids.WorkspaceID) mergestate.BatchMember {
		return mergestate.BatchMember{Workspace: ws, Branch: string(ws)}
	}
	heads := map[ids.WorkspaceID]string{"a": "head-a", "b": "head-b", "c": "head-c"}
	for _, tc := range []struct {
		name    string
		members []mergestate.BatchMember
		base    string
		heads   map[ids.WorkspaceID]string
		next    ids.WorkspaceID
		last    bool
		ready   bool
		onto    string
	}{
		{name: "a batch of one tests and lands on the target's tip", members: []mergestate.BatchMember{waiting("a")}, next: "a", last: true, onto: "tip"},
		{name: "none brought in starts at the first", members: []mergestate.BatchMember{waiting("a"), waiting("b")}, next: "a", onto: "tip"},
		{name: "the next stands on the merge before it", members: []mergestate.BatchMember{broughtMember("a", "tip"), waiting("b"), waiting("c")}, next: "b", onto: "merge-a"},
		{name: "the last tests once the others are in", members: []mergestate.BatchMember{broughtMember("a", "tip"), broughtMember("b", "merge-a"), waiting("c")}, next: "c", last: true, onto: "merge-b"},
		{name: "a target that moved starts over", members: []mergestate.BatchMember{broughtMember("a", "tip"), waiting("b")}, base: "moved", next: "a", onto: "moved"},
		{name: "a branch that moved is brought in again", members: []mergestate.BatchMember{broughtMember("a", "tip"), broughtMember("b", "merge-a"), waiting("c")},
			heads: map[ids.WorkspaceID]string{"a": "head-a", "b": "new"}, next: "b", onto: "merge-a"},
		{name: "a merge whose predecessor left is brought in again", members: []mergestate.BatchMember{broughtMember("b", "merge-a"), waiting("c")}, next: "b", onto: "tip"},
		{name: "one brought in that became the last tests", members: []mergestate.BatchMember{broughtMember("a", "tip"), broughtMember("b", "merge-a")}, next: "b", last: true, ready: true, onto: "merge-a"},
		{name: "the last rebased where it stands is ready", members: []mergestate.BatchMember{{Workspace: "a", Branch: "a", Base: "tip", Head: "head-a"}}, next: "a", last: true, ready: true, onto: "tip"},
		{name: "a last whose branch moved is not ready", members: []mergestate.BatchMember{{Workspace: "a", Branch: "a", Base: "tip", Head: "old"}}, next: "a", last: true, onto: "tip"},
		{name: "a last whose target moved is not ready", members: []mergestate.BatchMember{{Workspace: "a", Branch: "a", Base: "tip", Head: "head-a"}}, base: "moved", next: "a", last: true, onto: "moved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			if tc.base == "" {
				tc.base = "tip"
			}
			if tc.heads == nil {
				tc.heads = heads
			}

			// Act
			got := walkBatch(tc.members, tc.base, tc.heads)

			// Assert
			if got.next.Workspace != tc.next || got.last != tc.last || got.ready != tc.ready || got.onto != tc.onto || got.base != tc.base {
				t.Fatalf("walk = next %s, last %v, onto %s, base %s; want %s, %v, %s, %s", got.next.Workspace, got.last, got.onto, got.base, tc.next, tc.last, tc.onto, tc.base)
			}
		})
	}
}

func TestABatchHoldsTheMergesThatCanStillRun(t *testing.T) {
	batch := mergestate.QueueBatch{Members: []mergestate.BatchMember{broughtMember("a", "tip"), {Workspace: "b"}, {Workspace: "c"}}}
	queued := func(ws ids.WorkspaceID) mergestate.MergeQueueEntry {
		return mergestate.MergeQueueEntry{Workspace: ws, State: mergestate.MergeQueued}
	}
	disabled := func(ws ids.WorkspaceID) mergestate.MergeQueueEntry {
		return mergestate.MergeQueueEntry{Workspace: ws, State: mergestate.MergeQueued, Disabled: true}
	}
	for _, tc := range []struct {
		name    string
		entries []mergestate.MergeQueueEntry
		want    []ids.WorkspaceID
	}{
		{name: "every merge in line, in landing order", entries: []mergestate.MergeQueueEntry{queued("c"), queued("b"), queued("a"), queued("other")}, want: []ids.WorkspaceID{"a", "b", "c"}},
		{name: "one that left the queue is gone", entries: []mergestate.MergeQueueEntry{queued("a"), queued("c")}, want: []ids.WorkspaceID{"a", "c"}},
		{name: "one that cannot run and was never brought in is gone", entries: []mergestate.MergeQueueEntry{queued("a"), disabled("b"), queued("c")}, want: []ids.WorkspaceID{"a", "c"}},
		{name: "one that cannot run but is in already stays", entries: []mergestate.MergeQueueEntry{disabled("a"), queued("b")}, want: []ids.WorkspaceID{"a", "b"}},
		{name: "the last must run", entries: []mergestate.MergeQueueEntry{disabled("a"), disabled("b"), disabled("c")}},
		{name: "none in line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			var got []ids.WorkspaceID
			for _, m := range batchMembersIn(batch, tc.entries) {
				got = append(got, m.Workspace)
			}

			// Assert
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("members = %v, want %v", got, tc.want)
			}
		})
	}
}
