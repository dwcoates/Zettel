package wssummary

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

func TestStoredOfReadsEveryWorkspaceInOneReadOfEachKind(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.store.summaries["both"], h.store.activities["both"] = footerSummary, "Fixed the footer."
	h.store.summaries["summary-only"] = footerSummary
	h.store.activities["activity-only"] = "Fixed the topbar."

	// Act
	got, err := h.k.StoredOf(context.Background(), []ids.WorkspaceID{"both", "summary-only", "activity-only", "neither"})

	// Assert
	want := map[ids.WorkspaceID]Stored{
		"both":          {Summary: footerSummary, Activity: "Fixed the footer."},
		"summary-only":  {Summary: footerSummary},
		"activity-only": {Activity: "Fixed the topbar."},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("StoredOf = %+v, %v; want %+v", got, err, want)
	}
	if h.store.reads != 2 {
		t.Fatalf("the store was read %d times, want once for each kind", h.store.reads)
	}
	if len(h.topbar.installed)+len(h.footer.installed) != 0 {
		t.Fatalf("StoredOf drew %+v and %q, want nothing", h.topbar.installed, h.footer.installed)
	}
}

func TestAFailedStoredOfIsReturnedAndLoggedOnce(t *testing.T) {
	failed := errors.New("the state database is locked")
	tests := []struct {
		name    string
		arrange func(*fakeStore)
	}{
		{name: "the summaries' read", arrange: func(s *fakeStore) { s.readErr = failed }},
		{name: "the activities' read", arrange: func(s *fakeStore) { s.activityReadErr = failed }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.store.summaries[testWS], h.store.activities[testWS] = footerSummary, "Fixed the footer."
			tt.arrange(h.store)

			// Act
			got, err := h.k.StoredOf(context.Background(), []ids.WorkspaceID{testWS})

			// Assert
			if !errors.Is(err, failed) || got != nil {
				t.Fatalf("StoredOf = %+v, %v; want the read's failure and nothing", got, err)
			}
			if rec := h.recorded(t, "error", opStoredOf); rec.Context["workspaces"] != 1 || rec.Context["cause"] == nil {
				t.Fatalf("the record = %+v, want how many workspaces and the cause", rec.Context)
			}
		})
	}
}

func TestDrawInstallsWhatDiffersFromWhatWasDrawn(t *testing.T) {
	other := workspacestate.WorkspaceSummary{Long: "Fix the topbar. It is late.", Short: "Fix the topbar"}
	tests := []struct {
		name           string
		drawn, stored  Stored
		wantSummaries  []workspacestate.WorkspaceSummary
		wantActivities []string
	}{
		{name: "a workspace that has neither is handed nothing"},
		{name: "both parts are drawn first", stored: Stored{Summary: footerSummary, Activity: "Fixed it."},
			wantSummaries: []workspacestate.WorkspaceSummary{footerSummary}, wantActivities: []string{"Fixed it."}},
		{name: "a summary with no long summary is drawn too", stored: Stored{Summary: workspacestate.WorkspaceSummary{Short: "Fix the footer"}},
			wantSummaries: []workspacestate.WorkspaceSummary{{Short: "Fix the footer"}}},
		{name: "what is already drawn is not drawn again", drawn: Stored{Summary: footerSummary, Activity: "Fixed it."}, stored: Stored{Summary: footerSummary, Activity: "Fixed it."}},
		{name: "a changed summary replaces the drawn one", drawn: Stored{Summary: footerSummary, Activity: "Fixed it."}, stored: Stored{Summary: other, Activity: "Fixed it."},
			wantSummaries: []workspacestate.WorkspaceSummary{other}},
		{name: "what is no longer stored is retracted", drawn: Stored{Summary: footerSummary, Activity: "Fixed it."},
			wantSummaries: []workspacestate.WorkspaceSummary{{}}, wantActivities: []string{""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			h.k.Draw(testWS, tt.drawn, tt.stored)

			// Assert
			if !reflect.DeepEqual(h.topbar.installed, tt.wantSummaries) {
				t.Errorf("the topbar was handed %+v, want %+v", h.topbar.installed, tt.wantSummaries)
			}
			if !reflect.DeepEqual(h.footer.installed, tt.wantActivities) {
				t.Errorf("the footer was handed %q, want %q", h.footer.installed, tt.wantActivities)
			}
			if _, recorded := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: "debug", Operation: opDraw}); recorded != (tt.drawn != tt.stored) {
				t.Errorf("a draw recorded = %v, want one exactly when something was drawn", recorded)
			}
		})
	}
}
