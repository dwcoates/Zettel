package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
)

func TestABatchIsGivenTheMediatorTheLeadNames(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	var chosen mergestate.QueueBatching
	b.acts[BriefBatchChoose] = []func(){func() {
		if err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"alpha", "beta"}, "lisp-fixes", "one subsystem"); err != nil {
			t.Errorf("ChooseBatch: %v", err)
		}
		chosen = b.mode(t)
	}, func() {}}

	// Act
	b.round()

	// Assert
	if !slices.Equal(b.h.mediators.made, []string{"lisp-fixes"}) {
		t.Fatalf("made %v, want the one mediator the lead named", b.h.mediators.made)
	}
	if chosen.Batch == nil || chosen.Batch.Mediator != "mediator-lisp-fixes" || chosen.Batch.Name != "lisp-fixes" || chosen.Making != nil {
		t.Fatalf("mode %+v (batch %+v), want the batch recorded with its mediator", chosen, chosen.Batch)
	}
	if !slices.Equal(chosen.Mediators, []ids.WorkspaceID{"mediator-lisp-fixes"}) {
		t.Fatalf("mediators %v, want the one to close later", chosen.Mediators)
	}
}

func TestAMediatorNoBatchIsGivenIsTakenBack(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, b *batched)
		check   func(t *testing.T, err error)
		undone  []ids.WorkspaceID
	}{
		{name: "a name that cannot be taken", arrange: func(_ *testing.T, b *batched) {
			b.h.mediators.createErr = &MediatorNameError{Why: "a branch has it"}
		}, check: func(t *testing.T, err error) { wantBatchRefusal(t, err, BatchRefusal{Name: "a branch has it"}) }},
		{name: "a create that fails", arrange: func(_ *testing.T, b *batched) {
			b.h.mediators.createErr = errors.New("the disk is full")
		}, check: func(t *testing.T, err error) {
			if _, refused := Refused(err); err == nil || refused {
				t.Fatalf("ChooseBatch = %v, want the failure answered", err)
			}
		}},
		{name: "a queue that wants no batch by then", arrange: func(t *testing.T, b *batched) {
			b.h.mediators.onCreate = func() { b.setMode(t, func(m *mergestate.QueueBatching) { m.Request = nil }) }
		}, check: func(t *testing.T, err error) { wantBatchRefusal(t, err, BatchRefusal{NotAsked: true}) },
			undone: []ids.WorkspaceID{"mediator-lisp-fixes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
			})
			tt.arrange(t, b)

			// Act
			err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"alpha", "beta"}, "lisp-fixes", "why")

			// Assert
			tt.check(t, err)
			if mode := b.mode(t); mode.Batch != nil || mode.Making != nil || len(mode.Mediators) != 0 {
				t.Fatalf("mode %+v, want no batch and no mediator left recorded", mode)
			}
			if !slices.Equal(b.h.mediators.undone, tt.undone) {
				t.Fatalf("undone %v, want %v", b.h.mediators.undone, tt.undone)
			}
		})
	}
}

