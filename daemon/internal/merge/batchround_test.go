package merge

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
)

// aLine is a waiting line of merges, front first, each named with its workspace
// "ws-NAME".
func aLine(names ...string) waitingLine {
	line := waitingLine{standing: map[ids.WorkspaceID]bool{}}
	for _, name := range names {
		ws := ids.WorkspaceID("ws-" + name)
		line.standing[ws] = true
		line.merges = append(line.merges, waitingMerge{name: name, entry: mergestate.MergeQueueEntry{Workspace: ws}})
	}
	return line
}

func TestChooseFrom(t *testing.T) {
	front := func(line waitingLine, at ...int) waitingLine {
		for _, i := range at {
			line.merges[i].entry.Source.Front = true
		}
		return line
	}
	behind := func(line waitingLine, at int, on string) waitingLine {
		line.merges[at].entry.WaitsOn, line.merges[at].entry.WaitsOnName = ids.WorkspaceID("ws-"+on), on
		return line
	}
	elsewhere := func(line waitingLine, at int) waitingLine {
		line.merges[at].target = "/another"
		return line
	}
	holding := func(name string) *mergestate.QueueBatch {
		return &mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: ids.WorkspaceID("ws-" + name), Name: name}}}
	}
	tests := []struct {
		name      string
		line      waitingLine
		mode      mergestate.QueueBatching
		into      *mergestate.QueueBatch
		names     []string
		want      []string
		wantWrong []RefusedBatchMerge
	}{
		{name: "any of the line in the order given", line: aLine("a", "b", "c"), names: []string{"c", "a"}, want: []string{"c", "a"}},
		{name: "a misspelled name with the closest", line: aLine("alpha", "zulu"), names: []string{"alhpa"},
			wantWrong: []RefusedBatchMerge{{Name: "alhpa", Why: "no merge a batch can take waits under this name", Closest: []string{"alpha"}}}},
		{name: "one named twice", line: aLine("a"), names: []string{"a", "a"}, want: []string{"a"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it is named twice"}}},
		{name: "one placed behind another that is left out", line: behind(aLine("a", "b"), 1, "a"), names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "b", Why: "it lands only after a, which must come before it in the batch"}}},
		{name: "one placed behind another that comes first", line: behind(aLine("a", "b"), 1, "a"), names: []string{"a", "b"}, want: []string{"a", "b"}},
		{name: "one that lands elsewhere with another", line: elsewhere(aLine("a", "b"), 1), names: []string{"a", "b"}, want: []string{"a", "b"},
			wantWrong: []RefusedBatchMerge{{Name: "b", Why: "it does not land on the main branch, so it is a batch of its own"}}},
		{name: "one that lands elsewhere alone", line: elsewhere(aLine("a", "b"), 1), names: []string{"b"}, want: []string{"b"}},
		{name: "none", line: aLine("a"), wantWrong: []RefusedBatchMerge{{Why: "a batch has at least one merge"}}},
		{name: "a subset of the front placed ones", line: front(aLine("a", "b", "c"), 0, 1), names: []string{"b"}, want: []string{"b"}},
		{name: "an ordinary one while a front placed one is left out", line: front(aLine("a", "b"), 0), names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it was placed at the front of the queue, so it comes before b, which was not"}}},
		{name: "one passed over too often left out again", line: aLine("a", "b"), mode: mergestate.QueueBatching{PassedOver: map[ids.WorkspaceID]int{"ws-a": batchPassOverLimit}},
			names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it was passed over at the front of the line 3 times, so this batch must take it"}}},
		{name: "one added while another passed over too often is left out", line: aLine("a", "b"), mode: mergestate.QueueBatching{PassedOver: map[ids.WorkspaceID]int{"ws-a": batchPassOverLimit}},
			into: holding("z"), names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it was passed over at the front of the line 3 times, so this batch must take it"}}},
		{name: "more than a batch holds", line: aLine("a", "b", "c", "d", "e", "f", "g", "h", "i"), names: strings.Fields("a b c d e f g h i"), want: strings.Fields("a b c d e f g h i"),
			wantWrong: []RefusedBatchMerge{{Name: "i", Why: "a batch holds at most 8 merges, and there is room for 8 more"}}},
		{name: "as many as a batch holds", line: aLine("a", "b", "c", "d", "e", "f", "g", "h"), names: strings.Fields("a b c d e f g h"), want: strings.Fields("a b c d e f g h")},
		{name: "one placed at the front goes before an ordinary one added", line: func() waitingLine { l := aLine("a", "b"); l.merges[1].entry.Source.Front = true; return l }(),
			into: holding("z"), names: []string{"a"}, want: []string{"a"},
			wantWrong: []RefusedBatchMerge{{Name: "b", Why: "it was placed at the front of the queue, so it comes before a, which was not"}}},
		{name: "one added behind the batch's merge it lands after", line: behind(aLine("b"), 0, "z"), into: holding("z"), names: []string{"b"}, want: []string{"b"}},
		{name: "one added that lands elsewhere", line: elsewhere(aLine("a"), 0), into: holding("z"), names: []string{"a"}, want: []string{"a"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it does not land on the main branch, so it is a batch of its own"}}},
		{name: "an ordinary one added while a front placed one waits", line: front(aLine("a", "b"), 0), into: holding("z"), names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it was placed at the front of the queue, so it comes before b, which was not"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			chosen, wrong := chooseFrom(tt.line, tt.mode, tt.into, tt.names)

			// Assert
			var got []string
			for _, m := range chosen {
				got = append(got, m.name)
			}
			if !slices.Equal(got, tt.want) || !reflect.DeepEqual(wrong, tt.wantWrong) {
				t.Fatalf("chooseFrom = %v, wrong %+v; want %v, wrong %+v", got, wrong, tt.want, tt.wantWrong)
			}
		})
	}
}

func TestTheLeadIsToldOfWhatIsNewInTheQueue(t *testing.T) {
	// Arrange: alpha was told of before, delta has left since, and a batch ended.
	b := batching(t, "alpha", "beta", "gamma")
	h := b.h
	parent := ids.WorkspaceID("ws-parent")
	h.registerOther(parent, "sidebar-work", "sidebar-work")
	h.db.mu.Lock()
	for _, ws := range []ids.WorkspaceID{"ws-alpha", "ws-beta"} {
		record := h.db.workspaces[ws]
		record.Parent = &parent
		h.db.workspaces[ws] = record
	}
	h.db.summaries = map[ids.WorkspaceID]workspacestate.WorkspaceSummary{"ws-beta": {Long: "Draws the\nrow anew.", Short: "row"}, "ws-gamma": {Short: "Only short"}}
	h.db.mu.Unlock()
	changes := func(name string, paths ...string) {
		h.git.changedIn[b.git.ref("master")+"..."+b.git.ref(name)] = [][]string{paths}
	}
	changes("beta", "daemon/internal/merge/a.go", "daemon/internal/merge/b.go", "lisp/x.el")
	changes("gamma", "lisp/x.el")
	b.entry("gamma", func(e *mergestate.MergeQueueEntry) { e.Source.Front = true })
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Told = []mergestate.BatchTold{{Workspace: "ws-alpha", Name: "alpha"}, {Workspace: "ws-delta", Name: "delta"}}
		m.Ended = &mergestate.BatchEnded{Names: []string{"alpha", "beta"}, Why: "its tests failed"}
	})
	b.chooses(t, "gamma")

	// Act
	b.round()

	// Assert
	want := map[string]string{
		"new": "- `beta` (child of `sidebar-work`; 3 files; in daemon/internal/merge, lisp; shares files with `gamma` (1)): Draws the row anew.\n" +
			"- `gamma` (no parent; 1 files; in lisp; placed at the front; shares files with `beta` (1)): Only short",
		"left":    "delta",
		"waiting": "`alpha` (child of `sidebar-work`)",
		"passed":  "None.",
		"must":    "- These were placed at the front of the queue, so the batch takes no other merge while one of them is left out: gamma.",
		"ended":   "alpha, beta: its tests failed",
	}
	if got := b.lastBrief(t, BriefBatchChoose); !reflect.DeepEqual(got, want) {
		t.Fatalf("brief values\n%v\nwant\n%v", got, want)
	}
	var told []string
	for _, m := range b.mode(t).Told {
		told = append(told, m.Name)
	}
	if !slices.Equal(told, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("told %v, want every waiting merge", told)
	}
	if ended := b.mode(t).Ended; ended != nil {
		t.Fatalf("ended %+v, want it told once", ended)
	}
}

func TestALeadThatChoosesNothingHoldsTheQueueAndTheUserIsTold(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(h *harness)
		wantBriefs []string
		wantWhy    string
	}{
		{name: "two turns without an answer", wantBriefs: []string{BriefBatchChoose, BriefBatchChooseAgain}, wantWhy: "the merge queue lead chose no batch, asked twice"},
		{name: "an interrupted turn", arrange: func(h *harness) { h.turnCloses = []promptstate.TurnClose{promptstate.CloseKilled} },
			wantBriefs: []string{BriefBatchChoose}, wantWhy: "the turn asking the merge queue lead for a batch was interrupted"},
		{name: "two turns past their bound", arrange: func(h *harness) { h.outlived(batchChoiceBound); h.awaitGate = make(chan struct{}) },
			wantBriefs: []string{BriefBatchChoose, BriefBatchChooseAgain}, wantWhy: "the merge queue lead did not choose a batch in time, asked twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			if tt.arrange != nil {
				tt.arrange(b.h)
			}

			// Act: a second round finds the same merges waiting.
			b.round()
			b.round()

			// Assert
			if got := b.briefs(); !slices.Equal(got, tt.wantBriefs) {
				t.Fatalf("briefs %v, want %v and no more while nothing changes", got, tt.wantBriefs)
			}
			mode := b.mode(t)
			if mode.Batch != nil || mode.Request == nil || !mode.Request.Unanswered || len(b.line()) != 2 || b.gates() != 0 {
				t.Fatalf("mode %+v, want nothing chosen for the lead and its answer still taken", mode)
			}
			rec, ok := dlog.FindRecord(b.h.logs.Records(), dlog.RecordQuery{Level: "warn", Operation: opBatching})
			if !ok || rec.Context["why"] != tt.wantWhy {
				t.Fatalf("record %+v, want a warning that says %q", rec, tt.wantWhy)
			}
			if raised := b.h.banners.raised; len(raised) != 1 || !strings.Contains(raised[0].text, tt.wantWhy) {
				t.Fatalf("banners %+v, want the user told once", raised)
			}
		})
	}
}

