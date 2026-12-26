package wsm

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// servedFact is one of the facts a roster derives: its write, and whether a
// workspace holds what the write wrote.
type servedFact struct {
	name  string
	op    string
	write func(s DB, daemon InstanceID, id WorkspaceID) error
	holds func(ws Workspace) bool
}

var servedFactInstant = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

func servedFacts() []servedFact {
	ctx := context.Background()
	return []servedFact{
		{name: "the last turn's result", op: "daemon.wsm.set_result",
			write: func(s DB, daemon InstanceID, id WorkspaceID) error {
				return s.SetResult(ctx, id, daemon, &TurnResult{End: TurnResultFailed})
			},
			holds: func(ws Workspace) bool { return ws.Result != nil && ws.Result.End == TurnResultFailed }},
		{name: "the viewed fact", op: "daemon.wsm.set_viewed_status",
			write: func(s DB, daemon InstanceID, id WorkspaceID) error {
				return s.SetViewedStatus(ctx, id, daemon, "done")
			},
			holds: func(ws Workspace) bool { return ws.ViewedStatus == "done" }},
		{name: "the status change instant", op: "daemon.wsm.set_status_changed_at",
			write: func(s DB, daemon InstanceID, id WorkspaceID) error {
				return s.SetStatusChangedAt(ctx, id, daemon, servedFactInstant)
			},
			holds: func(ws Workspace) bool {
				return ws.StatusChangedAt != nil && ws.StatusChangedAt.Equal(servedFactInstant)
			}},
		{name: "the visibility", op: "daemon.wsm.set_visibilities",
			write: func(s DB, daemon InstanceID, id WorkspaceID) error {
				return s.SetVisibilities(ctx, daemon, map[WorkspaceID]Visibility{id: Selected})
			},
			holds: func(ws Workspace) bool { return ws.Visibility == Selected }},
	}
}

func TestARostersFactIsWrittenOnlyByTheDaemonThatMayWriteIt(t *testing.T) {
	servers := []struct {
		name   string
		server InstanceID
		taken  bool
	}{
		{name: "served by the writer", server: thisDaemon, taken: true},
		{name: "served by no daemon", taken: true},
		{name: "served by another daemon", server: otherDaemon},
	}
	for _, fact := range servedFacts() {
		for _, tt := range servers {
			t.Run(fact.name+"/"+tt.name, func(t *testing.T) {
				// Arrange
				ctx := context.Background()
				s, log := testStore(t)
				ws := testWorkspace(t, s)
				if tt.server != "" {
					if err := s.ClaimServing(ctx, ws.ID, tt.server); err != nil {
						t.Fatalf("ClaimServing: %v", err)
					}
				}

				// Act
				err := fact.write(s, thisDaemon, ws.ID)

				// Assert
				var refused *ServingError
				if tt.taken && err != nil {
					t.Fatalf("the write = %v, want it made", err)
				}
				if !tt.taken && (!errors.As(err, &refused) || *refused != ServingError{Workspace: ws.ID, Holder: otherDaemon, Claimant: thisDaemon}) {
					t.Fatalf("the write = %v, want it refused naming the workspace and both daemons", err)
				}
				got, err := s.Workspace(ctx, ws.ID)
				if err != nil {
					t.Fatalf("Workspace: %v", err)
				}
				if fact.holds(got) != tt.taken {
					t.Fatalf("the workspace = %+v, want the write made: %v", got, tt.taken)
				}
				record, recorded := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: fact.op})
				if recorded == tt.taken {
					t.Fatalf("records = %+v, want a refusal recorded at INFO: %v", log.Records(), !tt.taken)
				}
				if !tt.taken && (record.Context[dlog.KeyWorkspaceID] != string(ws.ID) || record.Context["holder"] != string(otherDaemon) || record.Context["instance"] != string(thisDaemon)) {
					t.Fatalf("the refusal's record = %+v, want the workspace and both daemons", record.Context)
				}
			})
		}
	}
}

func TestARostersFactNamingNoDaemonIsRefused(t *testing.T) {
	handles := []struct {
		name string
		open func(t *testing.T) (DB, WorkspaceID, *dlog.TestLogger)
	}{
		{name: "a handle that writes", open: func(t *testing.T) (DB, WorkspaceID, *dlog.TestLogger) {
			s, log := testStore(t)
			return s, testWorkspace(t, s).ID, log
		}},
		{name: "a handle that only reads", open: readOnlyWithWorkspace},
	}
	for _, fact := range servedFacts() {
		for _, handle := range handles {
			t.Run(fact.name+"/"+handle.name, func(t *testing.T) {
				// Arrange
				s, id, log := handle.open(t)

				// Act
				err := fact.write(s, "", id)

				// Assert
				if !errors.Is(err, errEmptyInstance) {
					t.Fatalf("the write = %v, want the missing instance refused", err)
				}
				if !loggedOperation(log, fact.op, dlog.LevelError) {
					t.Fatalf("records = %+v, want the refusal at ERROR", log.Records())
				}
				if got, err := s.Workspace(context.Background(), id); err != nil || fact.holds(got) {
					t.Fatalf("Workspace = %+v, %v, want nothing written", got, err)
				}
			})
		}
	}
}