func TestAMediatorAStoppedDaemonLeftIsRemovedByTheNextChoice(t *testing.T) {
	lead := ids.WorkspaceID("ws-fixer")
	tests := []struct {
		name string
		// left is the workspace that stands under the name being made, nil for none.
		left   func(making mergestate.MediatorMaking) *workspacestate.Workspace
		undone []ids.WorkspaceID
	}{
		{name: "one was made", left: func(m mergestate.MediatorMaking) *workspacestate.Workspace {
			return &workspacestate.Workspace{ID: "left", Name: m.Name, Parent: &lead, CreatedAt: m.At}
		}, undone: []ids.WorkspaceID{"left"}},
		{name: "none was made", left: func(mergestate.MediatorMaking) *workspacestate.Workspace { return nil }},
		{name: "the name is an older workspace's", left: func(m mergestate.MediatorMaking) *workspacestate.Workspace {
			return &workspacestate.Workspace{ID: "left", Name: m.Name, Parent: &lead, CreatedAt: m.At.Add(-1)}
		}},
		{name: "the name is a followed child's", left: func(m mergestate.MediatorMaking) *workspacestate.Workspace {
			return &workspacestate.Workspace{ID: "left", Name: m.Name, Parent: &lead, ParentFollows: true, CreatedAt: m.At}
		}},
		{name: "the name is another parent's child", left: func(m mergestate.MediatorMaking) *workspacestate.Workspace {
			return &workspacestate.Workspace{ID: "left", Name: m.Name, CreatedAt: m.At}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			making := mergestate.MediatorMaking{Name: "half-made", At: b.h.clock()}
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Request, m.Making = &mergestate.BatchRequest{Turn: "t", AskedAt: making.At}, &making
			})
			if left := tt.left(making); left != nil {
				b.h.db.mu.Lock()
				b.h.db.workspaces[left.ID] = *left
				b.h.db.mu.Unlock()
			}

			// Act
			err := b.h.o.ChooseBatch(context.Background(), lead, []string{"alpha", "beta"}, "lisp-fixes", "why")

			// Assert
			if err != nil {
				t.Fatalf("ChooseBatch: %v", err)
			}
			if !slices.Equal(b.h.mediators.undone, tt.undone) {
				t.Fatalf("undone %v, want %v", b.h.mediators.undone, tt.undone)
			}
		})
	}
}

func TestMediatorsDone(t *testing.T) {
	batch := func(name string) mergestate.QueueBatch {
		return mergestate.QueueBatch{Mediator: ids.WorkspaceID("m-" + name), Members: []mergestate.BatchMember{{Workspace: ids.WorkspaceID("ws-" + name), Name: name}}}
	}
	head := batch("a")
	tests := []struct {
		name string
		mode mergestate.QueueBatching
		want []ids.WorkspaceID
	}{
		{name: "the head's is needed", mode: mergestate.QueueBatching{Batch: &head}},
		{name: "a repaired batch's is needed", mode: mergestate.QueueBatching{Repairing: []mergestate.QueueBatch{head}}},
		{name: "a landed batch's is needed while a merge concludes", mode: mergestate.QueueBatching{Landed: []mergestate.QueueBatch{head}}},
		{name: "a landed batch's is done once its merges left", mode: mergestate.QueueBatching{Landed: []mergestate.QueueBatch{batch("gone")}, Mediators: []ids.WorkspaceID{"m-gone"}}, want: []ids.WorkspaceID{"m-a", "m-gone"}},
		{name: "one of no batch is done", want: []ids.WorkspaceID{"m-a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			tt.mode.Mediators = append([]ids.WorkspaceID{"m-a"}, tt.mode.Mediators...)

			// Act
			got := mediatorsDone(tt.mode, []mergestate.MergeQueueEntry{{Workspace: "ws-a"}})

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("mediatorsDone = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestABatchsMediatorClosesOnceTheQueueGoesOn(t *testing.T) {
	// Arrange: the queue is paused as the batch lands.
	b := batching(t, "alpha", "beta")
	b.chooses(t, "alpha beta")
	b.h.mediators.onCreate = nil
	entered, release := b.runner.hold(b.dirs["ws-beta"])
	b.round()
	b.promote(t)
	done := admitAsync(b.h, context.Background())
	receiveWithin(t, entered, "the batch's tests starting")
	if err := b.h.db.SetMergeQueuePaused(context.Background(), scopedKey(b.h), &mergestate.MergeQueuePause{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := receiveWithin(t, done, "the batch ending its pass"); err != nil {
		t.Fatal(err)
	}
	b.settle(t)
	held := slices.Clone(b.h.mediators.closed)

	// Act
	scope := RepositoryScope{ID: theRepository}
	err := b.h.o.Unpause(context.Background(), &scope)
	b.settle(t)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 0 || !slices.Equal(b.h.mediators.closed, []ids.WorkspaceID{"mediator-batch-1"}) {
		t.Fatalf("closed %v under the hold and %v after it, want the mediator closed once the queue goes on", held, b.h.mediators.closed)
	}
	if left := b.mode(t).Mediators; len(left) != 0 {
		t.Fatalf("mediators %v, want none left to close", left)
	}
}

func TestClosingAMediator(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *batched)
		// level and message are the record it leaves.
		level   string
		message string
		left    bool
	}{
		{name: "done", arrange: func(*batched) {}, level: "info", message: "closed a batch's mediator, its batch done"},
		{name: "closed already", arrange: func(b *batched) { b.finish("m-a") }, level: "info", message: "a done batch's mediator was closed already"},
		{name: "purged already", arrange: func(b *batched) {
			b.h.db.mu.Lock()
			delete(b.h.db.workspaces, "m-a")
			b.h.db.mu.Unlock()
		}, level: "info", message: "a done batch's mediator was closed already"},
		{name: "it must stay open for now", arrange: func(b *batched) { b.h.mediators.closeErr = &MediatorBusyError{Why: "a child is open"} },
			level: "info", message: "a done batch's mediator cannot close yet; the queue's next change tries again", left: true},
		{name: "the close fails", arrange: func(b *batched) { b.h.mediators.closeErr = errors.New("the disk is full") },
			level: "error", message: "a done batch's mediator could not be closed; the queue's next change tries again", left: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t)
			b.h.db.mu.Lock()
			b.h.db.workspaces["m-a"] = workspacestate.Workspace{ID: "m-a", Name: "a", Repo: theRepository}
			b.h.db.mu.Unlock()
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Mediators = []ids.WorkspaceID{"m-a"} })
			tt.arrange(b)

			// Act
			b.h.o.closeMediators(scopedKey(b.h), []ids.WorkspaceID{"m-a"})
			b.chain.settle(t, "the mediator's close")

			// Assert
			if got := len(b.mode(t).Mediators) == 1; got != tt.left {
				t.Fatalf("still to close: %v, want %v", got, tt.left)
			}
			if _, found := dlog.FindRecord(b.h.logs.Records(), dlog.RecordQuery{Level: tt.level, Operation: opBatching, Message: tt.message}); !found {
				t.Fatalf("records %+v, want %q", b.h.logs.Records(), tt.message)
			}
		})
	}
}

