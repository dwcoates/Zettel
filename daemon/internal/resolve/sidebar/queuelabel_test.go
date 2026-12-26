package sidebar_test

import (
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock/clocktest"
)

// labelQueued is when the labelled merge joined its queue, long before the
// clock its labels are given on.
var labelQueued = epoch.Add(-42 * time.Hour)

// labelFixture is a roster holding one merge, "w-wait-1", with a clock the test
// moves and the labels the sink was told.
type labelFixture struct {
	sidebar.Resolver
	clk  *clocktest.Fake
	told []workspacestate.QueueLabel
}

// newLabelFixture registers the merge, its durable label STORED.
func newLabelFixture(t *testing.T, stored *workspacestate.QueueLabel) *labelFixture {
	t.Helper()
	f := &labelFixture{clk: clocktest.NewFake(t, epoch)}
	f.Resolver, _ = newResolver(t, sidebar.WithClock(f.clk),
		sidebar.WithQueueLabelSink(func(_ ids.WorkspaceID, label *workspacestate.QueueLabel) {
			if label == nil {
				label = &workspacestate.QueueLabel{}
			}
			f.told = append(f.told, *label)
		}))
	reg := newQueueFixture().reg
	for i, ws := range reg.Workspaces {
		if ws.ID == "w-wait-1" {
			reg.Workspaces[i].QueueLabel = stored
		}
	}
	f.SetRegistry(reg)
	f.SetMerge("w-wait-1", mergefacts.MergeFacts{State: "queued", QueuedAt: labelQueued, Step: mergefacts.StepEnqueued, QueuePlace: 1, QueueWaiting: 1})
	return f
}

// queue tells the roster the merge's queue at AT, with the merge as ENTRY says.
func (f *labelFixture) queue(at time.Time, entry sidebar.QueueEntry) {
	f.clk.AdvanceTo(at)
	entry.Workspace = "w-wait-1"
	q := sidebar.MergeQueue{Repository: repo.ID}
	if entry.Repair != sidebar.QueueRepairNone {
		q.Remediating = []sidebar.QueueEntry{entry}
	} else {
		q.Line = []sidebar.QueueEntry{entry}
	}
	f.SetMergeQueue(theRepo, q)
}

// since is what the merge's row counts from.
func (f *labelFixture) since(t *testing.T) time.Time {
	t.Helper()
	merging := openRowOf(t, latest(t, f.Resolver), "w-wait-1").GetRow().GetWhen().GetSyncMerging()
	if merging == nil {
		t.Fatal("the merge's row counts no merge")
	}
	return time.UnixMilli(merging.GetStartedAtMs())
}