func TestVisibilitiesOfTwoDaemonsWorkspacesWriteTheWritersOwn(t *testing.T) {
	// Arrange
	ctx := context.Background()
	s, _ := testStore(t)
	mine, theirs := testWorkspaceNamed(t, s, "mine"), testWorkspaceNamed(t, s, "theirs")
	for id, daemon := range map[WorkspaceID]InstanceID{mine.ID: thisDaemon, theirs.ID: otherDaemon} {
		if err := s.ClaimServing(ctx, id, daemon); err != nil {
			t.Fatalf("ClaimServing: %v", err)
		}
	}

	// Act
	err := s.SetVisibilities(ctx, thisDaemon, map[WorkspaceID]Visibility{mine.ID: Selected, theirs.ID: Selected})

	// Assert
	var refused *ServingError
	if !errors.As(err, &refused) || refused.Workspace != theirs.ID {
		t.Fatalf("SetVisibilities = %v, want the other daemon's workspace refused", err)
	}
	for id, want := range map[WorkspaceID]Visibility{mine.ID: Selected, theirs.ID: NotVisible} {
		if got, err := s.Workspace(ctx, id); err != nil || got.Visibility != want {
			t.Fatalf("Workspace(%s).Visibility = %v, %v; want %v", id, got.Visibility, err, want)
		}
	}
}

func TestAVisibilityTheRowHoldsLeavesTheRevision(t *testing.T) {
	// Arrange
	ctx := context.Background()
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if err := s.SetVisibilities(ctx, thisDaemon, map[WorkspaceID]Visibility{ws.ID: Selected}); err != nil {
		t.Fatalf("SetVisibilities: %v", err)
	}
	before := registryStamp(t, s).Revision

	// Act
	err := s.SetVisibilities(ctx, thisDaemon, map[WorkspaceID]Visibility{ws.ID: Selected})

	// Assert
	if err != nil {
		t.Fatalf("SetVisibilities: %v", err)
	}
	if after := registryStamp(t, s).Revision; after != before {
		t.Fatalf("revision %d -> %d, want it standing: every other daemon re-reads the registry when it moves", before, after)
	}
}

// TestAFactHeldForAnotherDaemonsWorkspaceIsDroppedAtThePromotion: what a
// joining daemon derived of a workspace it never took is not its to write.
func TestAFactHeldForAnotherDaemonsWorkspaceIsDroppedAtThePromotion(t *testing.T) {
	for _, fact := range servedFacts() {
		if fact.op != "daemon.wsm.set_status_changed_at" && fact.op != "daemon.wsm.set_visibilities" {
			continue
		}
		t.Run(fact.name, func(t *testing.T) {
			// Arrange: another daemon serves the workspace, and this handle holds
			// a fact of it.
			ctx := context.Background()
			writer, _ := fileStore(t)
			ws := testWorkspace(t, writer)
			if err := writer.ClaimServing(ctx, ws.ID, otherDaemon); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
			log := dlog.NewTestLogger()
			joining, err := OpenReadOnly(ctx, writer.path, WithUnsyncedWrites(), WithLogger(log))
			if err != nil {
				t.Fatalf("OpenReadOnly: %v", err)
			}
			t.Cleanup(func() { joining.Close() })
			if err := fact.write(joining, thisDaemon, ws.ID); err != nil {
				t.Fatalf("the held write = %v, want it held", err)
			}

			// Act
			if err := joining.Promote(ctx); err != nil {
				t.Fatalf("Promote: %v", err)
			}

			// Assert
			if got, err := joining.Workspace(ctx, ws.ID); err != nil || fact.holds(got) {
				t.Fatalf("Workspace = %+v, %v, want the held fact dropped", got, err)
			}
			if !loggedOperation(log, fact.op, dlog.LevelInfo) {
				t.Fatalf("records = %+v, want the refusal at INFO", log.Records())
			}
		})
	}
}

// TestThePromotionRecordsTheHeldVisibilitiesBesideARefusedOne: the workspaces
// no daemon serves are written though another's is refused.
func TestThePromotionRecordsTheHeldVisibilitiesBesideARefusedOne(t *testing.T) {
	// Arrange
	ctx := context.Background()
	writer, _ := fileStore(t)
	theirs, free := testWorkspace(t, writer), testWorkspace(t, writer)
	if err := writer.ClaimServing(ctx, theirs.ID, otherDaemon); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	log := dlog.NewTestLogger()
	joining, err := OpenReadOnly(ctx, writer.path, WithUnsyncedWrites(), WithLogger(log))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	t.Cleanup(func() { joining.Close() })
	if err := joining.SetVisibilities(ctx, thisDaemon, map[WorkspaceID]Visibility{theirs.ID: Selected, free.ID: Selected}); err != nil {
		t.Fatalf("SetVisibilities: %v", err)
	}

	// Act
	if err := joining.Promote(ctx); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	// Assert
	if got, err := joining.Workspace(ctx, free.ID); err != nil || got.Visibility != Selected {
		t.Fatalf("the free workspace = %+v, %v, want its held visibility written", got, err)
	}
	for _, r := range log.Records() {
		if r.Level == dlog.LevelDebug && r.Operation == "daemon.wsm.set_visibilities" && r.Context["refused"] == true {
			return
		}
	}
	t.Fatalf("records = %+v, want the promotion's write at DEBUG, stating a refused one", log.Records())
}