// finish marks WS closed.
func (b *batched) finish(ws ids.WorkspaceID) {
	b.h.db.mu.Lock()
	defer b.h.db.mu.Unlock()
	record := b.h.db.workspaces[ws]
	record.Finished = true
	b.h.db.workspaces[ws] = record
}

func TestAMediatorClosedUnderItsBatchIsReopenedToRepairIt(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.chooses(t, "alpha beta")
	b.h.mediators.onCreate = func() { b.finish("mediator-batch-1") }

	// Act
	b.settle(t)

	// Assert
	if !slices.Contains(b.h.checks.reopened, ids.WorkspaceID("mediator-batch-1")) {
		t.Fatalf("reopened %v, want the batch's mediator", b.h.checks.reopened)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("landed %v, want both once repaired", got)
	}
}

func TestABatchWithNoMediatorIsTheLeadsToRepair(t *testing.T) {
	// Arrange: the batch was chosen in a build that made no mediators.
	b := batching(t, "alpha", "beta")
	b.leadRepairs = true
	b.repairs = "beta"
	b.runner.script(b.dirs["ws-beta"], failingSuiteRun)
	b.chooses(t, "alpha beta")
	b.round()
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Batch.Mediator = "" })

	// Act
	b.settle(t)

	// Assert
	if n := len(submissionsTo(b.h, "ws-fixer", BriefBatchRepair+" ")); n != 1 {
		t.Fatalf("the lead was handed %d repairs, want the failing tests", n)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("landed %v, want both once repaired", got)
	}
}