func TestALateChoiceIsTaken(t *testing.T) {
	// Arrange: the lead was asked twice and chose none.
	b := batching(t, "alpha", "beta")
	b.round()

	// Act
	b.choose(t, "beta")()

	// Assert
	if mode := b.mode(t); mode.Batch == nil || !slices.Equal(batchNames(*mode.Batch), []string{"beta"}) || mode.Request != nil {
		t.Fatalf("mode %+v, want the late choice taken", mode)
	}
}

func TestAnUnansweredLeadIsAskedAgainWhenTheLineChanges(t *testing.T) {
	// Arrange
	b := batching(t, "alpha")
	b.round()
	asked := len(b.briefs())

	// Act
	b.waits(t, "beta")
	b.round()

	// Assert
	if got := b.briefs(); len(got) <= asked || got[asked] != BriefBatchChoose {
		t.Fatalf("briefs %v, want the lead asked again once another merge waits", got)
	}
}

func TestARoundAsksOnlyWhenThereIsSomethingToChoose(t *testing.T) {
	tests := []struct {
		name    string
		merges  []string
		arrange func(t *testing.T, b *batched)
		want    []string
	}{
		{name: "one merge waits, which the lead chooses too", merges: []string{"alpha"}, want: []string{BriefBatchChoose, BriefBatchChooseAgain}},
		{name: "none waits"},
		{name: "the queue is paused", merges: []string{"alpha", "beta"},
			arrange: func(t *testing.T, b *batched) { b.h.db.paused[scopedKey(b.h)] = true }},
		{name: "batching is off", merges: []string{"alpha", "beta"},
			arrange: func(t *testing.T, b *batched) { b.setMode(t, func(m *mergestate.QueueBatching) { m.Enabled = false }) }},
		{name: "a batch holds every merge", merges: []string{"alpha"},
			arrange: func(t *testing.T, b *batched) {
				b.setMode(t, func(m *mergestate.QueueBatching) {
					m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
				})
				b.choose(t, "alpha")()
			}},
		{name: "every merge is parked", merges: []string{"alpha", "beta"},
			arrange: func(t *testing.T, b *batched) {
				for _, name := range []string{"alpha", "beta"} {
					b.entry(name, func(e *mergestate.MergeQueueEntry) { e.ColdGated = true })
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, tt.merges...)
			if tt.arrange != nil {
				tt.arrange(t, b)
			}

			// Act
			b.round()

			// Assert
			if got := b.briefs(); !slices.Equal(got, tt.want) {
				t.Fatalf("briefs %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAMergeWithNothingToLandEndsWithoutTheLead(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *batched)
	}{
		{name: "its branch is on the main branch already", arrange: func(b *batched) { b.git.refs["master"] = b.git.refs["alpha"] }},
		{name: "its branch is gone", arrange: func(b *batched) { delete(b.git.refs, "alpha") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha")
			tt.arrange(b)

			// Act
			b.settle(t)

			// Assert
			if got := b.line(); len(got) != 0 || len(b.briefs()) != 0 || b.gates() != 0 {
				t.Fatalf("queue %v, briefs %v; want it ended by the daemon alone", got, b.briefs())
			}
		})
	}
}

func TestEveryKindOfMergeIsTheLeadsToChoose(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *batched)
		want    string
	}{
		{name: "one whose tests are to be profiled", arrange: func(b *batched) {
			b.entry("alpha", func(e *mergestate.MergeQueueEntry) { e.Source.ProfileGate = true })
		}},
		{name: "one whose rebase stands resolved", arrange: func(b *batched) {
			b.entry("alpha", func(e *mergestate.MergeQueueEntry) { e.Resolved = &mergestate.ResolvedRebase{} })
		}},
		{name: "one that lands into another workspace", arrange: func(b *batched) {
			b.h.registerOther("ws-other", "other", "other")
			b.git.branch("other", "other1")
			b.h.git.mainWorktrees = map[string]string{b.h.db.workspaces["ws-other"].Dir: b.h.targetD}
			job := b.h.db.jobs["ws-alpha"]
			job.Layout.TargetDir = b.h.db.workspaces["ws-other"].Dir
			b.h.db.jobs["ws-alpha"] = job
		}, want: "so it is a batch of its own"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			tt.arrange(b)
			b.chooses(t, "alpha")

			// Act
			b.round()

			// Assert
			if mode := b.mode(t); mode.Batch == nil || !mode.Batch.Has("ws-alpha") || !strings.Contains(b.lastBrief(t, BriefBatchChoose)["new"], tt.want) {
				t.Fatalf("mode %+v, want the lead's choice of it taken", mode)
			}
		})
	}
}

func TestABatchIsRefusedFromAnyoneNotAskedForIt(t *testing.T) {
	tests := []struct {
		name string
		by   ids.WorkspaceID
		want func(t *testing.T, err error)
	}{
		{name: "a workspace that is not the lead", by: "ws-alpha", want: func(t *testing.T, err error) {
			if refused, ok := Refused(err); !ok || refused.Arm != ArmNotMergeQueueLead {
				t.Fatalf("ChooseBatch = %v, want it refused", err)
			}
		}},
		{name: "the lead with no request standing", by: "ws-fixer", want: func(t *testing.T, err error) { wantBatchRefusal(t, err, BatchRefusal{NotAsked: true}) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")

			// Act
			err := b.h.o.ChooseBatch(context.Background(), tt.by, []string{"alpha"}, "a-batch", "why")

			// Assert
			tt.want(t, err)
		})
	}
}

func TestAMisspelledChoiceChangesNothingAndCanBeCorrected(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.acts[BriefBatchChoose] = []func(){func() {
		err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"alpha", "betta"}, "a-batch", "why")
		if refused, ok := Refused(err); !ok || !strings.Contains(refused.Reason, "closest: beta") {
			t.Errorf("ChooseBatch = %v, want it refused naming the closest", err)
		}
		if mode := b.mode(t); mode.Batch != nil || mode.Request == nil {
			t.Errorf("mode %+v, want the request still standing", mode)
		}
		b.choose(t, "alpha beta")()
	}}

	// Act
	b.round()

	// Assert
	if mode := b.mode(t); mode.Batch == nil || len(mode.Batch.Members) != 2 {
		t.Fatalf("mode %+v, want the corrected batch", mode)
	}
}

