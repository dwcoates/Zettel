package wsrecord_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"zettel/daemon/servicefixture/workspacestate"
	"zettel/daemon/servicefixture/wsm"
	"zettel/daemon/servicefixture/wsmtest"
	"zettel/services/resources/internal/wsrecord"
	"zettel/shared/tempdirs/tempdirstest"
)

// TestTheReaderReadsWhatWsmWrites holds the reader's named columns to the
// daemon's real schema: a database wsm opened, migrated and wrote reads back
// through wsrecord as wsm reads it. A column wsm renames or drops fails here.
func TestTheReaderReadsWhatWsmWrites(t *testing.T) {
	// Arrange
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "wsm.db")
	db := wsmtest.OpenFile(t, path, wsm.WithTemporaryGuard(tempdirstest.Guard(t)))
	if _, _, err := db.RegisterWorkspace(ctx, "/repo", workspacestate.RegisterFacts{Name: "repo", Branch: "master", RepoDir: "/repo", DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	ws, _, err := db.RegisterWorkspace(ctx, "/repo/wt", workspacestate.RegisterFacts{Name: "wt", Branch: "feat", ParentBranch: "master", RepoDir: "/repo", DefaultBranch: "master"})
	if err != nil {
		t.Fatal(err)
	}
	merged := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if err := db.SetMergedAt(ctx, ws.ID, merged, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkFinished(ctx, ws.ID, workspacestate.Finish{At: merged.Add(time.Minute), By: workspacestate.FinishByMerge, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
		t.Fatal(err)
	}
	wantWorkspaces, err := db.ListWorkspaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantRepos, err := db.ListRepositories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reader := wsrecord.Reader{Path: path}

	// Act
	gotWorkspaces, errWorkspaces := reader.ListWorkspaces(ctx)
	gotRepos, errRepos := reader.ListRepositories(ctx)

	// Assert
	if errWorkspaces != nil || errRepos != nil {
		t.Fatalf("read: %v, %v", errWorkspaces, errRepos)
	}
	if len(gotRepos) != len(wantRepos) {
		t.Fatalf("read %d repositories, wsm %d", len(gotRepos), len(wantRepos))
	}
	// THE READER AND WSM'S LISTING BOTH HOLD EVERY ROW, the subsection and
	// one-shots leads among them, so the two hold the same workspaces.
	read := map[string]bool{}
	for _, listed := range gotWorkspaces {
		read[string(listed.ID)] = true
	}
	for _, listed := range wantWorkspaces {
		if !read[string(listed.ID)] {
			t.Fatalf("wsm lists workspace %s, the reader did not read it", listed.ID)
		}
	}
	if len(gotWorkspaces) != len(wantWorkspaces) {
		t.Fatalf("read %d workspaces, wsm lists %d: the reader and wsm must hold the same rows", len(gotWorkspaces), len(wantWorkspaces))
	}
	// THE LISTING ALSO HOLDS THE REPOSITORY'S SPACE LEADS, so the closed
	// workspace is found by its id in each.
	var got wsrecord.Workspace
	var want workspacestate.Workspace
	for _, listed := range wantWorkspaces {
		if listed.ID == ws.ID {
			want = listed
		}
	}
	for _, listed := range gotWorkspaces {
		if listed.ID == ws.ID {
			got = listed
		}
	}
	if want.ID != ws.ID {
		t.Fatalf("wsm listed no closed workspace %s", ws.ID)
	}
	if got.ID != want.ID || got.Repo != want.Repo || got.Dir != want.Dir || got.Name != want.Name || got.Branch != want.Branch ||
		got.ParentBranch != want.ParentBranch || got.Closed != want.Finished || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("read %+v, wsm %+v", got, want)
	}
	if got.MergedAt == nil || !got.MergedAt.Equal(*want.MergedAt) {
		t.Errorf("read merged %v, wsm %v", got.MergedAt, want.MergedAt)
	}
	if got.Closure == nil || !got.Closure.At.Equal(want.Finish.At) || string(got.Closure.By) != string(want.Finish.By) {
		t.Errorf("read closure %+v, wsm %+v", got.Closure, want.Finish)
	}
	if got.LastTouched().At != want.LastTouched().At || got.LastTouched().Signal != want.LastTouched().Signal {
		t.Errorf("LastTouched %+v, wsm %+v", got.LastTouched(), want.LastTouched())
	}
	repo := gotRepos[0]
	if repo.ID != wantRepos[0].ID || repo.Dir != wantRepos[0].Dir || repo.Name != wantRepos[0].Name || repo.DefaultBranch != wantRepos[0].DefaultBranch {
		t.Errorf("read %+v, wsm %+v", repo, wantRepos[0])
	}
}

// TestTheCloseCausesAreWsms holds the respelled closed set to wsm's.
func TestTheCloseCausesAreWsms(t *testing.T) {
	for _, pair := range [][2]string{
		{string(wsrecord.CloseByUser), string(workspacestate.FinishByUser)},
		{string(wsrecord.CloseByAgent), string(workspacestate.FinishByAgent)},
		{string(wsrecord.CloseByMerge), string(workspacestate.FinishByMerge)},
		{string(wsrecord.CloseByDaemon), string(workspacestate.FinishByDaemon)},
	} {
		if pair[0] != pair[1] {
			t.Errorf("wsrecord spells %q, wsm %q", pair[0], pair[1])
		}
	}
}
