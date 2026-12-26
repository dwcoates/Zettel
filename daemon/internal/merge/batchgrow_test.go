package merge

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// aBatch is the batch NAME, chosen at second AT, of MERGES, each "ws-NAME" and rebased
// onto the one before it.
func aBatch(name string, at int64, merges ...string) mergestate.QueueBatch {
	out := mergestate.QueueBatch{Name: name, ChosenAt: time.Unix(at, 0).UTC()}
	onto := "tip"
	for _, m := range merges {
		out.Members = append(out.Members, mergestate.BatchMember{Workspace: ids.WorkspaceID("ws-" + m), Name: m, Base: onto, Head: m + "-head", MergeCommit: m + "-merge"})
		onto = m + "-merge"
	}
	return out
}

// queued are the queue entries of MERGES, all in line but those of ASIDE, whose tests
// are fixed.
func queued(aside string, merges ...string) []mergestate.MergeQueueEntry {
	var out []mergestate.MergeQueueEntry
	for _, m := range merges {
		e := mergestate.MergeQueueEntry{Workspace: ids.WorkspaceID("ws-" + m)}
		if slices.Contains(strings.Fields(aside), m) {
			e.State = mergestate.MergeRemediating
		}
		out = append(out, e)
	}
	return out
}

func TestWhatHoldsAQueuesBatches(t *testing.T) {
	ended := deployHold{check: &deploystate.DeployCheck{DeployEnding: "succeeded"}}
	fixing := deployHold{check: &deploystate.DeployCheck{DeployEnding: "succeeded", Dispatched: true}}
	tests := []struct {
		name      string
		paused    bool
		elsewhere bool
		hold      deployHold
		want      batchHold
	}{
		{name: "nothing"},
		{name: "a pause", paused: true, want: batchHold{stopped: true}},
		{name: "a handover", elsewhere: true, want: batchHold{stopped: true}},
		{name: "a deploy that ended, its check owed", hold: ended, want: batchHold{deploy: true}},
		{name: "a fix of the last deploy", hold: fixing, want: batchHold{deploy: true, stopped: true}},
		{name: "a landed merge still deploying", hold: deployHold{deploying: &deploystate.DeployingMerge{}}, want: batchHold{deploy: true, stopped: true}},
		{name: "a pause and an ended deploy", paused: true, hold: ended, want: batchHold{deploy: true, stopped: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.standing.mu.Lock()
			h.standing.serves = !tt.elsewhere
			h.standing.mu.Unlock()

			// Act
			got := h.o.batchHoldUnder(tt.paused, tt.hold)

			// Assert
			if got != tt.want {
				t.Fatalf("batchHoldUnder = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestWhereABatchStands(t *testing.T) {
	head, behind := aBatch("head", 1, "a", "b"), aBatch("behind", 2, "c", "d")
	with := func(b mergestate.QueueBatch, change func(*mergestate.QueueBatch)) mergestate.QueueBatch {
		b.Members = slices.Clone(b.Members)
		change(&b)
		return b
	}
	passed := with(head, func(b *mergestate.QueueBatch) { b.Passed = &mergestate.BatchPass{} })
	tested := with(head, func(b *mergestate.QueueBatch) { b.Tested = true })
	unrebased := with(behind, func(b *mergestate.QueueBatch) { b.Members[1].Base, b.Members[1].Head = "", "" })
	moved := with(behind, func(b *mergestate.QueueBatch) { b.Members[1].Base = "another" })
	deploy, stopped := batchHold{deploy: true}, batchHold{deploy: true, stopped: true}
	at := func(ws string, step mergefacts.MergeStep) map[ids.WorkspaceID]mergefacts.MergeStep {
		return map[ids.WorkspaceID]mergefacts.MergeStep{ids.WorkspaceID("ws-" + ws): step}
	}
	// closed is what a batch answers to a merge added to it, empty for one that takes it.
	const (
		atHead    = "it is at the head of the queue, where its merges are rebased, tested and landed"
		rebasing  = "its merges are being rebased; it takes more merges once it waits again"
		beingFixd = "its tests are being fixed; it takes more merges once it waits again"
	)
	tests := []struct {
		name      string
		batch     mergestate.QueueBatch
		behind    bool
		hold      batchHold
		aside     string
		steps     map[ids.WorkspaceID]mergefacts.MergeStep
		resuming  string
		want      BatchStage
		resolving string
		closed    string
	}{
		{name: "at the head", batch: head, want: BatchTesting, closed: atHead},
		{name: "at the head, resolving a conflict", batch: head, steps: at("b", mergefacts.StepConflictResolution), want: BatchResolvingConflicts, resolving: "b", closed: "b resolves its conflicts; it takes more merges once it waits again"},
		{name: "at the head, fixing its tests there", batch: head, steps: at("b", mergefacts.StepFixing), want: BatchFixingTests, closed: beingFixd},
		{name: "at the head, held for the last deploy with its tests still to run", batch: head, hold: deploy, want: BatchTesting, closed: atHead},
		{name: "at the head, held with its tests passed", batch: passed, hold: deploy, want: BatchWaiting, closed: "its tests passed, and it lands as it was tested"},
		{name: "at the head, stopped before its tests began", batch: head, hold: stopped, want: BatchWaiting},
		{name: "at the head, stopped once its tests began", batch: tested, hold: stopped, want: BatchTesting, closed: atHead},
		{name: "at the head, stopped with a merge that still runs", batch: head, hold: stopped, steps: at("a", mergefacts.StepRebasing), want: BatchTesting, closed: atHead},
		{name: "behind the head, rebased", batch: behind, behind: true, want: BatchWaiting},
		{name: "behind the head, a merge still to rebase", batch: unrebased, behind: true, want: BatchRebasing, closed: rebasing},
		{name: "behind the head, a merge on another than the one before it", batch: moved, behind: true, want: BatchRebasing, closed: rebasing},
		{name: "behind the head, a merge that runs", batch: behind, behind: true, steps: at("c", mergefacts.StepRebasing), want: BatchRebasing, closed: rebasing},
		{name: "behind the head, resolving a conflict", batch: unrebased, behind: true, steps: at("d", mergefacts.StepConflictResolution), want: BatchResolvingConflicts, resolving: "d", closed: "d resolves its conflicts; it takes more merges once it waits again"},
		{name: "behind the head, nothing may rebase it", batch: unrebased, behind: true, hold: stopped, want: BatchWaiting},
		{name: "out of line for its tests", batch: behind, behind: true, aside: "d", want: BatchFixingTests, closed: beingFixd},
		{name: "back in line with its tests fixed", batch: with(behind, func(b *mergestate.QueueBatch) { b.Repaired, b.Tested = true, true; b.Members[1].Head = "" }), behind: true, resuming: "d", want: BatchWaiting},
		{name: "behind the head, landing elsewhere", batch: with(behind, func(b *mergestate.QueueBatch) { b.Target = "/other" }), behind: true, want: BatchWaiting, closed: "it does not land on the main branch, so it is a batch of its own"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			mode := mergestate.QueueBatching{Enabled: true, Batch: &tt.batch}
			if tt.behind {
				mode.Batch, mode.Repairing = &head, []mergestate.QueueBatch{tt.batch}
			}
			view := batchView{hold: tt.hold, entries: queued(tt.aside, "a", "b", "c", "d"), steps: tt.steps, resuming: map[ids.WorkspaceID]bool{ids.WorkspaceID("ws-" + tt.resuming): true}}

			// Act
			stage, resolving := view.stageOf(mode, tt.batch)
			closed := view.closedToMerges(mode, tt.batch.Name)

			// Assert
			if stage != tt.want || resolving != tt.resolving {
				t.Fatalf("stands at %v resolving %q, want %v and %q", stage, resolving, tt.want, tt.resolving)
			}
			if closed != tt.closed {
				t.Fatalf("closed %q, want %q", closed, tt.closed)
			}
			if stage != BatchWaiting && closed == "" {
				t.Fatal("a batch at work takes merges, want only one that waits to")
			}
		})
	}
}

func TestABatchHoldsAtMostEightMerges(t *testing.T) {
	seven, eight := strings.Fields("a b c d e f g"), strings.Fields("a b c d e f g h")
	tests := []struct {
		name   string
		merges []string
		// inLine are the merges still on the queue.
		inLine   []string
		wantRoom int
		want     string
	}{
		{name: "room for one", merges: seven, inLine: seven, wantRoom: 1},
		{name: "full", merges: eight, inLine: eight, want: "it holds 8 merges, the most a batch takes"},
		{name: "full until a merge left the queue", merges: eight, inLine: seven, wantRoom: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			batch := aBatch("full", 1, tt.merges...)
			mode := mergestate.QueueBatching{Enabled: true, Repairing: []mergestate.QueueBatch{batch}}
			view := batchView{entries: queued("", tt.inLine...)}

			// Act
			room, closed := view.roomIn(batch), view.closedToMerges(mode, "full")

			// Assert
			if room != tt.wantRoom || closed != tt.want {
				t.Fatalf("room %d, closed %q; want %d and %q", room, closed, tt.wantRoom, tt.want)
			}
		})
	}
}

func TestWhereTheWaitingMergesCanGo(t *testing.T) {
	head, waiting, other := aBatch("head", 1, "a"), aBatch("waiting", 2, "b"), aBatch("other", 3, "c")
	full := aBatch("full", 2, strings.Fields("b1 b2 b3 b4 b5 b6 b7 b8")...)
	nameless := aBatch("", 2, "b")
	all := strings.Fields("a b b1 b2 b3 b4 b5 b6 b7 b8 c x y")
	unrebased := aBatch("waiting", 2, "b")
	unrebased.Members[0].Base = ""
	join, elsewhere := joinPlace+placeOf(waiting), func(l waitingLine) waitingLine { l.merges[0].target = "/other"; return l }
	behind := func(name string) waitingLine {
		l := aLine("x", "y")
		l.merges[1].entry.WaitsOn, l.merges[1].entry.WaitsOnName = ids.WorkspaceID("ws-"+name), name
		return l
	}
	tests := []struct {
		name  string
		mode  mergestate.QueueBatching
		line  waitingLine
		aside string
		// want are the places asked about, by merge; refused is why a new batch of x is
		// refused, nil when one may be made.
		want    map[string][]string
		passed  []string
		refused *BatchRefusal
	}{
		{name: "no batch stands", line: aLine("x"), want: map[string][]string{"x": {"new beside "}}},
		{name: "the one batch is at work", mode: mergestate.QueueBatching{Batch: &head}, line: aLine("x"), want: map[string][]string{"x": {"new beside " + placeOf(head)}}},
		{name: "a batch waits", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting}}, line: aLine("x", "y"),
			want:    map[string][]string{"x": {join}, "y": {join}},
			refused: &BatchRefusal{Waiting: &WaitingBatch{Batch: "waiting", Merges: []string{"x"}, Room: 7}}},
		{name: "two batches wait", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting, other}}, line: aLine("x"),
			want:    map[string][]string{"x": {join, joinPlace + placeOf(other)}},
			refused: &BatchRefusal{Waiting: &WaitingBatch{Batch: "waiting", Merges: []string{"x"}, Room: 7}}},
		{name: "the batch that waits is full", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{full}}, line: aLine("x"),
			want: map[string][]string{"x": {"new beside " + placeOf(head) + ", " + placeOf(full)}}},
		{name: "the batch behind the head fixes its tests", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting}}, line: aLine("x"), aside: "b",
			want: map[string][]string{"x": {"new beside " + placeOf(head) + ", " + placeOf(waiting)}}},
		{name: "three stand, all closed, one fixing its tests", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{full, other}}, line: aLine("x"), aside: "c",
			passed: []string{"x (waits for one of the 3 batches to land or end)"}, refused: &BatchRefusal{TooMany: []string{"head", "full", "other"}}},
		{name: "four stand from an older build, none taking any", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting, full, other}}, line: aLine("x"), aside: "b c",
			passed: []string{"x (waits for one of the 4 batches to land or end)"}, refused: &BatchRefusal{TooMany: []string{"head", "waiting", "full", "other"}}},
		{name: "three stand, one of which waits", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting, other}}, line: aLine("x"), aside: "c",
			want: map[string][]string{"x": {join}}, refused: &BatchRefusal{Waiting: &WaitingBatch{Batch: "waiting", Merges: []string{"x"}, Room: 7}}},
		{name: "a merge that lands elsewhere joins none and gets a batch", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting}}, line: elsewhere(aLine("x", "y")),
			want: map[string][]string{"x": {"new beside " + placeOf(head) + ", " + placeOf(waiting)}, "y": {join}}},
		{name: "a merge behind one the batch holds joins it alone", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting, other}}, line: behind("c"),
			want:    map[string][]string{"x": {join, joinPlace + placeOf(other)}, "y": {joinPlace + placeOf(other)}},
			refused: &BatchRefusal{Waiting: &WaitingBatch{Batch: "waiting", Merges: []string{"x"}, Room: 7}}},
		{name: "a merge behind one a batch at work holds has no place", mode: mergestate.QueueBatching{Batch: &head}, line: behind("a"),
			want: map[string][]string{"x": {"new beside " + placeOf(head)}}, passed: []string{"y (lands only after a)"}},
		{name: "a batch without a name takes none", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{nameless}}, line: aLine("x"),
			want: map[string][]string{"x": {"new beside " + placeOf(head) + ", " + placeOf(nameless)}}},
		{name: "a merge left out of the batch is not asked about again", line: aLine("x", "y"),
			mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting}, LeftOut: map[ids.WorkspaceID][]string{"ws-x": {join}}},
			want: map[string][]string{"y": {join}}, refused: &BatchRefusal{Waiting: &WaitingBatch{Batch: "waiting", Merges: []string{"x"}, Room: 7}}},
		{name: "a merge left out of a new batch is asked about once other batches stand", line: aLine("x"),
			mode: mergestate.QueueBatching{Batch: &other, LeftOut: map[ids.WorkspaceID][]string{"ws-x": {"new beside " + placeOf(head)}}},
			want: map[string][]string{"x": {"new beside " + placeOf(other)}}},
		{name: "a merge left out of a batch waits while that one is rebased", line: aLine("x", "y"),
			mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{unrebased}, LeftOut: map[ids.WorkspaceID][]string{"ws-x": {join}}},
			want: map[string][]string{"y": {"new beside " + placeOf(head) + ", " + placeOf(unrebased)}}},
		{name: "with no batch at the head every merge is asked about", line: aLine("x"),
			mode: mergestate.QueueBatching{LeftOut: map[ids.WorkspaceID][]string{"ws-x": {"new beside "}}}, want: map[string][]string{"x": {"new beside "}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			tt.mode.Enabled = true
			view := batchView{entries: queued(tt.aside, all...)}

			// Act
			offer := view.offerOf(tt.mode, tt.line)
			refused := offer.refusesNew([]string{"x"})

			// Assert
			open := map[string][]string{}
			for ws, places := range offer.open {
				open[strings.TrimPrefix(string(ws), "ws-")] = places
			}
			if want := tt.want; !reflect.DeepEqual(open, want) && len(open)+len(want) > 0 {
				t.Errorf("asks about %v, want %v", open, want)
			}
			if !slices.Equal(offer.offered.passed, tt.passed) {
				t.Errorf("said to wait %q, want %q", offer.offered.passed, tt.passed)
			}
			if !reflect.DeepEqual(refused, tt.refused) {
				t.Errorf("a new batch of x refused as %+v, want %+v", refused, tt.refused)
			}
		})
	}
}

