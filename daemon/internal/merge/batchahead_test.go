package merge

import (
	"context"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
)

// ahead gets the batches behind the head ready, as the queue's every change does.
func (b *batched) ahead() {
	b.h.o.oncePerQueue(b.h.o.batchTending, scopedKey(b.h), b.h.o.tendBatchesOnce)
}

// waiting answers the batches behind the head, each as "NAME onto BASE" of its merges.
func (b *batched) waiting(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, batch := range b.mode(t).Repairing {
		var said []string
		for _, m := range batch.Members {
			said = append(said, m.Name+" onto "+m.Base)
		}
		out = append(out, strings.Join(said, ", "))
	}
	return out
}

// batchOf answers the batch that holds the merge of WS, nil for none.
func (b *batched) batchOf(t *testing.T, ws ids.WorkspaceID) *mergestate.QueueBatch {
	t.Helper()
	mode := b.mode(t)
	return mode.BatchOf(ws)
}

// stand has the batches of MODE stand, of merges as they wait in line.
func (b *batched) stand(t *testing.T, mode mergestate.QueueBatching) {
	t.Helper()
	entries := b.entries(t)
	placed := func(batch mergestate.QueueBatch) mergestate.QueueBatch {
		batch.Members = slices.Clone(batch.Members)
		for i, m := range batch.Members {
			at := slices.IndexFunc(entries, func(e mergestate.MergeQueueEntry) bool { return e.Workspace == m.Workspace })
			batch.Members[i].EnqueuedAt = entries[at].EnqueuedAt
		}
		return batch
	}
	b.setMode(t, func(m *mergestate.QueueBatching) {
		head := placed(*mode.Batch)
		m.Batch, m.Repairing = &head, nil
		for _, behind := range mode.Repairing {
			m.Repairing = append(m.Repairing, placed(behind))
		}
	})
}

// tip is the commit the target branch stands at.
func (b *batched) tip(t *testing.T) string {
	t.Helper()
	tip, err := b.git.ResolveRef(context.Background(), b.h.targetD, "master")
	if err != nil {
		t.Fatal(err)
	}
	return tip
}

func TestTheSecondBatchIsRebasedOntoTheTargetWhileTheFirstStandsAtTheHead(t *testing.T) {
	// Arrange: gamma conflicts with alpha, which only the first batch holds, and
	// delta with gamma.
	b := batching(t, "alpha", "gamma", "delta")
	b.git.conflict("gamma1", "alpha1", "x.go")
	b.git.conflict("delta1", "gamma1", "y.go")
	b.chooses(t, "alpha", "gamma delta")
	b.round()

	// Act
	b.ahead()

	// Assert
	second := b.batchOf(t, "ws-gamma")
	if second == nil || second.Members[0].Base != b.tip(t) || second.Members[1].Head == "" {
		t.Fatalf("second batch %+v, want its first merge on the target's tip %s and its last one ready", second, b.tip(t))
	}
	if b.prompts("ws-gamma", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR) != 0 || b.prompts("ws-delta", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR) != 1 {
		t.Fatal("want only the conflict inside the batch resolved, by delta's own workspace")
	}
	if b.gates() != 0 || len(b.git.landings) != 0 {
		t.Fatalf("%d test runs and %d landings, want the batch's tests to wait for the head", b.gates(), len(b.git.landings))
	}
}

func TestTheSecondBatchIsRebasedAgainWhenTheTargetMoves(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "alpha", "beta", "gamma")
	b.round()
	b.ahead()
	before := b.tip(t)

	// Act
	b.promote(t)
	b.chain.settle(t, "the first batch landing")
	b.ahead()

	// Assert
	after := b.tip(t)
	if after == before {
		t.Fatal("the first batch never landed")
	}
	mode := b.mode(t)
	for _, ws := range []ids.WorkspaceID{"ws-beta", "ws-gamma"} {
		if batch := mode.BatchOf(ws); batch == nil {
			t.Fatalf("mode %+v, want two batches standing again", mode)
		}
	}
	if gamma := mode.BatchOf("ws-gamma"); gamma.Members[0].Base != after {
		t.Fatalf("gamma stands on %s, want the target's new tip %s", gamma.Members[0].Base, after)
	}
}

