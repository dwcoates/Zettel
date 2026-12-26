package footer

import (
	"reflect"
	"testing"

	"zettel/daemon/internal/deployprogress"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/logging/clock/clocktest"
)

// goneDir is the directory of every workspace whose worktree was removed.
const goneDir = "/tmp/ws-gone"

// withRemoved is a footer serving testWS, which has a log of its own, and each
// of REMOVED, whose directory is gone.
func withRemoved(t *testing.T, removed ...ids.WorkspaceID) (*resolver, *dlog.TestSurfaces) {
	t.Helper()
	surfaces := dlog.NewTestSurfaces()
	surfaces.BindWorkspaceIDs(func(dir string) (string, error) {
		if dir == goneDir {
			return "", dlog.ErrWorkspaceDirGone
		}
		return string(testWS), nil
	})
	r, err := newResolver(testColors(), surfaces, WithClock(clocktest.NewFake(t, instant)),
		WithWorkspaceDir(func(ids.WorkspaceID) (string, error) { return goneDir, nil }))
	if err != nil {
		t.Fatalf("newResolver: %v", err)
	}
	if err := r.SetWorkspaceDir(testWS, t.TempDir()); err != nil {
		t.Fatalf("SetWorkspaceDir: %v", err)
	}
	r.SetWorkspaceActivity(testWS, "Fixed the footer.")
	for _, ws := range removed {
		r.SetWorkspaceActivity(ws, "Landed the fix.")
	}
	return r, surfaces
}

func TestADeployStepIsOneRecordForTheWorkspacesThatLogCentrally(t *testing.T) {
	// Arrange.
	r, surfaces := withRemoved(t, "ws-b", "ws-a", "ws-c")
	r.SetWorkspaceActivity("ws-c", "Answered the question.")
	before := len(lineChanges(surfaces.Records()))

	// Act.
	r.SetDeployProgress(&deployprogress.Progress{Phase: deployprogress.Installing})

	// Assert: the removed ones share a record, and testWS keeps its own.
	records := lineChanges(surfaces.Records())[before:]
	if len(records) != 2 {
		t.Fatalf("records = %+v, want one for the central log and one for %s", records, testWS)
	}
	central, own := records[0].Context, records[1].Context
	if own["workspace_id"] != string(testWS) || own["previous_text"] != "Fixed the footer." || own["cause"] != opDeployProgress {
		t.Fatalf("own record = %+v, want %s's change whole", own, testWS)
	}
	if central["count"] != 3 || central["cause"] != opDeployProgress {
		t.Fatalf("central record = %+v, want 3 workspaces and the cause", central)
	}
	change := func(previous string, workspaces ...string) dlog.Context {
		return dlog.Context{
			"arm": own["arm"], "kind": deployLineKind, "text": own["text"],
			"previous_kind": "sentence", "previous_text": previous, "workspaces": workspaces,
		}
	}
	want := []dlog.Context{change("Landed the fix.", "ws-a", "ws-b"), change("Answered the question.", "ws-c")}
	if !reflect.DeepEqual(central["changes"], want) {
		t.Fatalf("changes = %+v\nwant %+v", central["changes"], want)
	}
}

func TestADeployStepThatMovesNoCentralLineRecordsNone(t *testing.T) {
	// Arrange.
	r, surfaces := withRemoved(t, "ws-a")
	r.SetDeployProgress(&deployprogress.Progress{Phase: deployprogress.Installing})
	before := len(lineChanges(surfaces.Records()))

	// Act: the same step again.
	r.SetDeployProgress(&deployprogress.Progress{Phase: deployprogress.Installing})

	// Assert.
	if got := lineChanges(surfaces.Records())[before:]; len(got) != 0 {
		t.Fatalf("records = %+v, want none", got)
	}
}

func TestARemovedWorkspacesOwnChangeKeepsItsOwnRecord(t *testing.T) {
	// Arrange.
	r, surfaces := withRemoved(t, "ws-a")
	before := len(lineChanges(surfaces.Records()))

	// Act: a change made to the one workspace.
	r.SetWorkspaceActivity("ws-a", "Answered the question.")

	// Assert.
	records := lineChanges(surfaces.Records())[before:]
	if len(records) != 1 || records[0].Context["workspace_id"] != "ws-a" || records[0].Context["text"] != "Answered the question." {
		t.Fatalf("records = %+v, want ws-a's change alone", records)
	}
}
