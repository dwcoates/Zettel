package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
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
			if got := batchingOf(t, h).Enabled; got != (tt.wantArm == "") {
				t.Fatalf("enabled %v after %v", got, err)
			}
		})
	}
}

func TestBatchingTurnedOffForgetsWhatItRemembered(t *testing.T) {
	// Arrange
	h := batching(t, "alpha")
	setMode(t, h, func(m *wsm.QueueBatching) {
		m.Alone, m.Direct = []ids.WorkspaceID{"ws-alpha"}, []ids.WorkspaceID{"ws-alpha"}
	})

	// Act
	err := h.o.SetBatching(context.Background(), RepositoryScope{ID: theRepository}, false)

	// Assert
	if mode := batchingOf(t, h); err != nil || mode.Enabled || len(mode.Alone)+len(mode.Direct) != 0 {
		t.Fatalf("SetBatching = %v, mode %+v; want it off and empty", err, mode)
	}
}

func TestBatchVersion(t *testing.T) {
	member := func(part, line string) wsm.BatchMember {
		return wsm.BatchMember{Name: "m", Part: part, ChangelogLine: line}
	}
	tests := []struct {
		name             string
		members          []wsm.BatchMember
		wantPart, wantLn string
	}{
		{name: "the highest part, every line", members: []wsm.BatchMember{member("patch", "a."), member("minor", "b"), member("patch", "c.")}, wantPart: "minor", wantLn: "a; b; c"},
		{name: "one with no line by its name", members: []wsm.BatchMember{member("patch", "a"), member("", "")}, wantPart: "patch", wantLn: "a; m"},
		{name: "none that moves it", members: []wsm.BatchMember{member("", "")}, wantPart: "none", wantLn: "m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			part, line := batchVersion(wsm.QueueBatch{Members: tt.members})

			// Assert
			if part != tt.wantPart || line != tt.wantLn {
				t.Fatalf("batchVersion = (%q, %q), want (%q, %q)", part, line, tt.wantPart, tt.wantLn)
			}
		})
	}
}

