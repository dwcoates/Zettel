package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
)

// heldSinks are the roster's five writes, recorded, and held mid-write on
// their gate for the first workspace named "ws-held" until it is closed.
type heldSinks struct {
	mu       sync.Mutex
	results  []*promptstate.TurnResult
	viewed   []string
	statuses []time.Time
	labels   []*workspacestate.QueueLabel
	visible  []visibilitystate.Visibility
	gate     chan struct{}
	entered  chan struct{}
	// err is what every write not held answers, recording nothing.
	err error
}

func newHeldSinks() *heldSinks {
	return &heldSinks{gate: make(chan struct{}), entered: make(chan struct{}, 5)}
}

func (h *heldSinks) hold(ws ids.WorkspaceID) bool {
	if ws != "ws-held" {
		return false
	}
	h.entered <- struct{}{}
	<-h.gate
	return true
}

func (h *heldSinks) result(ws ids.WorkspaceID, result *promptstate.TurnResult) error {
	if h.hold(ws) {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	h.results = append(h.results, result)
	return nil
}

func (h *heldSinks) viewedArm(ws ids.WorkspaceID, arm string) error {
	if h.hold(ws) {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	h.viewed = append(h.viewed, arm)
	return nil
}

func (h *heldSinks) status(ws ids.WorkspaceID, at time.Time) error {
	if h.hold(ws) {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	h.statuses = append(h.statuses, at)
	return nil
}

func (h *heldSinks) queueLabel(ws ids.WorkspaceID, label *workspacestate.QueueLabel) error {
	if h.hold(ws) {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	h.labels = append(h.labels, label)
	return nil
}

func (h *heldSinks) visibilities(changes map[ids.WorkspaceID]visibilitystate.Visibility) map[ids.WorkspaceID]error {
	if _, held := changes["ws-held"]; held && h.hold("ws-held") {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	failed := make(map[ids.WorkspaceID]error)
	for ws, v := range changes {
		if h.err != nil {
			failed[ws] = h.err
			continue
		}
		h.visible = append(h.visible, v)
	}
	return failed
}

// writes is the roster's writes over SINKS.
func (h *heldSinks) writes() *rosterWrites {
	return newRosterWrites(h.result, h.viewedArm, h.status, h.queueLabel, h.visibilities)
}

func TestRosterWritesReturnWhileTheWriteIsHeld(t *testing.T) {
	tests := []struct {
		name   string
		submit func(w *rosterWrites)
	}{
		{name: "a result", submit: func(w *rosterWrites) { w.ResultSink()("ws-held", &promptstate.TurnResult{End: "completed"}) }},
		{name: "a viewed fact", submit: func(w *rosterWrites) { w.ViewedSink()("ws-held", "done") }},
		{name: "a status change", submit: func(w *rosterWrites) { w.StatusChangeSink()("ws-held", statusChangeInstant) }},
		{name: "a queue label", submit: func(w *rosterWrites) { w.QueueLabelSink()("ws-held", nil) }},
		{name: "a visibility", submit: func(w *rosterWrites) {
			w.VisibilitySink()(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-held": visibilitystate.NotVisible})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the state database's write is held.
			sinks := newHeldSinks()
			w := sinks.writes()

			// Act
			tt.submit(w)

			// Assert: the sink returned, and its write is running on the
			// writer's goroutine.
			<-sinks.entered
			close(sinks.gate)
			w.Close()
		})
	}
}

func TestRosterWritesKeepTheNewerResult(t *testing.T) {
	// Arrange: a write is held, so two results of one workspace wait behind it.
	sinks := newHeldSinks()
	w := sinks.writes()
	w.ResultSink()("ws-held", nil)
	<-sinks.entered
	first, second := &promptstate.TurnResult{End: "failed"}, &promptstate.TurnResult{End: "completed"}

	// Act
	w.ResultSink()("ws-1", first)
	w.ResultSink()("ws-1", second)
	close(sinks.gate)
	w.Close()

	// Assert
	if !reflect.DeepEqual(sinks.results, []*promptstate.TurnResult{second}) {
		t.Fatalf("results written = %v, want only the newer one", sinks.results)
	}
}

func TestRosterWritesKeepTheNewerViewedFact(t *testing.T) {
	// Arrange: a write is held, so two viewed facts of one workspace wait
	// behind it.
	sinks := newHeldSinks()
	w := sinks.writes()
	w.ViewedSink()("ws-held", "")
	<-sinks.entered

	// Act: the row was viewed on `done`, then its status changed.
	w.ViewedSink()("ws-1", "done")
	w.ViewedSink()("ws-1", "")
	close(sinks.gate)
	w.Close()

	// Assert: the cleared fact is the one that stands.
	if !reflect.DeepEqual(sinks.viewed, []string{""}) {
		t.Fatalf("viewed facts written = %q, want only the newer, cleared one", sinks.viewed)
	}
}

func TestRosterWritesKeepTheLaterStatusChange(t *testing.T) {
	// Arrange
	sinks := newHeldSinks()
	w := sinks.writes()
	w.StatusChangeSink()("ws-held", statusChangeInstant)
	<-sinks.entered
	earlier, later := statusChangeInstant.Add(time.Minute), statusChangeInstant.Add(time.Hour)

	// Act: the later instant arrives first, as a slower report overtaken.
	w.StatusChangeSink()("ws-1", later)
	w.StatusChangeSink()("ws-1", earlier)
	close(sinks.gate)
	w.Close()

	// Assert
	if !reflect.DeepEqual(sinks.statuses, []time.Time{later}) {
		t.Fatalf("instants written = %v, want only the later one", sinks.statuses)
	}
}

func TestRosterWritesKeepTheNewerQueueLabel(t *testing.T) {
	// Arrange: a write is held, so two labels of one workspace wait behind it.
	sinks := newHeldSinks()
	w := sinks.writes()
	w.QueueLabelSink()("ws-held", nil)
	<-sinks.entered

	// Act: the merge was given a label, then lost it.
	w.QueueLabelSink()("ws-1", &workspacestate.QueueLabel{Word: "testing", Since: statusChangeInstant})
	w.QueueLabelSink()("ws-1", nil)
	close(sinks.gate)
	w.Close()

	// Assert
	if !reflect.DeepEqual(sinks.labels, []*workspacestate.QueueLabel{nil}) {
		t.Fatalf("labels written = %v, want only the newer, cleared one", sinks.labels)
	}
}

func TestRosterWritesKeepTheLatestVisibility(t *testing.T) {
	// Arrange
	sinks := newHeldSinks()
	w := sinks.writes()
	w.VisibilitySink()(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-held": visibilitystate.Selected})
	<-sinks.entered

	// Act: the workspace is shown, then stops being shown, before either is
	// written.
	w.VisibilitySink()(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.UnselectedVisible})
	w.VisibilitySink()(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.NotVisible})
	close(sinks.gate)
	w.Close()

	// Assert
	if !reflect.DeepEqual(sinks.visible, []visibilitystate.Visibility{visibilitystate.NotVisible}) {
		t.Fatalf("visibilities written = %v, want only the latest", sinks.visible)
	}
}

func TestRosterWritesCloseWritesWhatIsHeld(t *testing.T) {
	// Arrange
	sinks := newHeldSinks()
	w := sinks.writes()
	result := &promptstate.TurnResult{End: "completed"}
	w.ResultSink()("ws-1", result)
	w.StatusChangeSink()("ws-1", statusChangeInstant)
	label := &workspacestate.QueueLabel{Word: "testing", Since: statusChangeInstant}
	w.QueueLabelSink()("ws-1", label)
	w.VisibilitySink()(map[ids.WorkspaceID]visibilitystate.Visibility{"ws-1": visibilitystate.Selected})

	// Act
	w.Close()

	// Assert
	if !reflect.DeepEqual(sinks.results, []*promptstate.TurnResult{result}) || !reflect.DeepEqual(sinks.statuses, []time.Time{statusChangeInstant}) ||
		!reflect.DeepEqual(sinks.labels, []*workspacestate.QueueLabel{label}) || !reflect.DeepEqual(sinks.visible, []visibilitystate.Visibility{visibilitystate.Selected}) {
		t.Fatalf("written = %v, %v, %v, %v; want every change written by Close", sinks.results, sinks.statuses, sinks.labels, sinks.visible)
	}
}

// submitOneOfEach is one change of each kind the roster writes, by its name.
func submitOneOfEach() []struct {
	name   string
	submit func(w *rosterWrites, ws ids.WorkspaceID)
} {
	return []struct {
		name   string
		submit func(w *rosterWrites, ws ids.WorkspaceID)
	}{
		{name: "a result", submit: func(w *rosterWrites, ws ids.WorkspaceID) { w.ResultSink()(ws, nil) }},
		{name: "a viewed fact", submit: func(w *rosterWrites, ws ids.WorkspaceID) { w.ViewedSink()(ws, "done") }},
		{name: "a status change", submit: func(w *rosterWrites, ws ids.WorkspaceID) { w.StatusChangeSink()(ws, statusChangeInstant) }},
		{name: "a queue label", submit: func(w *rosterWrites, ws ids.WorkspaceID) { w.QueueLabelSink()(ws, nil) }},
		{name: "a visibility", submit: func(w *rosterWrites, ws ids.WorkspaceID) {
			w.VisibilitySink()(map[ids.WorkspaceID]visibilitystate.Visibility{ws: visibilitystate.Selected})
		}},
	}
}

func TestRosterWritesFlushReturnsWithEveryKindWritten(t *testing.T) {
	// Arrange
	sinks := newHeldSinks()
	w := sinks.writes()
	defer w.Close()
	for _, kind := range submitOneOfEach() {
		kind.submit(w, "ws-1")
	}

	// Act
	err := w.Flush(context.Background(), "ws-1")

	// Assert
	sinks.mu.Lock()
	defer sinks.mu.Unlock()
	if err != nil || len(sinks.results) != 1 || len(sinks.viewed) != 1 || len(sinks.statuses) != 1 || len(sinks.labels) != 1 || len(sinks.visible) != 1 {
		t.Fatalf("Flush = %v with %d results, %d viewed facts, %d status changes, %d queue labels and %d visibilities written, want one of each",
			err, len(sinks.results), len(sinks.viewed), len(sinks.statuses), len(sinks.labels), len(sinks.visible))
	}
}

func TestRosterWritesFlushWaitsForEachKind(t *testing.T) {
	for _, tt := range submitOneOfEach() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the one write of this kind is held mid-way.
			sinks := newHeldSinks()
			w := sinks.writes()
			tt.submit(w, "ws-held")
			<-sinks.entered
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			// Act
			err := w.Flush(ctx, "ws-held")

			// Assert: it was waiting for that write when its context ended.
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Flush = %v, want it still waiting for the write", err)
			}
			close(sinks.gate)
			w.Close()
		})
	}
}

func TestRosterWritesFlushAnswersTheFailureOfEachKind(t *testing.T) {
	for _, tt := range submitOneOfEach() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the store refuses the one write of this kind.
			sinks := newHeldSinks()
			sinks.err = errors.New("disk full")
			w := sinks.writes()
			defer w.Close()
			tt.submit(w, "ws-1")

			// Act
			err := w.Flush(context.Background(), "ws-1")

			// Assert
			if !errors.Is(err, sinks.err) {
				t.Fatalf("Flush = %v, want the write's failure", err)
			}
		})
	}
}

