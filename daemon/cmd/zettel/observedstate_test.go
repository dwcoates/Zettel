package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/runtimemetrics"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/wsedges"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wsm/wsmtest"
	"zettel/logging/metrics"
	zettelv1 "zettel/proto/zettel/v1"
)

// toldWrites records what each observer's sink was told, in order.
type toldWrites struct{ told []string }

func (w *toldWrites) ClosureChanged(ws ids.WorkspaceID) {
	w.told = append(w.told, "closure "+string(ws))
}
func (w *toldWrites) MergeEnteredQueue(ws ids.WorkspaceID) {
	w.told = append(w.told, "queued "+string(ws))
}
func (w *toldWrites) MergeLeftQueue(ws ids.WorkspaceID) { w.told = append(w.told, "left "+string(ws)) }
func (w *toldWrites) Drop(ws ids.WorkspaceID, _ string) {
	w.told = append(w.told, "banner "+string(ws))
}

// finishEdge is a hub observer that records a finish; no other edge is made
// here.
type finishEdge struct {
	wsedges.Observer
	*toldWrites
}

func (e finishEdge) Finished(before workspacestate.Workspace, _ workspacestate.FinishOutcome) {
	e.told = append(e.told, "edge "+string(before.ID))
}

// silentEdge is a hub observer told of a finish that keeps nothing.
type silentEdge struct{ wsedges.Observer }

func (silentEdge) Finished(workspacestate.Workspace, workspacestate.FinishOutcome) {}

// edgesTo is the hub's observers, the first told writing to WRITES.
func edgesTo(writes *toldWrites) wsedges.Observers {
	silent := silentEdge{}
	return wsedges.Observers{
		DerivedNotices: finishEdge{toldWrites: writes}, FollowNotices: silent, IntakeRetirements: silent, StandingFinishes: silent,
		Purger: silent, BypassTurnEnds: silent, TurnLatches: silent, Gathers: silent, ReadyWorktrees: silent,
	}
}

// EACH OBSERVER'S WRITE IS THE ONE THE COMPOSED CLIENT MAKES, and it reaches
// the state database: a client whose own write won would tell nobody, and one
// whose observer kept the write would lose it.
func TestAWriteThroughAnObservedClientTellsItsSinkAndReachesTheStore(t *testing.T) {
	ctx := context.Background()
	finish := func(db wsm.DB, ws ids.WorkspaceID) error {
		return db.MarkFinished(ctx, ws, workspacestate.Finish{At: time.UnixMilli(1), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned})
	}
	finished := func(db wsm.DB, ws ids.WorkspaceID) (bool, error) {
		record, err := db.Workspace(ctx, ws)
		return record.Finished, err
	}
	tests := []struct {
		name    string
		observe func(t *testing.T, db wsm.DB, writes *toldWrites) wsm.DB
		write   func(db wsm.DB, ws ids.WorkspaceID) error
		stands  func(db wsm.DB, ws ids.WorkspaceID) (bool, error)
		want    string
	}{
		{
			name:    "a close reaches the cache keeper",
			observe: func(_ *testing.T, db wsm.DB, writes *toldWrites) wsm.DB { return observeClosures(db, writes) },
			write:   finish, stands: finished, want: "closure ",
		},
		{
			name:    "a close lets go of the workspace's banner",
			observe: func(_ *testing.T, db wsm.DB, writes *toldWrites) wsm.DB { return dropBannersOnEnd(db, writes) },
			write:   finish, stands: finished, want: "banner ",
		},
		{
			name: "a close is a lifecycle edge",
			observe: func(t *testing.T, db wsm.DB, writes *toldWrites) wsm.DB {
				_, reporting, err := reportEdges(db, edgesTo(writes), dlog.NewTestLogger())
				if err != nil {
					t.Fatalf("reportEdges: %v", err)
				}
				return reporting
			},
			write: finish, stands: finished, want: "edge ",
		},
		{
			name:    "a merge entering its queue reaches the cache keeper",
			observe: func(_ *testing.T, db wsm.DB, writes *toldWrites) wsm.DB { return observeMergeQueues(db, writes) },
			write: func(db wsm.DB, ws ids.WorkspaceID) error {
				if err := db.RequestMerge(ctx, "/repo", ws, mergestate.MergeSource{Kind: mergestate.MergeSourceOwnBranch}, time.UnixMilli(1)); err != nil {
					return err
				}
				_, err := db.QueueMerge(ctx, "/repo", ws, ids.NewLeaseID())
				return err
			},
			stands: func(db wsm.DB, ws ids.WorkspaceID) (bool, error) {
				queue, err := db.MergeQueue(ctx, "/repo")
				return len(queue) == 1 && queue[0].Workspace == ws, err
			},
			want: "queued ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := wsmtest.OpenMemory(t)
			ws := registerLinked(t, db)
			writes := &toldWrites{}
			observed := tt.observe(t, db, writes)

			// Act
			err := tt.write(observed, ws)

			// Assert
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			if want := []string{tt.want + string(ws)}; !slices.Equal(writes.told, want) {
				t.Fatalf("told %v, want %v", writes.told, want)
			}
			if stands, err := tt.stands(db, ws); err != nil || !stands {
				t.Fatalf("the write stands in the database = %v (%v), want it there", stands, err)
			}
		})
	}
}