func TestAMergeAddedToAWaitingBatchLandsWithIt(t *testing.T) {
	// Arrange: gamma joins the batch behind the head.
	b := batching(t, "alpha", "beta", "delta", "gamma")
	b.chooses(t, "alpha", "beta delta")
	b.round()
	b.ahead()

	// Act
	err := b.add("batch-1", "gamma", "")
	b.settle(t)

	// Assert
	if got := b.landed(t); err != nil || len(b.git.landings) != 2 || !slices.Equal(got, []string{"alpha", "beta", "delta", "gamma"}) {
		t.Fatalf("AddToBatch = %v, landed %v in %d landings, want gamma with the second batch", err, got, len(b.git.landings))
	}
	if b.gates() != 2 {
		t.Fatalf("%d test runs, want one a batch", b.gates())
	}
}

func TestABatchThatResolvesAConflictTakesNoMerge(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	b.git.conflict("beta1", "alpha1", "x.go")
	b.chooses(t, "alpha beta")
	var refused error
	b.acts[BriefConflictResolve] = []func(){func() { refused = b.add("batch-1", "gamma", "") }}

	// Act
	b.settle(t)

	// Assert
	wantBatchRefusal(t, refused, BatchRefusal{Closed: "beta resolves its conflicts; it takes more merges once it waits again"})
}

