package viewbind

import (
	"testing"

	"zettel/logging/logsite"

	"zettel/daemon/internal/dlog"
)

// TestReleased covers what each step of a release lets through: a watcher's
// frame is refused from the mark on, a fact only once the state is gone, and
// another workspace is never touched.
func TestReleased(t *testing.T) {
	log := dlog.NewTestLogger()
	tests := []struct {
		name                     string
		arrange                  func(r Released)
		marked, dropped          bool
		refusesFact, refusesDraw bool
	}{
		{name: "a workspace served here", arrange: func(Released) {}},
		{name: "another workspace's release", arrange: func(r Released) { r.Mark(log, "op", "ws-2"); r.Drop("ws-2") }},
		{name: "released, its page still attached", arrange: func(r Released) { r.Mark(log, "op", "ws-1") }, marked: true, refusesDraw: true},
		{name: "released and its state gone", arrange: func(r Released) { r.Mark(log, "op", "ws-1"); r.Drop("ws-1") }, marked: true, dropped: true, refusesFact: true, refusesDraw: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := Released{}
			tt.arrange(r)

			// Act
			marked, dropped := r.Marked("ws-1"), r.Dropped("ws-1")
			fact, frame := r.Refuses("ws-1", FromDaemon), r.Refuses("ws-1", FromWatcher)

			// Assert
			if marked != tt.marked || dropped != tt.dropped {
				t.Fatalf("marked=%v dropped=%v, want %v and %v", marked, dropped, tt.marked, tt.dropped)
			}
			if fact != tt.refusesFact || frame != tt.refusesDraw {
				t.Fatalf("refuses fact=%v frame=%v, want %v and %v", fact, frame, tt.refusesFact, tt.refusesDraw)
			}
		})
	}
}

// TestMarkingTwiceIsRecorded covers the defect: the second release is an ERROR
// and answers false, so its owner changes nothing.
func TestMarkingTwiceIsRecorded(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	r := Released{}
	first := r.Mark(log, "daemon.view.release", "ws-1")
	r.Drop("ws-1")

	// Act
	second := r.Mark(log, "daemon.view.release", "ws-1")

	// Assert
	if !first || second {
		t.Fatalf("Mark answered %v then %v, want true then false", first, second)
	}
	if !r.Dropped("ws-1") {
		t.Fatal("the second release undid the first one's drop")
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.view.release"})
	if !ok || rec.Context["workspace_id"] != "ws-1" || rec.Context["invariant_violation"] == nil {
		t.Fatalf("records = %+v, want one ERROR naming the workspace and the invariant", log.Records())
	}
}

// TestLateArrivalRecord covers the level each origin is recorded at: a fact of
// the daemon's own is ordinary, and a watcher's frame is a defect.
func TestLateArrivalRecord(t *testing.T) {
	late := LateArrival{
		Operation: "daemon.view.released_workspace",
		Fact:      logsite.Msg("a fact was not taken"),
		Frame:     logsite.Msg("a frame was drawn nowhere"),
	}
	tests := []struct {
		name    string
		origin  Origin
		level   string
		message string
		defect  bool
	}{
		{name: "a fact", origin: FromDaemon, level: "debug", message: "a fact was not taken"},
		{name: "a frame", origin: FromWatcher, level: "error", message: "a frame was drawn nowhere", defect: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			surfaces := dlog.NewTestSurfaces()

			// Act
			late.Record(surfaces, "ws-1", "on_change", tt.origin)

			// Assert
			recs := surfaces.Records()
			if len(recs) != 1 {
				t.Fatalf("records = %+v, want one", recs)
			}
			rec := recs[0]
			if rec.Level != tt.level || rec.Operation != late.Operation || rec.Message != tt.message {
				t.Fatalf("record = %+v, want %s %q", rec, tt.level, tt.message)
			}
			if rec.Context["workspace_id"] != "ws-1" || rec.Context["change"] != "on_change" {
				t.Fatalf("context = %+v, want the workspace and the change", rec.Context)
			}
			if _, named := rec.Context["invariant_violation"]; named != tt.defect {
				t.Fatalf("invariant named = %v, want %v", named, tt.defect)
			}
		})
	}
}
