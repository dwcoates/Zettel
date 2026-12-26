package merge

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

func TestSetBatching(t *testing.T) {
	tests := []struct {
		name    string
		checks  bool
		scope   RepositoryScope
		wantArm string
	}{
		{name: "a repository with a merge queue lead", checks: true, scope: RepositoryScope{ID: theRepository}},
		{name: "a repository with none", scope: RepositoryScope{ID: theRepository}, wantArm: ArmNoMergeQueueLead},
		{name: "an unregistered repository", checks: true, scope: RepositoryScope{ID: "nowhere", Dir: "/nowhere"}, wantArm: ArmUnknownRepository},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			if tt.checks {
				h = checked(t)
			}

			// Act
			err := h.o.SetBatching(context.Background(), tt.scope, true)

			// Assert
			if refused, ok := Refused(err); (tt.wantArm == "") != (err == nil) || ok && refused.Arm != tt.wantArm {
				t.Fatalf("SetBatching = %v, want arm %q", err, tt.wantArm)
			}
			mode, err := h.db.QueueBatchingOf(context.Background(), scopedKey(h))
			if err != nil {
				t.Fatal(err)
			}
			if got := mode.Enabled; got != (tt.wantArm == "") {
				t.Fatalf("enabled %v, want arm %q", got, tt.wantArm)
			}
		})
	}
}

func TestOnlyALandedBatchsUnchangedMergesConcludeUnderAHold(t *testing.T) {
	tests := []struct {
		name   string
		change func(b *batched)
		want   []ids.WorkspaceID
		// logged is the level of the record saying why one waits.
		logged string
	}{
		{name: "every merge of the batch, and no other", want: []ids.WorkspaceID{"ws-alpha", "ws-beta"}},
		{name: "none before the batch landed", change: func(b *batched) {
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Batch, m.Landed = &m.Landed[0], nil; m.Batch.LandedHead = "" })
		}},
		{name: "none while the queue is paused", change: func(b *batched) {
			if err := b.h.db.SetMergeQueuePaused(context.Background(), scopedKey(b.h), &mergestate.MergeQueuePause{}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "none while another merge holds the head", change: func(b *batched) {
			b.entry("gamma", func(e *mergestate.MergeQueueEntry) { e.State = mergestate.MergeAdmitted })
		}},
		{name: "not one with commits made since", change: func(b *batched) { b.git.commitOn("alpha", "alpha2") }, want: []ids.WorkspaceID{"ws-beta"}, logged: "info"},
		{name: "not one whose branch cannot be read", change: func(b *batched) { delete(b.git.refs, "alpha") },
			want: []ids.WorkspaceID{"ws-beta"}, logged: "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta", "gamma")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Landed = []mergestate.QueueBatch{{LandedHead: "made-1", Members: []mergestate.BatchMember{
					{Workspace: "ws-alpha", Branch: "alpha", Head: b.git.ref("alpha")}, {Workspace: "ws-beta", Branch: "beta", Head: b.git.ref("beta")}}}}
			})
			if tt.change != nil {
				tt.change(b)
			}

			// Act
			entries, err := b.h.o.concludesUnderHold(context.Background(), scopedKey(b.h))

			// Assert
			var got []ids.WorkspaceID
			for _, e := range entries {
				got = append(got, e.Workspace)
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("concludes %v (%v), want %v", got, err, tt.want)
			}
			if _, ok := dlog.FindRecord(b.h.logs.Records(), dlog.RecordQuery{Level: tt.logged, Operation: opBatching}); tt.logged != "" && !ok {
				t.Fatalf("records = %v, want why a merge waits at %s", b.h.logs.Records(), tt.logged)
			}
		})
	}
}

func TestResumeAmongAnswersTheFirstAdmittedMergeTakenBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	recordTakeBack(h, "ws-b", progressDoc{})
	recordTakeBack(h, "ws-c", progressDoc{})

	// Act
	ws, resuming := h.o.resumeAmong([]mergestate.MergeQueueEntry{admittedEntry("ws-a"), queuedEntry("ws-b"), admittedEntry("ws-c")})
	_, none := h.o.resumeAmong([]mergestate.MergeQueueEntry{admittedEntry("ws-a"), queuedEntry("ws-b")})

	// Assert
	if ws != "ws-c" || !resuming || none {
		t.Fatalf("resumeAmong = %s, %v, and %v with none; want ws-c alone", ws, resuming, none)
	}
}