func TestABatchThatTakesNoMoreMergesSaysWhy(t *testing.T) {
	batch := func(change func(*mergestate.QueueBatch)) *mergestate.QueueBatch {
		b := mergestate.QueueBatch{Name: "fixes", Members: []mergestate.BatchMember{{Workspace: "ws-alpha", Name: "alpha"}}}
		change(&b)
		return &b
	}
	tests := []struct {
		name  string
		batch *mergestate.QueueBatch
		// hold is whether the queue waits for the check of its last deploy.
		hold bool
		want string
	}{
		{name: "none at the head", want: "the queue has no batch"},
		{name: "another at the head", batch: batch(func(b *mergestate.QueueBatch) { b.Name = "other" }), want: "no batch of the queue has this name; its batches are other"},
		{name: "one with no name at the head", batch: batch(func(b *mergestate.QueueBatch) { b.Name = "" }), want: "no batch of the queue has this name; its batches are one without a name"},
		{name: "one that lands elsewhere", batch: batch(func(b *mergestate.QueueBatch) { b.Target = "/another" }), want: "it does not land on the main branch, so it is a batch of its own"},
		{name: "one under test", batch: batch(func(b *mergestate.QueueBatch) { b.Tested = true }), want: "it is at the head of the queue, where its merges are rebased, tested and landed"},
		{name: "one whose tests passed", hold: true, batch: batch(func(b *mergestate.QueueBatch) { b.Passed = &mergestate.BatchPass{} }), want: "its tests passed, and it lands as it was tested"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Batch = tt.batch })
			if tt.hold {
				b.checking(t)
			}

			// Act
			err := b.h.o.AddToBatch(context.Background(), "ws-fixer", "fixes", []string{"beta"}, "", "why")

			// Assert
			wantBatchRefusal(t, err, BatchRefusal{Closed: tt.want})
		})
	}
}

