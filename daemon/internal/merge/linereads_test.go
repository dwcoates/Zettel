package merge

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
)

func TestLayoutOwner(t *testing.T) {
	tests := []struct {
		name      string
		source    mergestate.MergeSource
		want      ids.WorkspaceID
		wantOwned bool
	}{
		{name: "its own branch", source: mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch}, want: theWorkspace, wantOwned: true},
		{name: "another workspace's", source: mergestate.MergeSource{Kind: mergestate.MergeSourceWorkspace, Workspace: "ws-2"}, want: "ws-2", wantOwned: true},
		{name: "a branch no workspace is recorded for", source: mergestate.MergeSource{Kind: mergestate.MergeSourceBranch, Branch: "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, owned := layoutOwner(theWorkspace, tt.source)

			// Assert
			if got != tt.want || owned != tt.wantOwned {
				t.Fatalf("layoutOwner = %q, %v; want %q, %v", got, owned, tt.want, tt.wantOwned)
			}
		})
	}
}

func TestReadLineReadsEveryWorkspaceTheLineNames(t *testing.T) {
	// Arrange: one merge of its own branch, one of another workspace's, and
	// one still deploying ahead of them.
	h := newHarness(t)
	for _, ws := range []ids.WorkspaceID{"ws-2", "ws-other", "ws-deploying"} {
		h.registerOther(ws, string(ws)+"-name", string(ws)+"-branch")
	}
	h.db.links["ws-2"] = []linkstate.WorkspaceLink{{URL: "https://example.com/pull/1"}}
	entries := []mergestate.MergeQueueEntry{
		{Workspace: theWorkspace, Source: mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch}},
		{Workspace: "ws-2", Source: mergestate.MergeSource{Kind: mergestate.MergeSourceWorkspace, Workspace: "ws-other"}},
	}

	// Act
	reads, err := h.o.readLine(context.Background(), entries, &deploystate.DeployingMerge{Workspace: "ws-deploying"})

	// Assert
	if err != nil {
		t.Fatalf("readLine: %v", err)
	}
	for _, ws := range []ids.WorkspaceID{theWorkspace, "ws-2", "ws-deploying"} {
		if dir, err := reads.WorkspaceDir(context.Background(), ws); err != nil || dir != h.db.workspaces[ws].Dir {
			t.Fatalf("WorkspaceDir(%s) = %q, %v; want %q", ws, dir, err, h.db.workspaces[ws].Dir)
		}
	}
	for ws, want := range map[ids.WorkspaceID]bool{theWorkspace: true, "ws-other": true, "ws-2": false} {
		job, found, err := reads.CreationJob(context.Background(), ws)
		if err != nil || found != want || (found && job.Layout != h.db.jobs[ws].Layout) {
			t.Fatalf("CreationJob(%s) = %+v, %v, %v; want found %v", ws, job, found, err, want)
		}
	}
	if links, err := reads.WorkspaceLinks(context.Background(), "ws-2"); err != nil || len(links) != 1 {
		t.Fatalf("WorkspaceLinks = %v, %v; want the one link", links, err)
	}
}

func TestReadLineFailures(t *testing.T) {
	broke := errors.New("database is locked")
	tests := []struct {
		name    string
		arrange func(*fakeDB)
	}{
		{name: "the workspaces cannot be read", arrange: func(db *fakeDB) { db.headsErr = broke }},
		{name: "a creation job cannot be read", arrange: func(db *fakeDB) { db.jobDecodeErrs[theWorkspace] = broke }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(h.db)

			// Act
			_, err := h.o.readLine(context.Background(), []mergestate.MergeQueueEntry{{Workspace: theWorkspace, Source: ownBranch}}, nil)

			// Assert
			if !errors.Is(err, broke) {
				t.Fatalf("readLine = %v, want the read's failure", err)
			}
		})
	}
}

func TestAMergeInLineWhoseWorkspaceTheStoreDoesNotHoldFailsTheReads(t *testing.T) {
	// Arrange
	h := newHarness(t)
	reads, err := h.o.readLine(context.Background(), []mergestate.MergeQueueEntry{{Workspace: "ws-gone", Source: ownBranch}}, nil)
	if err != nil {
		t.Fatalf("readLine: %v", err)
	}

	// Act
	_, err = reads.WorkspaceDir(context.Background(), "ws-gone")

	// Assert
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("WorkspaceDir = %v, want the missing workspace refused", err)
	}
}

func TestALineWhoseLinksCannotBeReadIsDrawnAndRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	enqueue(t, h)
	h.db.mu.Lock()
	h.db.linksErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	did, err := h.o.republishQueue(context.Background(), h.repoKey())

	// Assert
	if err != nil || did.drawn+did.skipped != 2 {
		t.Fatalf("republishQueue = %+v, %v; want the head and the queue tab drawn", did, err)
	}
	rec, ok := h.recordFor(dlog.LevelError, opHeadPullRequest)
	if !ok || rec.Context[dlog.KeyWorkspaceID] != string(theWorkspace) || rec.Context["error"] != "database is locked" {
		t.Fatalf("record = %+v (found %v), want the unread links naming the workspace and the cause", rec, ok)
	}
}