func TestTheStatusOfAQueueThatDoesNotBatch(t *testing.T) {
	// Arrange
	h := checked(t)

	// Act
	queues, err := h.o.Status(context.Background(), nil)

	// Assert
	if err != nil || queues[0].Batching.On || queues[0].Batching.Batch != nil {
		t.Fatalf("Status = (%+v, %v), want batching off", queues, err)
	}
}

func TestClosestNames(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		want  []string
	}{
		{name: "sidebar-colr", names: []string{"sidebar-color", "merge-queue"}, want: []string{"sidebar-color"}},
		{name: "color", names: []string{"a-very-long-name-with-color-in-it"}, want: []string{"a-very-long-name-with-color-in-it"}},
		{name: "xyz", names: []string{"merge-queue"}},
		{name: "aaaa", names: []string{"aaab", "aabb", "aaaa1", "aaac"}, want: []string{"aaab", "aaaa1", "aaac"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := closestNames(tt.name, tt.names)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("closestNames = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTurningBatchingOnKeepsWhatRunsAsABatchOfOne(t *testing.T) {
	tests := []struct {
		name  string
		state func(e *mergestate.MergeQueueEntry)
		want  func(m mergestate.QueueBatching) bool
	}{
		{name: "the merge at the head", state: func(e *mergestate.MergeQueueEntry) { e.State = mergestate.MergeAdmitted },
			want: func(m mergestate.QueueBatching) bool {
				return m.Batch.Has("ws-alpha") && len(m.Batch.Members) == 1 && len(m.Repairing) == 0
			}},
		{name: "one fixing its tests out of line", state: func(e *mergestate.MergeQueueEntry) {
			e.State, e.Aside = mergestate.MergeRemediating, mergestate.MergeAsideTests
		},
			want: func(m mergestate.QueueBatching) bool {
				return m.Batch == nil && len(m.Repairing) == 1 && m.Repairing[0].Has("ws-alpha")
			}},
		{name: "one that only waits", state: func(*mergestate.MergeQueueEntry) {},
			want: func(m mergestate.QueueBatching) bool { return m.Batch == nil && len(m.Repairing) == 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Enabled = false })
			b.entry("alpha", tt.state)

			// Act
			err := b.h.o.SetBatching(context.Background(), RepositoryScope{ID: theRepository}, true)

			// Assert
			if mode := b.mode(t); err != nil || !mode.Enabled || !tt.want(mode) {
				t.Fatalf("SetBatching = %v, mode %+v", err, mode)
			}
		})
	}
}

func TestBatchingTurnedOffForgetsWhatItRemembered(t *testing.T) {
	// Arrange
	b := batching(t, "alpha")
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Ending, m.PassedOver, m.Request = []ids.WorkspaceID{"ws-alpha"}, map[ids.WorkspaceID]int{"ws-alpha": 1}, &mergestate.BatchRequest{Turn: "t"}
	})

	// Act
	err := b.h.o.SetBatching(context.Background(), RepositoryScope{ID: theRepository}, false)

	// Assert
	if mode := b.mode(t); err != nil || !reflect.DeepEqual(mode, mergestate.QueueBatching{}) {
		t.Fatalf("SetBatching = %v, mode %+v; want it off and empty", err, mode)
	}
}

func TestAQueueThatBatchesAdmitsOnlyItsBatchAndWhatEnds(t *testing.T) {
	tests := []struct {
		name string
		mode func(m *mergestate.QueueBatching, member func(name string) mergestate.BatchMember)
		want ids.WorkspaceID
	}{
		{name: "nothing while no batch is chosen", mode: func(*mergestate.QueueBatching, func(string) mergestate.BatchMember) {}},
		{name: "the batch's next merge past the front", want: "ws-beta", mode: func(m *mergestate.QueueBatching, member func(string) mergestate.BatchMember) {
			m.Batch = &mergestate.QueueBatch{Members: []mergestate.BatchMember{member("beta"), member("alpha")}}
		}},
		{name: "a merge that only ends before the batch", want: "ws-gamma", mode: func(m *mergestate.QueueBatching, member func(string) mergestate.BatchMember) {
			m.Ending, m.Batch = []ids.WorkspaceID{"ws-gamma"}, &mergestate.QueueBatch{Members: []mergestate.BatchMember{member("beta")}}
		}},
		{name: "a landed batch's merge before the next batch", want: "ws-gamma", mode: func(m *mergestate.QueueBatching, member func(string) mergestate.BatchMember) {
			m.Landed, m.Batch = []mergestate.QueueBatch{{LandedHead: "l", Members: []mergestate.BatchMember{member("gamma")}}}, &mergestate.QueueBatch{Members: []mergestate.BatchMember{member("beta")}}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta", "gamma")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				tt.mode(m, func(name string) mergestate.BatchMember {
					entry, _ := b.entryOf(t, ids.WorkspaceID("ws-"+name))
					return mergestate.BatchMember{Workspace: entry.Workspace, Name: name, Branch: name, Head: b.git.ref(name), EnqueuedAt: entry.EnqueuedAt}
				})
			})

			// Act
			admitted, _, found, err := b.h.o.admitFront(context.Background(), scopedKey(b.h))

			// Assert
			if err != nil || admitted != tt.want || found != (tt.want != "") {
				t.Fatalf("admitFront = (%q, %v, %v), want %q", admitted, found, err, tt.want)
			}
		})
	}
}