func TestARoundIsWantedOnlyForAMergeWithAnOpenPlace(t *testing.T) {
	head, waiting := aBatch("head", 1, "a"), aBatch("waiting", 2, "b")
	tests := []struct {
		name    string
		mode    mergestate.QueueBatching
		entries []mergestate.MergeQueueEntry
		want    bool
	}{
		{name: "an empty queue"},
		{name: "nothing at the head", entries: queued("", "x"), want: true},
		{name: "a request stands", mode: mergestate.QueueBatching{Batch: &head, Request: &mergestate.BatchRequest{}}, entries: queued("", "a"), want: true},
		{name: "every merge is in a batch", mode: mergestate.QueueBatching{Batch: &head}, entries: queued("", "a")},
		{name: "a merge a waiting batch can take", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting}}, entries: queued("", "a", "b", "x"), want: true},
		{name: "a merge the lead left out of it", mode: mergestate.QueueBatching{Batch: &head, Repairing: []mergestate.QueueBatch{waiting},
			LeftOut: map[ids.WorkspaceID][]string{"ws-x": {joinPlace + placeOf(waiting)}}}, entries: queued("", "a", "b", "x")},
		{name: "a merge that only ends", mode: mergestate.QueueBatching{Batch: &head, Ending: []ids.WorkspaceID{"ws-x"}}, entries: queued("", "a", "x")},
		{name: "a merge out of line", mode: mergestate.QueueBatching{Batch: &head}, entries: queued("x", "a", "x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := batchView{entries: tt.entries}.mayOffer(tt.mode)

			// Assert
			if got != tt.want {
				t.Fatalf("a round is wanted: %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAnAnswerSettlesThePlacesOfItsKind(t *testing.T) {
	offered := map[ids.WorkspaceID][]string{"ws-x": {"join 1", "join 2"}, "ws-y": {"join 1"}, "ws-z": {"new beside 1"}}
	tests := []struct {
		name     string
		request  *mergestate.BatchRequest
		taken    []string
		kind     string
		want     map[ids.WorkspaceID][]string
		wantLeft map[ids.WorkspaceID][]string
	}{
		{name: "merges joined a batch", request: &mergestate.BatchRequest{Offered: offered}, taken: []string{"x"}, kind: joinPlace,
			want: map[ids.WorkspaceID][]string{"ws-z": {"new beside 1"}}, wantLeft: map[ids.WorkspaceID][]string{"ws-y": {"join 1"}}},
		{name: "a new batch was made", request: &mergestate.BatchRequest{Offered: offered}, taken: []string{"z"}, kind: freshPlace,
			want: map[ids.WorkspaceID][]string{"ws-x": {"join 1", "join 2"}, "ws-y": {"join 1"}}},
		{name: "nothing is left to answer", request: &mergestate.BatchRequest{Offered: map[ids.WorkspaceID][]string{"ws-x": {"join 1"}, "ws-y": {"join 1"}}}, taken: []string{"x"}, kind: joinPlace,
			wantLeft: map[ids.WorkspaceID][]string{"ws-y": {"join 1"}}},
		{name: "nothing was asked", taken: []string{"x"}, kind: joinPlace},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			mode := mergestate.QueueBatching{Request: tt.request}

			// Act
			answered(&mode, aLine(tt.taken...).merges, tt.kind)

			// Assert
			if (mode.Request == nil) != (tt.want == nil) || tt.want != nil && !sameOffer(mode.Request.Offered, tt.want) {
				t.Errorf("request %+v, want %v still asked", mode.Request, tt.want)
			}
			if !sameOffer(mode.LeftOut, tt.wantLeft) {
				t.Errorf("left out %v, want %v", mode.LeftOut, tt.wantLeft)
			}
		})
	}
}

// oneWaiting is a batched queue with a batch of alpha at the head and one of beta and
// gamma waiting behind it, called batch-1, and then MERGES in line.
func oneWaiting(t *testing.T, merges ...string) *batched {
	t.Helper()
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "alpha", "beta gamma")
	b.round()
	b.ahead()
	for _, name := range merges {
		b.waits(t, name)
	}
	return b
}