func TestEveryBatchGotReadyAheadLandsWithOneTestRunOfItsOwn(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma", "delta")
	b.chooses(t, "alpha beta", "gamma delta")
	b.round()
	b.ahead()

	// Act
	b.settle(t)

	// Assert
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "delta", "gamma"}) || len(b.git.landings) != 2 || b.gates() != 2 {
		t.Fatalf("landed %v in %d landings with %d test runs, want both batches, tested once each", got, len(b.git.landings), b.gates())
	}
}

func TestTheLeadIsAskedUntilThreeBatchesStand(t *testing.T) {
	batch := func(name string) mergestate.QueueBatch {
		return mergestate.QueueBatch{Name: name, Members: []mergestate.BatchMember{{Workspace: ids.WorkspaceID("ws-" + name), Name: name}}}
	}
	alpha, beta, gamma := batch("alpha"), batch("beta"), batch("gamma")
	tests := []struct {
		name   string
		merges []string
		mode   mergestate.QueueBatching
		// aside is the merge out of line for its batch's repair.
		aside string
		want  int
	}{
		{name: "one stands, and the merge left out of the next waits for that one", merges: []string{"alpha", "beta", "gamma"}, mode: mergestate.QueueBatching{Batch: &alpha}, want: 1},
		{name: "two stand", merges: []string{"alpha", "beta", "gamma"}, mode: mergestate.QueueBatching{Batch: &alpha, Repairing: []mergestate.QueueBatch{beta}}, want: 1},
		{name: "three stand", merges: []string{"alpha", "beta", "gamma", "delta"}, mode: mergestate.QueueBatching{Batch: &alpha, Repairing: []mergestate.QueueBatch{beta, gamma}}},
		{name: "one of three is being fixed", merges: []string{"alpha", "beta", "gamma", "delta"}, mode: mergestate.QueueBatching{Batch: &alpha, Repairing: []mergestate.QueueBatch{beta, gamma}}, aside: "beta"},
		{name: "one stands and nothing else waits", merges: []string{"alpha"}, mode: mergestate.QueueBatching{Batch: &alpha}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, tt.merges...)
			b.stand(t, tt.mode)
			if tt.aside != "" {
				b.entry(tt.aside, func(e *mergestate.MergeQueueEntry) { e.State = mergestate.MergeRemediating })
			}
			asked := 0
			b.acts[BriefBatchChoose] = []func(){func() {
				asked++
				mode := b.mode(t)
				for _, name := range tt.merges {
					if mode.BatchOf(ids.WorkspaceID("ws-"+name)) == nil {
						b.choose(t, name)()
						return
					}
				}
			}}

			// Act
			for range 4 {
				b.round()
			}

			// Assert
			if asked != tt.want {
				t.Fatalf("asked %d times, want %d", asked, tt.want)
			}
		})
	}
}

func TestTheStatusNamesTheConflictOfTheBatchBehindTheHead(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "gamma", "beta")
	b.git.conflict("beta1", "gamma1", "x.go")
	b.chooses(t, "alpha", "gamma beta")
	b.round()
	b.round()
	var got []BatchStatus
	b.acts[BriefConflictResolve] = []func(){func() {
		queues, err := b.h.o.Status(context.Background(), nil)
		if err != nil {
			t.Errorf("Status: %v", err)
			return
		}
		got = queues[0].Batching.Repairing
	}}

	// Act
	b.ahead()

	// Assert
	if len(got) != 1 || got[0].Stage != BatchResolvingConflicts || got[0].Resolving != "beta" {
		t.Fatalf("batches behind the head %+v, want one resolving beta's conflicts", got)
	}
}

func TestABatchThatReachesTheHeadMidRebaseWaitsForThatRebase(t *testing.T) {
	// Arrange: the batch takes the head while beta's workspace resolves its conflict.
	b := batching(t, "alpha", "gamma", "beta")
	b.git.conflict("beta1", "gamma1", "x.go")
	b.chooses(t, "alpha", "gamma beta")
	b.round()
	b.round()
	b.acts[BriefConflictResolve] = []func(){func() {
		b.setMode(t, func(m *mergestate.QueueBatching) {
			head := m.Repairing[0]
			m.Batch, m.Repairing = &head, []mergestate.QueueBatch{*m.Batch}
		})
		if ran, err := b.h.o.pumpOnce(context.Background(), scopedKey(b.h)); ran || err != nil {
			t.Errorf("pumpOnce = (%v, %v), want the head to wait for its merge's own rebase", ran, err)
		}
	}}

	// Act
	b.ahead()
	b.settle(t)

	// Assert
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "gamma"}) || b.prompts("ws-beta", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR) != 1 {
		t.Fatalf("landed %v, want both batches, beta's conflict resolved once", got)
	}
}