// joinedLongAgo has the merge of NAME stand in line since the zero instant, as a batch
// member written by hand says it does.
func (b *batched) joinedLongAgo(name string) {
	b.entry(name, func(e *mergestate.MergeQueueEntry) { e.EnqueuedAt = time.Time{} })
}

func TestTheStatusSaysWhereTheBatchStands(t *testing.T) {
	batch := mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: "ws-alpha", Name: "alpha"}}, Why: "why"}
	landed := batch
	landed.LandedHead = "abc"
	rebased := mergestate.QueueBatch{Members: []mergestate.BatchMember{{Workspace: "ws-beta", Name: "beta", Base: "base", Head: "head"}}}
	tests := []struct {
		name string
		mode mergestate.QueueBatching
		want BatchingStatus
	}{
		{name: "at the head", mode: mergestate.QueueBatching{Batch: &batch},
			want: BatchingStatus{Batch: &BatchStatus{Merges: []string{"alpha"}, Why: "why", Stage: BatchTesting}}},
		{name: "landed", mode: mergestate.QueueBatching{Landed: []mergestate.QueueBatch{landed}},
			want: BatchingStatus{Batch: &BatchStatus{Merges: []string{"alpha"}, Why: "why", Stage: BatchLanded, Landed: "abc"}}},
		{name: "repaired while the lead chooses", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{batch}, Request: &mergestate.BatchRequest{Turn: "t", AskedAt: deployStarted}},
			want: BatchingStatus{AskedAt: deployStarted, Repairing: []BatchStatus{{Merges: []string{"alpha"}, Why: "why", Stage: BatchFixingTests}}}},
		{name: "behind the head, its merges not rebased yet", mode: mergestate.QueueBatching{Batch: &batch, Repairing: []mergestate.QueueBatch{{Members: []mergestate.BatchMember{{Workspace: "ws-beta", Name: "beta"}}}}},
			want: BatchingStatus{Batch: &BatchStatus{Merges: []string{"alpha"}, Why: "why", Stage: BatchTesting}, Repairing: []BatchStatus{{Merges: []string{"beta"}, Stage: BatchRebasing}}}},
		{name: "waiting for the head", mode: mergestate.QueueBatching{Batch: &batch, Repairing: []mergestate.QueueBatch{rebased}},
			want: BatchingStatus{Batch: &BatchStatus{Merges: []string{"alpha"}, Why: "why", Stage: BatchTesting}, Repairing: []BatchStatus{{Merges: []string{"beta"}, Stage: BatchWaiting}}}},
		{name: "a choice nobody made", mode: mergestate.QueueBatching{Request: &mergestate.BatchRequest{Turn: "t", AskedAt: deployStarted, Unanswered: true}},
			want: BatchingStatus{AskedAt: deployStarted, Unanswered: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			if len(tt.want.Repairing) > 0 && tt.want.Repairing[0].Stage == BatchFixingTests {
				b.entry("alpha", func(e *mergestate.MergeQueueEntry) {
					e.State, e.Aside, e.Slot = mergestate.MergeRemediating, mergestate.MergeAsideTests, mergestate.MergeSlotFixingTests
				})
			}
			b.setMode(t, func(m *mergestate.QueueBatching) { *m = tt.mode; m.Enabled = true })
			for _, name := range []string{"alpha", "beta"} {
				b.joinedLongAgo(name)
			}
			tt.want.On = true

			// Act
			queues, err := b.h.o.Status(context.Background(), nil)

			// Assert
			if err != nil || len(queues) != 1 || !reflect.DeepEqual(queues[0].Batching, tt.want) {
				t.Fatalf("Status = (%+v, %v), want batching %+v", queues, err, tt.want)
			}
		})
	}
}