func TestTheLeadIsAskedAtOnceToAddWhatArrivesToAWaitingBatch(t *testing.T) {
	// Arrange
	b := oneWaiting(t, "delta", "epsilon")
	before := len(b.briefs())
	b.acts[BriefBatchAdd] = []func(){func() {
		if err := b.add("batch-1", "delta", ""); err != nil {
			t.Errorf("AddToBatch: %v", err)
		}
	}}

	// Act: epsilon is left out, so the rounds after ask nothing more.
	b.round()
	b.ahead()
	b.round()

	// Assert
	if got := b.briefs()[before:]; !slices.Equal(got, []string{BriefBatchAdd}) {
		t.Fatalf("briefs %v, want one request to add covering both merges", got)
	}
	if places := b.lastBrief(t, BriefBatchAdd)["places"]; !strings.Contains(places, "Batch `batch-1` waits with beta, gamma, and has room for 6 more. It can take `delta` (no parent), `epsilon` (no parent)") || strings.Contains(places, "A new batch") {
		t.Fatalf("places %q, want the waiting batch with its merges, its room and what it can take, and no new one", places)
	}
	if got := batchNames(*b.batchOf(t, "ws-delta")); !slices.Equal(got, []string{"beta", "gamma", "delta"}) {
		t.Fatalf("batch %v, want delta in it", got)
	}
	if mode := b.mode(t); mode.Request != nil || mode.BatchOf("ws-epsilon") != nil {
		t.Fatalf("mode %+v, want the request answered with epsilon left in line", mode)
	}
	record := false
	for _, r := range b.h.logs.Records() {
		if r.Level == "info" && r.Message == "asked the merge queue lead where the waiting merges go" && strings.Contains(fmt.Sprint(r.Context["offered"]), "batch batch-1 (beta, gamma) waits, with room for 6 more: delta, epsilon") {
			record = true
		}
	}
	if !record {
		t.Error("no record says what was offered to which batch")
	}

	// Act: another merge is a new question.
	b.waits(t, "zeta")
	b.acts[BriefBatchAdd] = []func(){func() {}}
	b.round()

	// Assert
	if got := b.briefs()[before:]; !slices.Equal(got, []string{BriefBatchAdd, BriefBatchAdd, BriefBatchChooseAgain}) {
		t.Fatalf("briefs %v, want the lead asked again once another merge waits", got)
	}
}