func TestAMediatorDropsOnlyAMergeOfItsOwnBatch(t *testing.T) {
	aside := mergestate.QueueBatch{Mediator: "m-other", Members: []mergestate.BatchMember{{Workspace: "ws-beta", Name: "beta"}}}
	tests := []struct {
		name  string
		by    ids.WorkspaceID
		check func(t *testing.T, err error)
		left  []string
	}{
		{name: "its own batch's", by: "m-other", check: func(t *testing.T, err error) {
			if err != nil {
				t.Fatalf("DropFromBatch: %v", err)
			}
		}, left: []string{"alpha"}},
		{name: "another batch's", by: "m-own", check: func(t *testing.T, err error) {
			wantBatchRefusal(t, err, BatchRefusal{Merges: []RefusedBatchMerge{{Name: "beta", Why: "no batch holds a merge under this name"}}})
		}, left: []string{"alpha", "beta"}},
		{name: "a child of the lead that is no mediator", by: "m-none", check: func(t *testing.T, err error) {
			if refused, ok := Refused(err); !ok || refused.Arm != ArmNotMergeQueueLead {
				t.Fatalf("DropFromBatch = %v, want it refused as no lead's", err)
			}
		}, left: []string{"alpha", "beta"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := batching(t, "alpha", "beta")
			lead := ids.WorkspaceID("ws-fixer")
			b.h.db.mu.Lock()
			for _, id := range []ids.WorkspaceID{"m-own", "m-other", "m-none"} {
				b.h.db.workspaces[id] = workspacestate.Workspace{ID: id, Name: string(id), Repo: theRepository, Parent: &lead}
			}
			b.h.db.mu.Unlock()
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Mediators = []ids.WorkspaceID{"m-own", "m-other"}
				m.Repairing = []mergestate.QueueBatch{aside}
			})

			// Act
			err := b.h.o.DropFromBatch(context.Background(), tt.by, "beta", "it cannot land")

			// Assert
			tt.check(t, err)
			if got := b.line(); !slices.Equal(got, tt.left) {
				t.Fatalf("queue %v, want %v", got, tt.left)
			}
		})
	}
}

func TestABatchOfOneIsItsMergesOwnWorkspacesToRepair(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.repairs = "alpha"
	b.runner.script(b.dirs["ws-alpha"], failingSuiteRun)
	b.chooses(t, "alpha")

	// Act
	b.settle(t)
	aside := b.mode(t)
	b.fixed(t, "alpha")
	b.settle(t)

	// Assert
	if batch := aside.BatchOf("ws-alpha"); batch == nil || batch.Name != "alpha" || batch.Mediator != "" || len(b.h.mediators.made) != 0 {
		t.Fatalf("batch %+v, mediators %v; want one that goes by its merge's name and has none", batch, b.h.mediators.made)
	}
	if own, lead := b.prompts("ws-alpha", fixOrigin), b.prompts("ws-fixer", fixOrigin); own != 1 || lead != 0 {
		t.Fatalf("alpha was handed %d repairs and the lead %d, want alpha its own one", own, lead)
	}
	if got := b.landed(t); !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("landed %v, want alpha once it repaired its tests", got)
	}
}

func TestTheMergeThatMakesABatchTwoMakesItsMediator(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "alpha", "beta")
	b.round()
	b.ahead()
	chosenAt := b.batchOf(t, "ws-beta").ChosenAt

	// Act
	err := b.add("beta", "gamma", "lisp-fixes")

	// Assert
	mode := b.mode(t)
	batch := mode.BatchOf("ws-gamma")
	if err != nil || batch == nil || batch.Name != "lisp-fixes" || batch.Mediator != "mediator-lisp-fixes" || !slices.Equal(batchNames(*batch), []string{"beta", "gamma"}) || !batch.ChosenAt.Equal(chosenAt) {
		t.Fatalf("AddToBatch = %v with batch %+v, want beta's batch under its mediator", err, batch)
	}
	if mode.Making != nil || !slices.Equal(mode.Mediators, []ids.WorkspaceID{"mediator-lisp-fixes"}) {
		t.Fatalf("making %+v, mediators %v; want the one made, to close later", mode.Making, mode.Mediators)
	}

	// Act: the batch lands, and leaves nothing for its mediator.
	b.settle(t)

	// Assert
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "beta", "gamma"}) || !slices.Equal(b.h.mediators.closed, []ids.WorkspaceID{"mediator-lisp-fixes"}) {
		t.Fatalf("landed %v and closed %v, want all landed and the mediator closed", got, b.h.mediators.closed)
	}
}