func TestAMergeThatCannotBeAddedLeavesTheBatchAsItIs(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	holding := waitingBatch(b, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Repairing = []mergestate.QueueBatch{*holding} })

	// Act
	err := b.h.o.AddToBatch(context.Background(), "ws-fixer", "fixes", []string{"beta", "gama"}, "", "why")

	// Assert
	wantBatchRefusal(t, err, BatchRefusal{Merges: []RefusedBatchMerge{{Name: "gama", Why: "no merge a batch can take waits under this name", Closest: []string{"gamma"}}}})
	if got := batchNames(b.mode(t).Repairing[0]); !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("batch %v, want it unchanged", got)
	}
}

func TestAMergeLeftOutAtTheFrontIsCounted(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "beta")

	// Act
	b.round()

	// Assert
	if got := b.mode(t).PassedOver["ws-alpha"]; got != 1 {
		t.Fatalf("passed over %d times, want 1", got)
	}
}

func TestACompactedLeadIsToldOfEveryMergeAgain(t *testing.T) {
	// Arrange
	b := batching(t, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Told = []mergestate.BatchTold{{Workspace: "ws-alpha", Name: "alpha"}}
	})

	// Act
	b.h.o.forgetTold(context.Background(), scopedKey(b.h), dlog.Context{})

	// Assert
	if told := b.mode(t).Told; len(told) != 0 {
		t.Fatalf("told %v, want nothing remembered", told)
	}
}