func TestTheStatusSaysTheRepairABatchIsAt(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *batched)
		brief   string
		want    BatchStage
	}{
		{name: "a conflict", arrange: func(b *batched) { b.git.conflict("beta1", "alpha1", "x.go") }, brief: BriefConflictResolve, want: BatchResolvingConflicts},
		{name: "failing tests", arrange: func(b *batched) { b.runner.script(b.dirs["ws-beta"], failingSuiteRun) }, brief: BriefBatchRepair, want: BatchFixingTests},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			b.repairs = "beta"
			tt.arrange(b)
			b.chooses(t, "alpha beta")
			var got BatchingStatus
			b.acts[tt.brief] = []func(){func() {
				queues, err := b.h.o.Status(context.Background(), nil)
				if err != nil || len(queues) != 1 {
					t.Errorf("Status = (%v, %v)", queues, err)
					return
				}
				got = queues[0].Batching
			}}

			// Act
			b.settle(t)

			// Assert
			if got.Batch == nil || got.Batch.Stage != tt.want {
				t.Fatalf("batching %+v (batch %+v) during the repair, want stage %d", got, got.Batch, tt.want)
			}
		})
	}
}

func TestABatchWaitsForAMediatorAnotherDaemonServes(t *testing.T) {
	// Arrange: the batch's mediator is served elsewhere as the batch is chosen.
	b := batching(t, "alpha", "beta")
	b.acts[BriefBatchChoose] = []func(){func() {
		b.h.standing.serve("mediator-batch-1", false)
		b.choose(t, "alpha beta")()
	}}
	b.settle(t)
	before := len(b.git.landings)
	kicked := 0
	b.h.o.onKick = func(mergestate.RepoKey) { kicked++ }

	// Act: it is taken on here.
	b.h.standing.serve("mediator-batch-1", true)
	if err := b.h.o.AdoptWorkspace(context.Background(), "mediator-batch-1"); err != nil {
		t.Fatalf("AdoptWorkspace: %v", err)
	}
	offered := kicked
	b.settle(t)

	// Assert
	if offered == 0 {
		t.Fatal("the queue was not offered again as the mediator came")
	}
	if before != 0 || len(b.git.landings) != 1 {
		t.Fatalf("%d landings before its mediator came and %d after, want none, then the batch", before, len(b.git.landings))
	}
}

// checking has B's queue held for the check of a deploy that ended.
func (b *batched) checking(t *testing.T) {
	t.Helper()
	owe(t, b.h)
	if err := b.h.o.NoteDeployEnding(context.Background(), deployStarted, deploystate.DeployFinished); err != nil {
		t.Fatal(err)
	}
}

// bases answers what each merge of the batch at the head was rebased onto, by name.
func (b *batched) bases(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	if batch := b.mode(t).Batch; batch != nil {
		for _, m := range batch.Members {
			out[m.Name] = m.Base
		}
	}
	return out
}

// approve releases the hold of B's queue: its last deploy is approved.
func (b *batched) approve(t *testing.T) {
	t.Helper()
	if err := b.h.o.ReleaseUnchangedDeploy(context.Background(), deployStarted); err != nil {
		t.Fatal(err)
	}
}

// atHead answers the batch at the head of B's queue as the status says it.
func (b *batched) atHead(t *testing.T) BatchStatus {
	t.Helper()
	queues, err := b.h.o.Status(context.Background(), nil)
	if err != nil || queues[0].Batching.Batch == nil {
		t.Fatalf("Status = (%+v, %v), want a batch at the head", queues, err)
	}
	return *queues[0].Batching.Batch
}