// TestFlushRosterWritesWhatARenderStillHeld: the roster reports a change as its
// commit ends, so the writers hold it only once the roster has settled.
func TestFlushRosterWritesWhatARenderStillHeld(t *testing.T) {
	// Arrange: the change is reported by the settling itself.
	sinks := newHeldSinks()
	w := sinks.writes()
	defer w.Close()
	flush := flushRoster(func() { w.ViewedSink()("ws-1", "done") }, w)

	// Act
	err := flush(context.Background(), "ws-1")

	// Assert
	sinks.mu.Lock()
	defer sinks.mu.Unlock()
	if err != nil || !reflect.DeepEqual(sinks.viewed, []string{"done"}) {
		t.Fatalf("flush = %v with viewed facts %q written, want the one reported as the roster settled", err, sinks.viewed)
	}
}

// TestAWorkspaceChangingHandsDropsItsFailedWrites: another daemon may write the
// workspace meanwhile. A status change only moves forward, so it is kept.
func TestAWorkspaceChangingHandsDropsItsFailedWrites(t *testing.T) {
	for _, tt := range submitOneOfEach() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the one write of this kind failed.
			sinks := newHeldSinks()
			sinks.err = errors.New("disk full")
			w := sinks.writes()
			tt.submit(w, "ws-1")
			if err := w.Flush(context.Background(), "ws-1"); !errors.Is(err, sinks.err) {
				t.Fatalf("arranged Flush = %v, want the write's failure", err)
			}
			var declared []ids.WorkspaceID

			// Act: the store takes writes again.
			w.forgetting(func(ws ids.WorkspaceID) { declared = append(declared, ws) })("ws-1")
			sinks.mu.Lock()
			sinks.err = nil
			sinks.mu.Unlock()
			err := w.Flush(context.Background(), "ws-1")
			w.Close()

			// Assert
			wantStatuses := 0
			if tt.name == "a status change" {
				wantStatuses = 1
			}
			if err != nil || len(sinks.results)+len(sinks.viewed)+len(sinks.labels)+len(sinks.visible) != 0 || len(sinks.statuses) != wantStatuses {
				t.Fatalf("Flush = %v with %v, %q, %v, %v and %v written, want only %d status changes",
					err, sinks.results, sinks.viewed, sinks.labels, sinks.visible, sinks.statuses, wantStatuses)
			}
			if !reflect.DeepEqual(declared, []ids.WorkspaceID{"ws-1"}) {
				t.Fatalf("declared = %v, want the workspace once", declared)
			}
		})
	}
}
