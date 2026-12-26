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
			b := batching(t, "alpha")
			b.setMode(t, func(m *mergestate.QueueBatching) {
				m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
			})
			tt.arrange(t, b)

			// Act
			err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"alpha"}, "lisp-fixes", "why")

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
			b := batching(t, "alpha")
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
			err := b.h.o.ChooseBatch(context.Background(), lead, []string{"alpha"}, "lisp-fixes", "why")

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