func TestAMergeGivenUpBehindTheHeadLeavesTheRestOfItsBatch(t *testing.T) {
	// Arrange: gamma's own workspace gives its merge up from its conflict turn.
	b := batching(t, "alpha", "beta", "gamma", "delta")
	b.git.conflict("gamma1", "beta1", "x.go")
	b.chooses(t, "alpha", "beta gamma delta")
	b.round()
	b.round()
	gaveUp := make(chan error, 1)
	b.acts[BriefConflictResolve] = []func(){func() {
		b.h.o.mu.Lock()
		r := b.h.o.runsByWorkspace["ws-gamma"]
		b.h.o.mu.Unlock()
		// The turn runs on until the word stops its merge's run, which GiveUp waits out.
		go func() { gaveUp <- b.h.o.GiveUp(context.Background(), "ws-gamma", "it cannot stand beside beta") }()
		<-r.ctx.Done()
	}}

	// Act
	b.ahead()
	err := <-gaveUp
	b.ahead()

	// Assert
	batch := b.batchOf(t, "ws-delta")
	if err != nil || slices.Contains(b.line(), "gamma") || batch == nil || batch.Members[len(batch.Members)-1].Head == "" {
		t.Fatalf("GiveUp = %v, line %v with batch %+v, want gamma off the queue and delta ready behind beta", err, b.line(), batch)
	}
}

func TestAConflictCutBehindTheHeadIsGoneOnWith(t *testing.T) {
	tests := []struct {
		name string
		// cut stops the run of beta, whose workspace resolves its conflict.
		cut func(t *testing.T, b *batched)
		// restored undoes what CUT did.
		restored func(t *testing.T, b *batched)
	}{
		{name: "by the daemon's exit", cut: func(t *testing.T, b *batched) {
			b.h.o.mu.Lock()
			defer b.h.o.mu.Unlock()
			r := b.h.o.runsByWorkspace["ws-beta"]
			r.suspendLocked(suspendExit)
			r.cancel(errDaemonExiting)
		}},
		{name: "by its workspace being disabled", cut: func(t *testing.T, b *batched) {
			setDisabled(t, b.h, "ws-beta", true)
			b.h.o.mu.Lock()
			defer b.h.o.mu.Unlock()
			b.h.o.runsByWorkspace["ws-beta"].cancel(context.Canceled)
		}, restored: func(t *testing.T, b *batched) { setDisabled(t, b.h, "ws-beta", false) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "gamma", "beta")
			b.git.conflict("beta1", "gamma1", "x.go")
			b.chooses(t, "alpha", "gamma beta")
			b.round()
			b.round()
			b.acts[BriefConflictResolve] = []func(){func() { tt.cut(t, b) }, func() {}}
			b.ahead()
			if batch := b.batchOf(t, "ws-beta"); !slices.Contains(b.line(), "beta") || batch == nil || batch.Members[1].Head != "" {
				t.Fatalf("line %v with batch %+v, want beta in line, not yet ready", b.line(), batch)
			}

			// Act
			if tt.restored != nil {
				tt.restored(t, b)
			}
			b.ahead()

			// Assert
			if batch := b.batchOf(t, "ws-beta"); batch == nil || batch.Members[1].Head == "" {
				t.Fatalf("batch %+v, want beta's rebase finished and the batch ready", batch)
			}
		})
	}
}