func TestTheNextBatchIsTestedWhileTheLastDeployIsChecked(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.git.conflict("beta1", "alpha1", "x.go")
	b.chooses(t, "alpha beta")
	b.checking(t)

	// Act
	b.settle(t)

	// Assert: chosen, rebased, its conflict resolved and tested, with nothing landed.
	if bases := b.bases(t); bases["alpha"] == "" || bases["beta"] == "" {
		t.Fatalf("bases %v, want both merges rebased", bases)
	}
	if asked := b.h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR); asked != 1 {
		t.Fatalf("%d conflict briefs, want beta's one", asked)
	}
	if b.gates() != 1 || len(b.git.landings) != 0 {
		t.Fatalf("%d test runs and %d landings under the hold, want its one test run alone", b.gates(), len(b.git.landings))
	}
	if at := b.atHead(t); at.Stage != BatchWaiting || !at.Passed {
		t.Fatalf("the batch stands at %+v, want it waiting with its tests passed", at)
	}

	// Act: the deploy is approved.
	b.approve(t)
	b.settle(t)

	// Assert
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || b.gates() != 1 {
		t.Fatalf("landed %v after %d test runs, want both on the run it passed", got, b.gates())
	}
	if asked := b.h.queue.countOrigin(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR); asked != 1 {
		t.Fatalf("%d conflict briefs once released, want none anew", asked)
	}
}

func TestABatchThatPassedUnderTheHoldTakesNoMoreMerges(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "gamma", "beta")
	b.chooses(t, "alpha gamma")
	b.checking(t)
	b.settle(t)

	// Act
	err := b.h.o.AddToBatch(context.Background(), "ws-fixer", "batch-1", []string{"beta"}, "", "same files")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "its tests passed, and it lands as it was tested") {
		t.Fatalf("AddToBatch = %v, want it refused: what passed is what lands", err)
	}
}

func TestABatchThatPassedUnderTheHoldIsTestedAgainWhenTheTargetMoved(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")
	b.checking(t)
	b.settle(t)
	b.git.commitOn("master", "remedy")

	// Act
	b.approve(t)
	b.settle(t)

	// Assert
	if b.gates() != 2 || b.git.tree("master") != "alpha1+base+beta1+remedy" {
		t.Fatalf("the main branch holds %s after %d test runs, want the batch tested again on what it lands on", b.git.tree("master"), b.gates())
	}
}

func TestABatchThatFailsItsTestsUnderTheHoldIsRepairedUnderIt(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.chooses(t, "alpha beta")
	b.checking(t)

	// Act
	b.settle(t)

	// Assert
	if n := b.prompts("mediator-batch-1", fixOrigin); n != 1 || b.gates() != 2 || len(b.git.landings) != 0 {
		t.Fatalf("%d repairs, %d test runs and %d landings, want it repaired and passed with nothing landed", n, b.gates(), len(b.git.landings))
	}

	// Act
	b.approve(t)
	b.settle(t)

	// Assert
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) || b.gates() != 2 {
		t.Fatalf("landed %v after %d test runs, want both on the run it passed", got, b.gates())
	}
}

func TestABatchRebasedAsAFixBeginsIsNotTestedUntilTheFixLanded(t *testing.T) {
	// Arrange: the lead begins its fix while beta's conflict is resolved.
	b := batching(t, "alpha", "beta")
	b.git.conflict("beta1", "alpha1", "x.go")
	b.chooses(t, "alpha beta")
	b.checking(t)
	b.acts[BriefConflictResolve] = []func(){func() {
		if _, err := b.h.db.BeginRemediationFinish(context.Background(), deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: scopedKey(b.h), StartedAt: deployStarted}); err != nil {
			t.Error(err)
		}
	}, func() {}}

	// Act
	b.settle(t)

	// Assert
	if at := b.atHead(t); b.gates() != 0 || at.Stage != BatchWaiting || at.Passed {
		t.Fatalf("%d test runs, the batch at %+v; want it rebased and waiting untested", b.gates(), at)
	}
}