func TestANewBatchIsRefusedWhileOneWaitsThatCanTakeItsMerges(t *testing.T) {
	// Arrange
	b := oneWaiting(t, "delta", "epsilon")
	b.asked(t)

	// Act
	err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"delta", "epsilon"}, "another", "why")

	// Assert
	refused, ok := Refused(err)
	if !ok {
		t.Fatalf("ChooseBatch = %v, want it refused", err)
	}
	if got := refused.Fields[BatchRefusalField].(BatchRefusal).Waiting; got == nil || got.Batch != "batch-1" || got.Room != 6 || !slices.Equal(got.Merges, []string{"delta", "epsilon"}) {
		t.Fatalf("refusal %+v, want it to name batch-1, its room and what it can take", refused)
	}
	if mode := b.mode(t); len(mode.Repairing) != 1 || len(b.h.mediators.made) != 1 {
		t.Fatalf("mode %+v, mediators %v; want no batch and no mediator made", mode, b.h.mediators.made)
	}
}

func TestAFourthBatchIsRefused(t *testing.T) {
	// Arrange: beta's batch fixes its tests, and still counts.
	b := batching(t, "alpha", "beta", "gamma", "delta")
	alpha, beta, gamma := aBatch("alpha", 1, "alpha"), aBatch("beta", 2, "beta"), aBatch("gamma", 3, "gamma")
	gamma.Target = "/other"
	b.stand(t, mergestate.QueueBatching{Batch: &alpha, Repairing: []mergestate.QueueBatch{beta, gamma}})
	b.entry("beta", func(e *mergestate.MergeQueueEntry) { e.State = mergestate.MergeRemediating })
	b.asked(t)

	// Act
	err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"delta"}, "", "why")

	// Assert
	wantBatchRefusal(t, err, BatchRefusal{TooMany: []string{"alpha", "beta", "gamma"}})
}