// A FORGET THROUGH THE OBSERVED CLIENT IS THE METRICS' OWN: it is made in the
// state database, and it takes the workspace's series with it.
func TestAForgetThroughTheObservedClientReachesTheStoreAndTheMetrics(t *testing.T) {
	// Arrange
	ctx := context.Background()
	db := wsmtest.OpenMemory(t)
	ws := registerLinked(t, db)
	root := t.TempDir()
	surface := openOwnershipSurface(t, root)
	if err := surface.Advertise(); err != nil {
		t.Fatalf("Advertise: %v", err)
	}
	surface.ObserveLatency(ws, runtimemetrics.ReportedKinds[zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PAGE_BOOT], 0.2)
	if series := scrapeTarget(t, root); !strings.Contains(series, string(ws)) {
		t.Fatalf("the workspace has no series before it is forgotten:\n%s", series)
	}
	observed := observeForgets(db, surface)
	if err := db.MarkFinished(ctx, ws, workspacestate.Finish{At: time.UnixMilli(1), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}

	// Act
	_, err := observed.Forget(ctx, ws)

	// Assert
	if err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if _, err := db.Workspace(ctx, ws); err == nil {
		t.Fatal("the workspace is still on record, want it forgotten")
	}
	if series := scrapeTarget(t, root); strings.Contains(series, string(ws)) {
		t.Fatalf("the forgotten workspace keeps its series:\n%s", series)
	}
}

// scrapeTarget reads the metrics of the daemon advertised under ROOT.
func scrapeTarget(t *testing.T, root string) string {
	t.Helper()
	raw, err := os.ReadFile(metrics.TargetPath(root, metrics.ProgramDaemon))
	if err != nil {
		t.Fatalf("read the metrics target: %v", err)
	}
	var targets []struct {
		Targets []string `json:"targets"`
	}
	if err := json.Unmarshal(raw, &targets); err != nil || len(targets) != 1 || len(targets[0].Targets) != 1 {
		t.Fatalf("metrics target = %s (%v), want one address", raw, err)
	}
	resp, err := http.Get("http://" + targets[0].Targets[0] + metrics.Path)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape = %d (%v):\n%s", resp.StatusCode, err, body)
	}
	return string(body)
}

// registerLinked registers a workspace on a linked worktree of /repo: a
// repository's lead never finishes.
func registerLinked(t *testing.T, db wsm.DB) ids.WorkspaceID {
	t.Helper()
	ctx := context.Background()
	if _, _, err := db.RegisterWorkspace(ctx, "/repo", workspacestate.RegisterFacts{Name: "main", Branch: "master", RepoDir: "/repo", DefaultBranch: "master"}); err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	ws, _, err := db.RegisterWorkspace(ctx, "/repo-feature", workspacestate.RegisterFacts{Name: "feature", Branch: "feature", ParentBranch: "master", RepoDir: "/repo", DefaultBranch: "master"})
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	return ws.ID
}