func TestPreparesBatch(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, b *batched)
		want    bool
	}{
		{name: "not while the deploy that started no daemon goes on", arrange: func(t *testing.T, b *batched) { owe(t, b.h) }},
		{name: "once that deploy ended", want: true, arrange: func(t *testing.T, b *batched) { b.checking(t) }},
		{name: "in the daemon the deploy started", want: true, arrange: func(t *testing.T, b *batched) {
			owe(t, b.h)
			b.h.o.startedAt = deployStarted.Add(time.Second)
		}},
		{name: "not while the queue is paused", arrange: func(t *testing.T, b *batched) {
			b.checking(t)
			if err := b.h.db.SetMergeQueuePaused(context.Background(), scopedKey(b.h), &mergestate.MergeQueuePause{}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "not while a fix is under way", arrange: func(t *testing.T, b *batched) {
			b.checking(t)
			if _, err := b.h.db.BeginRemediationFinish(context.Background(), deploystate.RemediationFinish{Workspace: "ws-fixer", Repo: scopedKey(b.h), StartedAt: deployStarted}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha")
			tt.arrange(t, b)

			// Act
			got, err := b.h.o.preparesBatch(context.Background(), scopedKey(b.h))

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("preparesBatch = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestResumeShortOfLanding(t *testing.T) {
	tests := []struct {
		name string
		doc  progressDoc
		want bool
	}{
		{name: "rebasing", doc: progressDoc{Step: TabRebasing}, want: true},
		{name: "resolving", doc: progressDoc{Step: TabConflicts}, want: true},
		{name: "testing", doc: progressDoc{Step: TabTests}, want: true},
		{name: "fixing", doc: progressDoc{Step: TabFixes}, want: true},
		{name: "landing", doc: progressDoc{Step: TabCommitting}},
		{name: "rebasing between two test runs", doc: progressDoc{Step: TabRebasing, FixAttempt: 1}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha")
			tt.doc.Repo = string(scopedKey(b.h))
			b.entry("alpha", func(e *mergestate.MergeQueueEntry) { e.State = mergestate.MergeAdmitted })
			recordTakeBack(b.h, "ws-alpha", tt.doc)

			// Act
			_, resuming, err := b.h.o.resumeShortOfLanding(context.Background(), scopedKey(b.h))

			// Assert
			if err != nil || resuming != tt.want {
				t.Fatalf("resumeShortOfLanding = (%v, %v), want %v", resuming, err, tt.want)
			}
		})
	}
}

func TestTheRosterDrawsEachBatchWhereItStands(t *testing.T) {
	member := func(name string) []mergestate.BatchMember {
		return []mergestate.BatchMember{{Workspace: ids.WorkspaceID("ws-" + name), Name: name, Base: "base", Head: "head"}}
	}
	atHead := mergestate.QueueBatch{Name: "a", Members: member("a")}
	passed := atHead
	passed.Passed = &mergestate.BatchPass{}
	behind := mergestate.QueueBatch{Name: "b", Members: member("b"), Mediator: "m-b"}
	unrebased := mergestate.QueueBatch{Name: "b", Members: []mergestate.BatchMember{{Workspace: "ws-b", Name: "b"}}}
	tests := []struct {
		name  string
		mode  mergestate.QueueBatching
		view  batchView
		state mergestate.MergeQueueState
		ws    ids.WorkspaceID
		want  rosterBatch
	}{
		{name: "at the head", mode: mergestate.QueueBatching{Batch: &atHead}, ws: "ws-a", want: rosterBatch{step: mergeapi.BatchRunning}},
		{name: "at the head, held for the last deploy with its tests passed", mode: mergestate.QueueBatching{Batch: &passed}, view: batchView{hold: batchHold{deploy: true}}, ws: "ws-a", want: rosterBatch{step: mergeapi.BatchWaiting}},
		{name: "behind the head, rebased", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{behind}}, ws: "ws-b", want: rosterBatch{step: mergeapi.BatchWaiting, mediator: "m-b"}},
		{name: "behind the head, not rebased yet", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{unrebased}}, ws: "ws-b", want: rosterBatch{step: mergeapi.BatchRebasing}},
		{name: "behind the head, resolving a conflict", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{unrebased}}, ws: "ws-b",
			view: batchView{steps: map[ids.WorkspaceID]mergefacts.MergeStep{"ws-b": mergefacts.StepConflictResolution}}, want: rosterBatch{step: mergeapi.BatchResolvingConflicts}},
		{name: "out of line for its tests", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{behind}}, state: mergestate.MergeRemediating, ws: "ws-b", want: rosterBatch{step: mergeapi.BatchFixingTests, mediator: "m-b"}},
		{name: "landed", mode: mergestate.QueueBatching{Landed: []mergestate.QueueBatch{behind}}, ws: "ws-b", want: rosterBatch{step: mergeapi.BatchLanded}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			tt.view.entries = []mergestate.MergeQueueEntry{{Workspace: "ws-a"}, {Workspace: "ws-b", State: tt.state}}

			// Act
			got := rosterBatches(tt.mode, tt.view)

			// Assert
			if got[tt.ws] != tt.want {
				t.Fatalf("drawn %+v, want %+v", got[tt.ws], tt.want)
			}
		})
	}
}