func TestABatchThatLeftWaitingBeforeTheAnswerIsRefusedAndTheLeadAskedAnew(t *testing.T) {
	// Arrange: the batch takes the head between the request and its answer.
	b := oneWaiting(t, "delta")
	before := len(b.briefs())
	var refused error
	b.acts[BriefBatchAdd] = []func(){func() {
		b.setMode(t, func(m *mergestate.QueueBatching) {
			next := m.Repairing[0]
			m.Repairing = []mergestate.QueueBatch{*m.Batch}
			m.Repairing[0].Target = "/other"
			m.Batch = &next
		})
		refused = b.add("batch-1", "delta", "")
	}}
	b.acts[BriefBatchChoose] = []func(){b.choose(t, "delta")}

	// Act
	b.round()

	// Assert
	wantBatchRefusal(t, refused, BatchRefusal{Closed: "it is at the head of the queue, where its merges are rebased, tested and landed"})
	if got := b.briefs()[before:]; !slices.Equal(got, []string{BriefBatchAdd, BriefBatchChoose}) {
		t.Fatalf("briefs %v, want the lead asked again with what stands now", got)
	}
	if batch := b.batchOf(t, "ws-delta"); batch == nil || batch.Name != "delta" {
		t.Fatalf("delta is in %+v, want a new batch", batch)
	}
}