func TestAreasOf(t *testing.T) {
	tests := []struct {
		name  string
		paths []string
		want  []string
	}{
		{name: "none"},
		{name: "the most changed first, three levels deep", paths: []string{"README.md", "daemon/internal/merge/x/a.go", "daemon/internal/merge/b.go"}, want: []string{"daemon/internal/merge", "the root"}},
		{name: "past five, how many more", paths: []string{"a/x", "b/x", "c/x", "d/x", "e/x", "f/x", "g/x"}, want: []string{"a", "b", "c", "d", "e", "2 more"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := areasOf(tt.paths)

			// Assert
			if len(got)+len(tt.want) > 0 && !slices.Equal(got, tt.want) {
				t.Fatalf("areasOf = %v, want %v", got, tt.want)
			}
		})
	}
}

// aboard takes the merge of WS away from this daemon as a handover finds it: served
// by the older daemon and not taken here. COMING says the handover still brings it.
func aboard(b *batched, ws ids.WorkspaceID, coming bool) {
	b.h.standing.serve(ws, false)
	b.h.standing.mu.Lock()
	b.h.standing.coming = map[ids.WorkspaceID]bool{ws: coming}
	b.h.standing.mu.Unlock()
	b.h.o.mu.Lock()
	delete(b.h.o.repoOf, ws)
	b.h.o.mu.Unlock()
}

func TestABatchIsAskedForOnlyOnceTheHandoverBroughtEveryMerge(t *testing.T) {
	tests := []struct {
		name   string
		arrive func(b *batched)
	}{
		{name: "still served by the older daemon", arrive: func(b *batched) { aboard(b, "ws-beta", true) }},
		{name: "served here with its merges still to be taken", arrive: func(b *batched) {
			aboard(b, "ws-beta", false)
			b.h.standing.serve("ws-beta", true)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			tt.arrive(b)

			// Act
			b.round()

			// Assert
			if got := b.briefs(); len(got) != 0 {
				t.Fatalf("briefs %v, want the lead asked nothing while a merge is on its way", got)
			}
			rec, ok := dlog.FindRecord(b.h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opBatching, Message: "a handover is still bringing merges in line to this daemon; the next batch is chosen once they are here"})
			if !ok || !strings.Contains(fmt.Sprint(rec.Context["coming"]), "ws-beta") {
				t.Fatalf("record %+v (%v), want the merge waited for named", rec, ok)
			}

			// Act: it arrives.
			b.h.standing.serve("ws-beta", true)
			holdMerges(b.h, "ws-beta")
			b.round()

			// Assert
			// THE BRIEF IS COMPOSED AGAIN to await its answer, both told by then.
			brief := b.lastBrief(t, BriefBatchChoose)
			if got := brief["new"] + brief["waiting"]; !strings.Contains(got, "`alpha`") || !strings.Contains(got, "`beta`") {
				t.Fatalf("brief %v, want both merges offered", brief)
			}
		})
	}
}