func TestAnAddThatCannotMakeItsMediatorChangesNothing(t *testing.T) {
	refused := func(want BatchRefusal) func(*testing.T, error) {
		return func(t *testing.T, err error) { wantBatchRefusal(t, err, want) }
	}
	tests := []struct {
		name string
		// to is the batch added to: beta's, of one, or batch-1 of several.
		to, mediator string
		arrange      func(t *testing.T, b *batched)
		check        func(t *testing.T, err error)
		made         []string
		undone       []ids.WorkspaceID
	}{
		{name: "no name for a batch of one", to: "delta", check: refused(BatchRefusal{Name: "batch delta has no mediator, and gets one with the merges added to it: name it"}), made: []string{"batch-1"}},
		{name: "a name for a batch that has its mediator", to: "batch-1", mediator: "another", check: refused(BatchRefusal{Name: "batch batch-1 has its mediator already, so no name goes with merges added to it"}), made: []string{"batch-1"}},
		{name: "a name another batch goes by", to: "delta", mediator: "batch-1", check: refused(BatchRefusal{Name: "a batch goes by the name batch-1 already"}), made: []string{"batch-1"}},
		{name: "a name that cannot be taken", to: "delta", mediator: "taken", arrange: func(_ *testing.T, b *batched) {
			b.h.mediators.createErr = &MediatorNameError{Why: "a branch has it"}
		}, check: refused(BatchRefusal{Name: "a branch has it"}), made: []string{"batch-1"}},
		{name: "a create that fails", to: "delta", mediator: "fixes", arrange: func(_ *testing.T, b *batched) {
			b.h.mediators.createErr = errors.New("the disk is full")
		}, check: func(t *testing.T, err error) {
			if _, isRefusal := Refused(err); err == nil || isRefusal {
				t.Fatalf("AddToBatch = %v, want the failure answered", err)
			}
		}, made: []string{"batch-1"}},
		{name: "a batch that went to work as its mediator was made", to: "delta", mediator: "fixes", arrange: func(t *testing.T, b *batched) {
			b.h.mediators.onCreate = func() {
				b.setMode(t, func(m *mergestate.QueueBatching) {
					at := slices.IndexFunc(m.Repairing, func(q mergestate.QueueBatch) bool { return q.Name == "delta" })
					head := *m.Batch
					m.Batch = &m.Repairing[at]
					m.Repairing = append(slices.Delete(slices.Clone(m.Repairing), at, at+1), head)
				})
			}
		}, check: refused(BatchRefusal{Closed: "it is at the head of the queue, where its merges are rebased, tested and landed"}),
			made: []string{"batch-1", "fixes"}, undone: []ids.WorkspaceID{"mediator-fixes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: alpha is at the head, and beta with gamma, and delta alone, wait.
			b := batching(t, "alpha", "beta", "gamma", "delta", "epsilon")
			alpha, two, one := aBatch("alpha", 1, "alpha"), aBatch("batch-1", 2, "beta", "gamma"), aBatch("delta", 3, "delta")
			two.Mediator = "mediator-batch-1"
			b.stand(t, mergestate.QueueBatching{Batch: &alpha, Repairing: []mergestate.QueueBatch{two, one}})
			b.setMode(t, func(m *mergestate.QueueBatching) { m.Mediators = []ids.WorkspaceID{"mediator-batch-1"} })
			b.h.mediators.made = []string{"batch-1"}
			if tt.arrange != nil {
				tt.arrange(t, b)
			}

			// Act
			err := b.add(tt.to, "epsilon", tt.mediator)

			// Assert
			tt.check(t, err)
			mode := b.mode(t)
			if mode.BatchOf("ws-epsilon") != nil || mode.BatchOf("ws-delta").Name != "delta" || mode.BatchOf("ws-delta").Mediator != "" {
				t.Fatalf("mode %+v, want both batches as they were", mode)
			}
			if mode.Making != nil || !slices.Equal(mode.Mediators, []ids.WorkspaceID{"mediator-batch-1"}) {
				t.Fatalf("making %+v, mediators %v; want no mediator without a batch", mode.Making, mode.Mediators)
			}
			if !slices.Equal(b.h.mediators.made, tt.made) || !slices.Equal(b.h.mediators.undone, tt.undone) {
				t.Fatalf("made %v and undid %v, want %v and %v", b.h.mediators.made, b.h.mediators.undone, tt.made, tt.undone)
			}
		})
	}
}