func TestABatchWhoseTestsWereFixedGrowsAgain(t *testing.T) {
	// Arrange: alpha and beta fail their tests, gamma lands meanwhile, and the fixed
	// batch waits in a paused queue.
	b := batching(t, "alpha", "beta", "gamma", "delta")
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.chooses(t, "alpha beta", "gamma")
	b.settle(t)
	if err := b.h.db.SetMergeQueuePaused(context.Background(), scopedKey(b.h), &mergestate.MergeQueuePause{}); err != nil {
		t.Fatal(err)
	}
	b.fixed(t, "beta")
	gates := b.gates()

	// Act
	err := b.add("batch-1", "delta", "")
	scope := RepositoryScope{ID: theRepository}
	if err := b.h.o.Unpause(context.Background(), &scope); err != nil {
		t.Fatal(err)
	}
	b.settle(t)

	// Assert
	if err != nil {
		t.Fatalf("AddToBatch = %v, want the fixed batch to take it", err)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "delta", "gamma"}) || len(b.git.landings) != 2 || b.git.tree("master") != "alpha1+base+beta1+delta1+fix+gamma1" {
		t.Fatalf("landed %v in %d landings holding %s, want delta with the fixed batch", got, len(b.git.landings), b.git.tree("master"))
	}
	if ran := b.gates() - gates; ran != 1 {
		t.Fatalf("%d test runs once it grew, want the whole batch tested once", ran)
	}
}