func TestAMergeNoBatchCanTakeIsSaidToBeInLine(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *batched)
	}{
		{name: "its workspace busy on an older daemon", arrange: func(b *batched) { aboard(b, "ws-beta", false) }},
		{name: "parked", arrange: func(b *batched) { b.entry("beta", func(e *mergestate.MergeQueueEntry) { e.ColdGated = true }) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the lead was told of it before.
			b := batching(t, "alpha", "beta")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Told = []mergestate.BatchTold{{Workspace: "ws-beta", Name: "beta"}}
			})
			tt.arrange(b)

			// Act
			b.round()

			// Assert
			got := b.lastBrief(t, BriefBatchChoose)
			if got["left"] != "None." || got["passed"] != "beta" || strings.Contains(got["new"]+got["waiting"], "beta") {
				t.Fatalf("brief %v, want beta in line and neither gone nor offered", got)
			}
		})
	}
}

// placeBehind records that the merge of NAME lands only after that of AHEAD.
func placeBehind(b *batched, name, ahead string) {
	b.entry(name, func(e *mergestate.MergeQueueEntry) { e.WaitsOn, e.WaitsOnName = ids.WorkspaceID("ws-"+ahead), ahead })
}

// inBatch is a batch called "fixes" that holds the merge of NAME as it stands in line.
func inBatch(b *batched, name string) *mergestate.QueueBatch {
	member := mergestate.BatchMember{Workspace: ids.WorkspaceID("ws-" + name), Name: name}
	b.entry(name, func(e *mergestate.MergeQueueEntry) { member.EnqueuedAt = e.EnqueuedAt })
	return &mergestate.QueueBatch{Name: "fixes", Members: []mergestate.BatchMember{member}}
}

// waitingBatch is inBatch with its merge rebased, so behind the head it waits.
func waitingBatch(b *batched, name string) *mergestate.QueueBatch {
	batch := inBatch(b, name)
	batch.Members[0].Base, batch.Members[0].Head = "base", "head"
	return batch
}

func TestHoldBack(t *testing.T) {
	behind := func(line waitingLine, name, on string) waitingLine {
		for i := range line.merges {
			if line.merges[i].name == name {
				line.merges[i].entry.WaitsOn, line.merges[i].entry.WaitsOnName = ids.WorkspaceID("ws-"+on), on
			}
		}
		return line
	}
	tests := []struct {
		name       string
		line       waitingLine
		into       *mergestate.QueueBatch
		want       []string
		wantPassed []string
	}{
		{name: "none placed behind another", line: aLine("a", "b"), want: []string{"a", "b"}},
		{name: "one behind a merge a batch may take", line: behind(aLine("a", "b"), "b", "a"), want: []string{"a", "b"}},
		{name: "one behind a merge that is in no line to choose from", line: behind(aLine("a", "b"), "b", "z"),
			want: []string{"a"}, wantPassed: []string{"b (lands only after z)"}},
		{name: "a chain behind such a merge", line: behind(behind(aLine("a", "b", "c"), "b", "c"), "c", "z"),
			want: []string{"a"}, wantPassed: []string{"c (lands only after z)", "b (lands only after c)"}},
		{name: "one behind a merge of the batch it would join", line: behind(aLine("b"), "b", "z"),
			into: &mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: "ws-z", Name: "z"}}}, want: []string{"b"}},
		{name: "one behind a merge of another batch than it would join", line: behind(aLine("b"), "b", "y"),
			into: &mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: "ws-z", Name: "z"}}}, wantPassed: []string{"b (lands only after y)"}},
		{name: "one that lands elsewhere than the batch it would join", line: func() waitingLine { l := aLine("a", "b"); l.merges[1].target = "/other"; return l }(),
			into: &mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: "ws-z", Name: "z"}}}, want: []string{"a"}, wantPassed: []string{"b (lands in /other, so it is a batch of its own)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			tt.line.holdBack(tt.into)

			// Assert
			if got := tt.line.names(); !slices.Equal(got, tt.want) || !slices.Equal(tt.line.passed, tt.wantPassed) || len(tt.line.held) != len(tt.wantPassed) {
				t.Fatalf("may take %v, passed %v, held %d; want %v, %v", got, tt.line.passed, len(tt.line.held), tt.want, tt.wantPassed)
			}
		})
	}
}