func TestAMediatorAStoppedDaemonLeftIsRemovedByTheNextAdd(t *testing.T) {
	// Arrange: a daemon stopped after making the mediator of an add it never recorded.
	b := batching(t, "alpha", "beta", "gamma")
	alpha, beta := aBatch("alpha", 1, "alpha"), aBatch("beta", 2, "beta")
	b.stand(t, mergestate.QueueBatching{Batch: &alpha, Repairing: []mergestate.QueueBatch{beta}})
	making, lead := mergestate.MediatorMaking{Name: "half-made", At: b.h.clock()}, ids.WorkspaceID("ws-fixer")
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Making = &making })
	b.h.db.mu.Lock()
	b.h.db.workspaces["left"] = workspacestate.Workspace{ID: "left", Name: making.Name, Parent: &lead, CreatedAt: making.At}
	b.h.db.mu.Unlock()

	// Act
	err := b.add("beta", "gamma", "fixes")

	// Assert
	if err != nil || !slices.Equal(b.h.mediators.undone, []ids.WorkspaceID{"left"}) {
		t.Fatalf("AddToBatch = %v, undone %v; want the one left behind removed", err, b.h.mediators.undone)
	}
	if mode := b.mode(t); mode.Making != nil || mode.BatchOf("ws-gamma").Mediator != "mediator-fixes" {
		t.Fatalf("mode %+v, want the batch under its new mediator", mode)
	}
}

func TestABatchThatShrinksToOneKeepsItsMediator(t *testing.T) {
	// Arrange: the batch's tests fail once another merge joined the one it shrank to.
	b := batching(t, "alpha", "beta", "gamma")
	b.chooses(t, "alpha", "beta gamma")
	b.round()
	b.ahead()

	// Act
	err := b.h.o.DropFromBatch(context.Background(), "ws-fixer", "beta", "it undoes the other")
	shrunk := *b.batchOf(t, "ws-gamma")
	left := batchView{entries: b.entries(t)}.held(shrunk)
	b.waits(t, "delta")
	b.ahead()
	named := b.add("batch-1", "delta", "another")
	added := b.add("batch-1", "delta", "")
	b.repairs = "delta"
	b.runner.script(b.dirs["ws-delta"], failingSuiteRun)
	b.settle(t)

	// Assert
	if err != nil || shrunk.Mediator != "mediator-batch-1" || shrunk.Name != "batch-1" || left != 1 {
		t.Fatalf("DropFromBatch = %v leaving %d merges of %+v, want gamma under its mediator", err, left, shrunk)
	}
	wantBatchRefusal(t, named, BatchRefusal{Name: "batch batch-1 has its mediator already, so no name goes with merges added to it"})
	if n := b.prompts("mediator-batch-1", fixOrigin); added != nil || n != 1 || len(b.h.mediators.made) != 1 {
		t.Fatalf("AddToBatch = %v, its mediator handed %d repairs, %v made; want the one mediator to repair it", added, n, b.h.mediators.made)
	}
	b.promptedOwn(t)
	if got := b.landed(t); !slices.Equal(got, []string{"alpha", "delta", "gamma"}) {
		t.Fatalf("landed %v, want the batch once repaired", got)
	}
}
