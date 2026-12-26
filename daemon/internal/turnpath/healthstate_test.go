package turnpath_test

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/turnpath"
	"zettel/daemon/internal/wsm"
)

// rowReads is a state client that answers one row, or REFUSAL.
type rowReads struct {
	wsm.DB
	row     workspacestate.Workspace
	refusal error
}

func (r rowReads) Workspace(_ context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	if r.refusal != nil {
		return workspacestate.Workspace{}, r.refusal
	}
	if id != r.row.ID {
		panic("asked for " + string(id))
	}
	return r.row, nil
}

// WorkspaceDir answers from memory, whatever the database says.
func (rowReads) WorkspaceDir(context.Context, ids.WorkspaceID) (string, error) {
	return "/from-memory", nil
}

func TestHealthStateReadsTheDirectoryOfTheRow(t *testing.T) {
	locked := errors.New("database is locked")
	cases := []struct {
		name    string
		refusal error
		want    string
	}{
		{"the row's directory", nil, "/w1"},
		{"a refused read is the caller's to report", locked, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var state health.State = turnpath.HealthState{DB: rowReads{row: workspacestate.Workspace{ID: "w1", Dir: "/w1"}, refusal: tc.refusal}}

			// Act
			got, err := state.StoredDir(context.Background(), "w1")

			// Assert
			if got != tc.want || !errors.Is(err, tc.refusal) {
				t.Fatalf("StoredDir = (%q, %v), want (%q, %v)", got, err, tc.want, tc.refusal)
			}
		})
	}
}