func TestTheLeadIsNotAskedForAMergeWhoseOneAheadIsInABatch(t *testing.T) {
	// Arrange: beta lands after alpha, which a batch fixing its tests holds, and a
	// request stands that was made while more waited.
	b := batching(t, "alpha", "beta")
	placeBehind(b, "beta", "alpha")
	holding := inBatch(b, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Batch = holding
		m.Request = &mergestate.BatchRequest{Turn: "t"}
	})

	// Act
	b.round()

	// Assert
	if got := b.mode(t).Batch; got == nil {
		t.Fatal("the batch that holds alpha is gone, want it standing")
	}
	if got := b.briefs(); len(got) != 0 {
		t.Fatalf("briefs %v, want the lead asked nothing it could not answer", got)
	}
	if mode := b.mode(t); mode.Request != nil {
		t.Fatalf("request %+v, want the one nobody could answer withdrawn", mode.Request)
	}
}

func TestAMergeHeldBackIsSaidToBeInLineAndRefused(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	placeBehind(b, "beta", "alpha")
	holding := inBatch(b, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Batch = holding })

	// Act
	b.round()

	// Assert
	if got := b.lastBrief(t, BriefBatchChoose); got["passed"] != "beta (lands only after alpha)" || strings.Contains(got["new"]+got["waiting"], "beta") {
		t.Fatalf("brief %v, want beta in line and not offered", got)
	}

	// Act
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
	})
	err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"beta"}, "another", "why")

	// Assert
	wantBatchRefusal(t, err, BatchRefusal{Merges: []RefusedBatchMerge{{Name: "beta", Why: "it lands only after alpha, which this batch cannot land ahead of it"}}})
}

func TestAMergeJoinsTheBatchThatHoldsTheOneAhead(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	placeBehind(b, "beta", "alpha")
	holding := waitingBatch(b, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Repairing = []mergestate.QueueBatch{*holding} })

	// Act
	err := b.h.o.AddToBatch(context.Background(), "ws-fixer", "fixes", []string{"beta"}, "both", "why")

	// Assert
	if err != nil {
		t.Fatalf("AddToBatch: %v", err)
	}
	if got := batchNames(b.mode(t).Repairing[0]); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("batch %v, want beta behind alpha", got)
	}
}

func TestTheBatchBriefsHoldThePlacesTheirRequestsFill(t *testing.T) {
	for _, name := range []string{BriefBatchChoose, BriefBatchAdd, BriefBatchChooseAgain} {
		t.Run(name, func(t *testing.T) {
			// Arrange: the harness holds each brief to the values its request gives.
			want := slices.Sorted(slices.Values(batching(t).h.briefs[name]))
			brief, err := LoadBrief(filepath.Join("..", "..", "..", "prompts"), name)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got := slices.Sorted(slices.Values(brief.Placeholders))

			// Assert
			if !slices.Equal(got, want) {
				t.Fatalf("the brief holds the places %v, want %v", got, want)
			}
		})
	}
}