func TestBatchAdmissible(t *testing.T) {
	entries := []wsm.MergeQueueEntry{{Workspace: "a"}, {Workspace: "b"}, {Workspace: "c"}}
	batch := &wsm.QueueBatch{Members: []wsm.BatchMember{{Workspace: "b"}}}
	landed := *batch
	landed.LandedHead = "abc"
	tests := []struct {
		name string
		mode wsm.QueueBatching
		want []ids.WorkspaceID
	}{
		{name: "nothing while a batch is under way", mode: wsm.QueueBatching{Batch: batch}},
		{name: "a landed batch's merges and the direct ones", mode: wsm.QueueBatching{Batch: &landed, Direct: []ids.WorkspaceID{"c"}}, want: []ids.WorkspaceID{"b", "c"}},
		{name: "a landed batch's merges before a direct one ahead of them", mode: wsm.QueueBatching{Batch: &landed, Direct: []ids.WorkspaceID{"a"}}, want: []ids.WorkspaceID{"b", "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			var got []ids.WorkspaceID
			for _, e := range batchAdmissible(tt.mode, entries) {
				got = append(got, e.Workspace)
			}

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("admissible %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOnlyALandedBatchsUnchangedMergesConcludeUnderAHold(t *testing.T) {
	tests := []struct {
		name   string
		change func(h *harness)
		want   []ids.WorkspaceID
		// logged is the level of the record saying why one waits.
		logged string
	}{
		{name: "every merge of the batch, and no other", want: []ids.WorkspaceID{"ws-alpha", "ws-beta"}},
		{name: "none before the batch landed", change: func(h *harness) {
			setMode(t, h, func(m *wsm.QueueBatching) { m.Batch.LandedHead = "" })
		}},
		{name: "none while the queue is paused", change: func(h *harness) {
			if err := h.db.SetMergeQueuePaused(context.Background(), scopedKey(h), &wsm.MergeQueuePause{}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "none while another merge holds the head", change: func(h *harness) {
			entry(h, "gamma", func(e *wsm.MergeQueueEntry) { e.State = wsm.MergeAdmitted })
		}},
		{name: "not one with commits made since", change: func(h *harness) { h.git.refs["alpha"] = "alpha-2" }, want: []ids.WorkspaceID{"ws-beta"}, logged: "info"},
		{name: "not one whose branch cannot be read", change: func(h *harness) { h.git.refErrs = map[string]error{"alpha": errors.New("bad object")} },
			want: []ids.WorkspaceID{"ws-beta"}, logged: "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := batching(t, "alpha", "beta", "gamma")
			setMode(t, h, func(m *wsm.QueueBatching) {
				m.Batch = &wsm.QueueBatch{LandedHead: "made-1", Members: []wsm.BatchMember{
					{Workspace: "ws-alpha", Branch: "alpha", Head: "alpha-1"}, {Workspace: "ws-beta", Branch: "beta", Head: "beta-1"}}}
			})
			if tt.change != nil {
				tt.change(h)
			}

			// Act
			entries, err := h.o.concludesUnderHold(context.Background(), scopedKey(h))

			// Assert
			var got []ids.WorkspaceID
			for _, e := range entries {
				got = append(got, e.Workspace)
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("concludes %v (%v), want %v", got, err, tt.want)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: tt.logged, Operation: opBatching}); tt.logged != "" && !ok {
				t.Fatalf("records = %v, want why a merge waits at %s", h.logs.Records(), tt.logged)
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
	ws, resuming := h.o.resumeAmong([]wsm.MergeQueueEntry{admittedEntry("ws-a"), queuedEntry("ws-b"), admittedEntry("ws-c")})
	_, none := h.o.resumeAmong([]wsm.MergeQueueEntry{admittedEntry("ws-a"), queuedEntry("ws-b")})

	// Assert
	if ws != "ws-c" || !resuming || none {
		t.Fatalf("resumeAmong = %s, %v, and %v with none; want ws-c alone", ws, resuming, none)
	}
}

func TestTheStatusSaysWhereTheBatchStands(t *testing.T) {
	batch := func(change func(*wsm.QueueBatch)) func(*wsm.QueueBatching) {
		return func(m *wsm.QueueBatching) {
			m.Batch = &wsm.QueueBatch{Members: []wsm.BatchMember{{Workspace: "ws-alpha", Name: "alpha"}}, Why: "why", Started: true}
			change(m.Batch)
		}
	}
	tests := []struct {
		name   string
		mode   func(*wsm.QueueBatching)
		fixing bool
		want   BatchStage
	}{
		{name: "being tested", mode: batch(func(*wsm.QueueBatch) {}), want: BatchTesting},
		{name: "with the lead for a conflict", mode: batch(func(b *wsm.QueueBatch) { b.Resolving = "alpha" }), fixing: true, want: BatchResolvingConflicts},
		{name: "with the lead for its tests", mode: batch(func(*wsm.QueueBatch) {}), fixing: true, want: BatchFixingTests},
		{name: "landed", mode: batch(func(b *wsm.QueueBatch) { b.LandedHead = "abc" }), want: BatchLanded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := batching(t, "alpha")
			setMode(t, h, tt.mode)
			if tt.fixing {
				standFinish(t, h, scopedKey(h), wsm.RemediationFixing, false)
			}

			// Act
			queues, err := h.o.Status(context.Background(), nil)

			// Assert
			if err != nil || len(queues) != 1 {
				t.Fatalf("Status = (%v, %v)", queues, err)
			}
			got := queues[0].Batching
			if !got.On || got.Batch == nil || got.Batch.Stage != tt.want || !slices.Equal(got.Batch.Merges, []string{"alpha"}) || got.Batch.Why != "why" {
				t.Fatalf("batching %+v (batch %+v), want stage %d", got, got.Batch, tt.want)
			}
		})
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