func TestAMergeAddedToAWaitingBatchIsRebasedAtOnceOntoItsLastMerge(t *testing.T) {
	// Arrange: beta and gamma conflict, which is resolved once; so do gamma and delta.
	b := batching(t, "alpha", "beta", "gamma", "delta")
	b.git.conflict("gamma1", "beta1", "x.go")
	b.git.conflict("delta1", "gamma1", "y.go")
	b.chooses(t, "alpha", "beta gamma")
	b.round()
	b.ahead()
	before := *b.batchOf(t, "ws-beta")
	var during BatchStage
	b.acts[BriefConflictResolve] = []func(){func() {
		queues, err := b.h.o.Status(context.Background(), nil)
		if err != nil {
			t.Errorf("Status: %v", err)
			return
		}
		during = queues[0].Batching.Repairing[0].Stage
	}}

	// Act
	err := b.add("batch-1", "delta", "")
	b.ahead()

	// Assert
	got := b.batchOf(t, "ws-delta")
	if err != nil || got == nil || len(got.Members) != 3 {
		t.Fatalf("AddToBatch = %v with batch %+v, want delta behind gamma", err, got)
	}
	if got.Members[0] != before.Members[0] || got.Members[1].Base != before.Members[1].Base || got.Members[1].Head != before.Members[1].Head {
		t.Fatalf("members %+v, want the two it held left as they were: %+v", got.Members, before.Members)
	}
	if got.Members[1].MergeCommit == "" || got.Members[2].Base != got.Members[1].MergeCommit || got.Members[2].Head == "" {
		t.Fatalf("members %+v, want delta on gamma's merge commit", got.Members)
	}
	conflicts := conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR
	if b.prompts("ws-gamma", conflicts) != 1 || b.prompts("ws-delta", conflicts) != 1 || during != BatchResolvingConflicts {
		t.Fatalf("stage %d during delta's conflict, want gamma's resolved once and delta's by its own workspace, the batch active meanwhile", during)
	}
	queues, err := b.h.o.Status(context.Background(), nil)
	if err != nil || queues[0].Batching.Repairing[0].Stage != BatchWaiting {
		t.Fatalf("Status = (%+v, %v), want the batch waiting again", queues, err)
	}
}

func TestABatchBehindTheHeadIsNotRebased(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, b *batched)
	}{
		{name: "while the queue is paused", arrange: func(t *testing.T, b *batched) {
			if err := b.h.db.SetMergeQueuePaused(context.Background(), scopedKey(b.h), &mergestate.MergeQueuePause{}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "while its merge's workspace is held by another lease", arrange: func(t *testing.T, b *batched) {
			if _, err := b.h.db.AcquireLeaseAs(context.Background(), "ws-beta", "other", sessionstate.HolderRestart, sessionstate.PolicyHold); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "while batching is off", arrange: func(t *testing.T, b *batched) {
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Enabled = false })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			b.stand(t, mergestate.QueueBatching{
				Batch:     &mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: "ws-alpha", Name: "alpha"}}},
				Repairing: []mergestate.QueueBatch{{Members: []mergestate.BatchMember{{Workspace: "ws-beta", Name: "beta"}}}},
			})
			tt.arrange(t, b)

			// Act
			b.ahead()

			// Assert
			if got := b.waiting(t); !slices.Equal(got, []string{"beta onto "}) {
				t.Fatalf("waiting %v, want beta left as it is", got)
			}
		})
	}
}

func TestAMergeTheTargetCarriesLeavesTheBatchBehindTheHead(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "alpha", "beta gamma")
	b.round()
	b.round()
	b.git.branch("beta")

	// Act
	b.ahead()

	// Assert
	mode := b.mode(t)
	if !slices.Contains(mode.Ending, "ws-beta") || mode.BatchOf("ws-beta") != nil || mode.BatchOf("ws-gamma") == nil {
		t.Fatalf("mode %+v, want beta left to conclude and gamma still in its batch", mode)
	}
}

func TestWaitingBatchesPutsAFixedOneFirst(t *testing.T) {
	// Arrange
	member := func(name string) []mergestate.BatchMember {
		return []mergestate.BatchMember{{Workspace: ids.WorkspaceID("ws-" + name), Name: name}}
	}
	mode := mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{
		{Name: "chosen", Members: member("a")}, {Name: "fixed", Members: member("b"), Repaired: true}, {Name: "being-fixed", Members: member("c")}, {Name: "gone", Members: member("d")}}}
	entries := []mergestate.MergeQueueEntry{{Workspace: "ws-a"}, {Workspace: "ws-b"}, {Workspace: "ws-c", State: mergestate.MergeRemediating}}

	// Act
	var got []string
	for _, b := range waitingBatches(mode, entries) {
		got = append(got, b.Name)
	}

	// Assert
	if !slices.Equal(got, []string{"fixed", "chosen"}) {
		t.Fatalf("waitingBatches = %v, want the fixed one, then the one chosen", got)
	}
}