func TestAMergesTimerCountsFromItsLastLabel(t *testing.T) {
	first, second, third := epoch.Add(time.Minute), epoch.Add(2*time.Minute), epoch.Add(3*time.Minute)
	waiting := sidebar.QueueEntry{}
	tested := sidebar.QueueEntry{Batch: sidebar.BatchRunning}
	fixed := sidebar.QueueEntry{Repair: sidebar.QueueRepairFixingTests}
	tests := []struct {
		name    string
		entries []sidebar.QueueEntry
		want    time.Time
	}{
		{name: "waiting in line it counts its whole time in the queue", entries: []sidebar.QueueEntry{waiting}, want: labelQueued},
		{name: "given a label it starts again", entries: []sidebar.QueueEntry{waiting, tested}, want: second},
		{name: "given another label it starts again", entries: []sidebar.QueueEntry{tested, fixed}, want: second},
		{name: "keeping its label it keeps counting", entries: []sidebar.QueueEntry{tested, tested}, want: first},
		{name: "given an earlier label again it starts again", entries: []sidebar.QueueEntry{tested, fixed, tested}, want: third},
		{name: "back in line it counts its whole time again", entries: []sidebar.QueueEntry{tested, waiting}, want: labelQueued},
		{name: "given its label again after the line it starts again", entries: []sidebar.QueueEntry{tested, waiting, tested}, want: third},
		{name: "waiting its turn to fix its tests is no label", entries: []sidebar.QueueEntry{tested, {Repair: sidebar.QueueRepairWaiting}}, want: labelQueued},
		{name: "a batch whose tests the lead fixes is no label", entries: []sidebar.QueueEntry{tested, {Batch: sidebar.BatchFixingTests}}, want: labelQueued},
		{name: "resolving conflicts out of line is a label", entries: []sidebar.QueueEntry{waiting, {Repair: sidebar.QueueRepairResolvingConflicts}}, want: second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newLabelFixture(t, nil)

			// Act
			for i, entry := range tt.entries {
				f.queue([]time.Time{first, second, third}[i], entry)
			}

			// Assert
			if got := f.since(t); !got.Equal(tt.want) {
				t.Fatalf("the row counts from %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAnAdmittedMergesTimerCountsItsStep(t *testing.T) {
	// Arrange
	f := newLabelFixture(t, nil)
	f.queue(epoch.Add(time.Minute), sidebar.QueueEntry{Admitted: true})

	// Act: its rebase ends and its tests start.
	f.clk.AdvanceTo(epoch.Add(2 * time.Minute))
	f.SetMerge("w-wait-1", mergefacts.MergeFacts{State: "merging", QueuedAt: labelQueued, Step: mergefacts.StepTesting})

	// Assert
	if got := f.since(t); !got.Equal(f.clk.Now()) {
		t.Fatalf("the row counts from %v, want %v, when it began testing", got, f.clk.Now())
	}
}

func TestAMergeSuspendedByADeployCheckCountsItsWholeTimeInTheQueue(t *testing.T) {
	// Arrange
	f := newLabelFixture(t, nil)
	f.queue(epoch.Add(time.Minute), sidebar.QueueEntry{Admitted: true})

	// Act
	f.SetMergeQueue(theRepo, sidebar.MergeQueue{Repository: repo.ID, DeployCheck: &sidebar.DeployCheckHold{}, Line: []sidebar.QueueEntry{{Workspace: "w-wait-1", Admitted: true}}})

	// Assert
	if got := f.since(t); !got.Equal(labelQueued) {
		t.Fatalf("the row counts from %v, want %v, when it joined the queue", got, labelQueued)
	}
}

func TestARestartKeepsTheInstantOfAMergesLabel(t *testing.T) {
	given := epoch.Add(-time.Hour)
	now := epoch.Add(time.Minute)
	tests := []struct {
		name  string
		entry sidebar.QueueEntry
		// stored is the merge's durable label.
		stored string
		want   time.Time
		told   []workspacestate.QueueLabel
	}{
		{name: "the same label counts on", entry: sidebar.QueueEntry{Repair: sidebar.QueueRepairFixingTests}, stored: "fixing tests", want: given},
		{name: "a merge whose step is not told yet counts on", entry: sidebar.QueueEntry{Admitted: true}, stored: "testing", want: given},
		{name: "a batch whose merge's step is not told yet counts on", entry: sidebar.QueueEntry{Admitted: true, Batch: sidebar.BatchRunning}, stored: "testing", want: given},
		{name: "another label starts again", entry: sidebar.QueueEntry{Repair: sidebar.QueueRepairFixingTests}, stored: "testing", want: now, told: []workspacestate.QueueLabel{{Word: "fixing tests", Since: now}}},
		{name: "no label counts the whole time in the queue", stored: "testing", want: labelQueued, told: []workspacestate.QueueLabel{{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a new daemon, which renders before it is told the queue.
			f := newLabelFixture(t, &workspacestate.QueueLabel{Word: tt.stored, Since: given})
			if len(f.told) != 0 {
				t.Fatalf("labels told before the queue was = %v, want none", f.told)
			}
			f.SetMerge("w-wait-1", mergefacts.MergeFacts{State: "merging", QueuedAt: labelQueued})

			// Act
			f.queue(now, tt.entry)

			// Assert
			if got := f.since(t); !got.Equal(tt.want) {
				t.Fatalf("the row counts from %v, want %v", got, tt.want)
			}
			if !slices.Equal(f.told, tt.told) {
				t.Fatalf("labels told = %v, want %v", f.told, tt.told)
			}
		})
	}
}
