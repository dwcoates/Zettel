package wsm

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
)

// dirBehind is where moveBehind moves a workspace.
const dirBehind = "/behind/the/store"

// moveBehind rewrites WS's directory without the store's write path, so a later
// WorkspaceDir says whether it asked the database: it answers dirBehind only
// when it did.
func moveBehind(t *testing.T, s *store, ws WorkspaceID) {
	t.Helper()
	corrupt(t, s, `UPDATE workspaces SET dir = ? WHERE id = ?`, dirBehind, ws)
}

// servedBehind makes BY the workspace's serving instance as another daemon's
// write does, without this handle's write path. An empty BY is none.
func servedBehind(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
	t.Helper()
	corrupt(t, s, `UPDATE workspaces SET serving_instance = NULLIF(?, '') WHERE id = ?`, string(by), ws)
}

// servedWorkspace is a linked workspace this handle serves, its directory
// already asked for once.
func servedWorkspace(t *testing.T, s *store) (Workspace, InstanceID) {
	t.Helper()
	ws, instance := testLinkedWorkspace(t, s), NewInstanceID()
	if err := s.ClaimServing(context.Background(), ws.ID, instance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	if dir, err := s.WorkspaceDir(context.Background(), ws.ID); err != nil || dir != ws.Dir {
		t.Fatalf("WorkspaceDir = %q, %v; want %q", dir, err, ws.Dir)
	}
	return ws, instance
}

func TestAServedWorkspacesDirectoryIsReadOnce(t *testing.T) {
	tests := []struct {
		name string
		// between is what the handle writes after the first answer.
		between func(t *testing.T, s *store, ws WorkspaceID, by InstanceID)
	}{
		{name: "with nothing written since", between: func(*testing.T, *store, WorkspaceID, InstanceID) {}},
		{name: "after a write that moves no directory", between: func(t *testing.T, s *store, ws WorkspaceID, _ InstanceID) {
			if err := s.Rename(context.Background(), ws, "renamed", nil); err != nil {
				t.Fatalf("Rename: %v", err)
			}
		}},
		{name: "after it is claimed again", between: func(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
			if err := s.ClaimServing(context.Background(), ws, by); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws, by := servedWorkspace(t, s)
			moveBehind(t, s, ws.ID)
			tt.between(t, s, ws.ID, by)

			// Act
			dir, err := s.WorkspaceDir(context.Background(), ws.ID)

			// Assert
			if err != nil || dir != ws.Dir {
				t.Fatalf("WorkspaceDir = %q, %v; want the kept %q with no read", dir, err, ws.Dir)
			}
		})
	}
}

func TestAKeptDirectoryIsAnsweredOnAnEndedContext(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws, _ := servedWorkspace(t, s)
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	dir, err := s.WorkspaceDir(ended, ws.ID)

	// Assert
	if err != nil || dir != ws.Dir {
		t.Fatalf("WorkspaceDir = %q, %v; want the kept %q", dir, err, ws.Dir)
	}
}

// TestAWriteThatCanMoveADirectoryIsFollowed pins that no kept directory
// outlives a write that could have changed the answer, or the claim it was kept
// under.
func TestAWriteThatCanMoveADirectoryIsFollowed(t *testing.T) {
	ctx := context.Background()
	finish := Finish{At: instant, By: FinishByUser, Outcome: OutcomeAbandoned}
	tests := []struct {
		name  string
		write func(t *testing.T, s *store, ws Workspace, by InstanceID)
		want  func(ws Workspace) string
		// gone is that the workspace is no longer recorded.
		gone bool
	}{
		{name: "the workspace's own move", want: func(ws Workspace) string { return "/moved/" + string(ws.ID) }, write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			if err := s.Rename(ctx, ws.ID, "moved", &MoveTarget{Branch: "moved", Dir: "/moved/" + string(ws.ID)}); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if _, moved, err := s.CompleteMove(ctx, ws.ID); err != nil || !moved {
				t.Fatalf("CompleteMove = %v, %v; want a move completed", moved, err)
			}
		}},
		{name: "another workspace vacating its directory", write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			landed := testLinkedWorkspaceNamed(t, s, "landed")
			if err := s.write(ctx, "test.vacate", dlog.Context{}, func(ctx context.Context, tx *sql.Tx) error {
				landed.MergedAt = &instant
				return vacateLandedDir(ctx, tx, landed)
			}); err != nil {
				t.Fatalf("vacateLandedDir: %v", err)
			}
		}},
		{name: "a directory respelled", write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			other := testLinkedWorkspaceNamed(t, s, "respelled")
			if err := s.respell(ctx, spelledRow{id: other.ID, dir: other.Dir}, other.Dir+"-respelled"); err != nil {
				t.Fatalf("respell: %v", err)
			}
		}},
		{name: "its release", write: func(t *testing.T, s *store, ws Workspace, by InstanceID) {
			if err := s.ReleaseServing(ctx, ws.ID, by); err != nil {
				t.Fatalf("ReleaseServing: %v", err)
			}
		}},
		{name: "a refused release", write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			var refused *ServingError
			if err := s.ReleaseServing(ctx, ws.ID, NewInstanceID()); !errors.As(err, &refused) {
				t.Fatalf("ReleaseServing = %v, want a *ServingError", err)
			}
		}},
		{name: "a claim another instance holds", write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			if claimed, _, err := s.ClaimUnownedServing(ctx, ws.ID, NewInstanceID()); err != nil || claimed {
				t.Fatalf("ClaimUnownedServing = %v, %v; want the claim lost", claimed, err)
			}
		}},
		{name: "every other instance's release", write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			if released, err := s.ReleaseOthersServing(ctx, lastdaemontest.Last(t, string(NewInstanceID()))); err != nil || len(released) != 1 {
				t.Fatalf("ReleaseOthersServing = %v, %v; want the workspace's row released", released, err)
			}
		}},
		{name: "the release of its instance once that ended", write: func(t *testing.T, s *store, ws Workspace, by InstanceID) {
			if released, err := s.ReleaseEndedServing(ctx, lastdaemontest.Ended(t, string(by))); err != nil || len(released) != 1 {
				t.Fatalf("ReleaseEndedServing = %v, %v; want the workspace's row released", released, err)
			}
		}},
		{name: "its finish", write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			if err := s.MarkFinished(ctx, ws.ID, finish); err != nil {
				t.Fatalf("MarkFinished: %v", err)
			}
		}},
		{name: "its removal", gone: true, write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			if _, err := s.Forget(ctx, ws.ID); err != nil {
				t.Fatalf("Forget: %v", err)
			}
		}},
		{name: "its repository's removal", gone: true, write: func(t *testing.T, s *store, ws Workspace, _ InstanceID) {
			if err := s.write(ctx, "test.delete", dlog.Context{}, func(ctx context.Context, tx *sql.Tx) error {
				return deleteWorkspacesOf(ctx, tx, ws.Repo)
			}); err != nil {
				t.Fatalf("deleteWorkspacesOf: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws, by := servedWorkspace(t, s)
			moveBehind(t, s, ws.ID)

			// Act
			tt.write(t, s, ws, by)
			dir, err := s.WorkspaceDir(ctx, ws.ID)

			// Assert
			if tt.gone {
				if !errors.Is(err, ErrNotFound) {
					t.Fatalf("WorkspaceDir = %q, %v; want ErrNotFound", dir, err)
				}
				if len(s.dirs.served) != 0 || len(s.dirs.dirs) != 0 {
					t.Fatalf("a removed workspace is still held: served %v, dirs %v", s.dirs.served, s.dirs.dirs)
				}
				return
			}
			want := dirBehind
			if tt.want != nil {
				want = tt.want(ws)
			}
			if err != nil || dir != want {
				t.Fatalf("WorkspaceDir = %q, %v; want the row's %q", dir, err, want)
			}
		})
	}
}

func TestAWorkspaceThisHandleDoesNotServeIsReadEveryTime(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if dir, err := s.WorkspaceDir(context.Background(), ws.ID); err != nil || dir != ws.Dir {
		t.Fatalf("WorkspaceDir = %q, %v; want %q", dir, err, ws.Dir)
	}
	moveBehind(t, s, ws.ID)

	// Act
	dir, err := s.WorkspaceDir(context.Background(), ws.ID)

	// Assert
	if err != nil || dir != dirBehind {
		t.Fatalf("WorkspaceDir = %q, %v; want the row's %q", dir, err, dirBehind)
	}
}

// TestAReopenedWorkspaceIsServed pins that a reopen, which writes the serving
// instance with the row, is a claim like any other.
func TestAReopenedWorkspaceIsServed(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws, by := servedWorkspace(t, s)
	if err := s.MarkFinished(context.Background(), ws.ID, Finish{At: time.Now(), By: FinishByUser, Outcome: OutcomeAbandoned}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}

	// Act
	if err := s.Reopen(context.Background(), ws.ID, by); err != nil {
		t.Fatalf("Reopen: %v", err)
	}

	// Assert
	if s.ServingClaim(ws.ID) == 0 {
		t.Fatal("a reopened workspace is not served")
	}
}

func TestAFailedDirectoryReadKeepsNothing(t *testing.T) {
	t.Run("an unknown workspace is ErrNotFound at debug", func(t *testing.T) {
		// Arrange
		s, log := testStore(t)

		// Act
		dir, err := s.WorkspaceDir(context.Background(), "absent")

		// Assert
		if !errors.Is(err, ErrNotFound) || dir != "" || len(s.dirs.dirs) != 0 {
			t.Fatalf("WorkspaceDir = %q, %v with %v kept; want ErrNotFound and nothing kept", dir, err, s.dirs.dirs)
		}
		if !loggedOperation(log, "daemon.wsm.workspace_dir", "debug") {
			t.Fatalf("the absent record was not logged at debug: %v", log.Records())
		}
	})
	t.Run("a broken read is an error", func(t *testing.T) {
		// Arrange
		s, log := testStore(t)
		ws := testWorkspace(t, s)
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		// Act
		dir, err := s.WorkspaceDir(context.Background(), ws.ID)

		// Assert
		if err == nil || dir != "" {
			t.Fatalf("WorkspaceDir on a closed handle = %q, %v; want an error", dir, err)
		}
		if !loggedOperation(log, "daemon.wsm.workspace_dir", "error") {
			t.Fatalf("the broken read was not logged at error: %v", log.Records())
		}
	})
}

func TestAReadOnlyHandleKeepsNoDirectory(t *testing.T) {
	// Arrange
	ro, ws, _ := readOnlyDurableStore(t)

	// Act
	dir, err := ro.WorkspaceDir(context.Background(), ws)

	// Assert
	if err != nil || dir == "" {
		t.Fatalf("WorkspaceDir = %q, %v; want the row's directory", dir, err)
	}
	if kept := ro.(*store).dirs.dirs; len(kept) != 0 {
		t.Fatalf("a read-only handle kept %v", kept)
	}
}

func TestAWriteThatDidNotCommitClaimsNothingAndStillDrops(t *testing.T) {
	// Arrange
	book := dirBook{served: map[WorkspaceID]uint64{"moved": 1, "released": 2}, dirs: map[WorkspaceID]string{"moved": "/a", "released": "/b"}}

	// Act
	book.apply(&dirNotes{moved: true, serving: map[WorkspaceID]servingNote{"claimed": servingTaken, "released": servingGivenUp}}, false)

	// Assert
	if book.claim("claimed") != 0 || book.claim("released") != 0 || book.claim("moved") != 1 {
		t.Fatalf("served = %v, want only the workspace the write did not name", book.served)
	}
	if len(book.dirs) != 0 {
		t.Fatalf("dirs = %v, want every one dropped", book.dirs)
	}
}

func TestAStatementThatCanMoveADirectoryOutsideAWritePanics(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a directory noted outside the write path did not panic")
		}
	}()

	// Act
	noteDirsMoved(context.Background())
}

func TestServingClaimNamesAnUnbrokenClaim(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		between func(t *testing.T, s *store, ws WorkspaceID, by InstanceID)
		// want judges the claim after BETWEEN against the one before it.
		want func(before, after uint64) bool
	}{
		{name: "claimed again while served", want: func(before, after uint64) bool { return after == before }, between: func(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
			if err := s.ClaimServing(ctx, ws, by); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
		}},
		{name: "claimed back from another daemon", want: func(before, after uint64) bool { return after != 0 && after != before }, between: func(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
			servedBehind(t, s, ws, NewInstanceID())
			if err := s.ClaimServing(ctx, ws, by); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
		}},
		{name: "claimed back after another daemon released it", want: func(before, after uint64) bool { return after != 0 && after != before }, between: func(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
			servedBehind(t, s, ws, "")
			if claimed, _, err := s.ClaimUnownedServing(ctx, ws, by); err != nil || !claimed {
				t.Fatalf("ClaimUnownedServing = %v, %v; want the claim taken back", claimed, err)
			}
		}},
		{name: "released", want: func(_, after uint64) bool { return after == 0 }, between: func(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
			if err := s.ReleaseServing(ctx, ws, by); err != nil {
				t.Fatalf("ReleaseServing: %v", err)
			}
		}},
		{name: "released and taken back", want: func(before, after uint64) bool { return after != 0 && after != before }, between: func(t *testing.T, s *store, ws WorkspaceID, by InstanceID) {
			if err := s.ReleaseServing(ctx, ws, by); err != nil {
				t.Fatalf("ReleaseServing: %v", err)
			}
			if claimed, _, err := s.ClaimUnownedServing(ctx, ws, by); err != nil || !claimed {
				t.Fatalf("ClaimUnownedServing = %v, %v; want the claim taken back", claimed, err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws, by := servedWorkspace(t, s)
			before := s.ServingClaim(ws.ID)

			// Act
			tt.between(t, s, ws.ID, by)

			// Assert
			if after := s.ServingClaim(ws.ID); before == 0 || !tt.want(before, after) {
				t.Fatalf("the claim went from %d to %d", before, after)
			}
		})
	}
}

func TestADirectoryIsReadAgainOnceItsWorkspaceIsClaimedBackFromAnotherDaemon(t *testing.T) {
	// Arrange: another daemon served the workspace and moved it.
	s, _ := testStore(t)
	ws, by := servedWorkspace(t, s)
	servedBehind(t, s, ws.ID, NewInstanceID())
	moveBehind(t, s, ws.ID)
	if err := s.ClaimServing(context.Background(), ws.ID, by); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}

	// Act
	dir, err := s.WorkspaceDir(context.Background(), ws.ID)

	// Assert
	if err != nil || dir != dirBehind {
		t.Fatalf("WorkspaceDir = %q, %v; want %q as the other daemon left it", dir, err, dirBehind)
	}
}

// moveWorkspace moves WS's directory through the store's write path, and
// answers where to.
func moveWorkspace(t *testing.T, s *store, ws WorkspaceID) string {
	t.Helper()
	to := "/moved/" + string(ws)
	if err := s.Rename(bounded(t), ws, "moved", &MoveTarget{Branch: "moved", Dir: to}); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, moved, err := s.CompleteMove(bounded(t), ws); err != nil || !moved {
		t.Fatalf("CompleteMove = %v, %v; want a move completed", moved, err)
	}
	return to
}

// unkeptWorkspace is a workspace this handle serves whose directory is not kept.
func unkeptWorkspace(t *testing.T, s *store) Workspace {
	t.Helper()
	ws := testLinkedWorkspace(t, s)
	if err := s.ClaimServing(bounded(t), ws.ID, NewInstanceID()); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	return ws
}

// TestAMoveBesideADirectorysReadIsFollowed pins that a directory read while a
// write moves it is never kept as it was: the read runs beside the write, on a
// connection of its own. The move is made at each reading the operation takes of
// the store's clock: before it waits for a connection, once it has one, and once
// it has read the row and given the connection back.
func TestAMoveBesideADirectorysReadIsFollowed(t *testing.T) {
	for at, name := range []string{"before it has a connection", "before it reads the row", "after it read the row"} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			ws := unkeptWorkspace(t, s)
			now, readings, moved := s.now, 0, ""
			s.now = func() time.Time {
				if readings++; readings == at+1 {
					moved = moveWorkspace(t, s, ws.ID)
				}
				return now()
			}
			if _, err := s.WorkspaceDir(bounded(t), ws.ID); err != nil {
				t.Fatalf("WorkspaceDir beside the move: %v", err)
			}
			if moved == "" {
				t.Fatalf("the operation read the clock %d times, so nothing moved beside it", readings)
			}

			// Act
			dir, err := s.WorkspaceDir(bounded(t), ws.ID)

			// Assert
			if err != nil || dir != moved {
				t.Fatalf("WorkspaceDir = %q, %v; want %q, where the workspace moved", dir, err, moved)
			}
		})
	}
}

// TestADirectoryReadInsideAnOlderReadIsNotKept pins that a directory asked for
// inside another read, which sees the state that read began on, is answered from
// it and not kept.
func TestADirectoryReadInsideAnOlderReadIsNotKept(t *testing.T) {
	// Arrange: the outer read has begun on the state before the move.
	s, _ := fileStore(t)
	ws := unkeptWorkspace(t, s)
	moved, inside := "", ""
	if err := s.read(bounded(t), opTestRead, nil, func(ctx context.Context) (err error) {
		if _, err := taskCount(ctx, s); err != nil {
			return err
		}
		moved = moveWorkspace(t, s, ws.ID)
		inside, err = s.WorkspaceDir(ctx, ws.ID)
		return err
	}); err != nil {
		t.Fatalf("the outer read: %v", err)
	}

	// Act
	dir, err := s.WorkspaceDir(bounded(t), ws.ID)

	// Assert
	if inside != ws.Dir {
		t.Fatalf("inside the older read WorkspaceDir = %q, want that read's %q", inside, ws.Dir)
	}
	if err != nil || dir != moved {
		t.Fatalf("WorkspaceDir = %q, %v; want %q, where the workspace moved", dir, err, moved)
	}
}

func TestADirectoryIsKeptOnlyWithNoChangeSinceItsReadBegan(t *testing.T) {
	tests := []struct {
		name string
		// between is the write applied while the directory is read.
		between  dirNotes
		wantKept bool
	}{
		{name: "nothing applied", wantKept: true},
		{name: "a directory moved", between: dirNotes{moved: true}},
		{name: "a workspace claimed", between: dirNotes{serving: map[WorkspaceID]servingNote{"w1": servingTaken}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			book := dirBook{served: map[WorkspaceID]uint64{"w1": 1}, claims: 1}
			_, _, changes := book.kept("w1")
			book.apply(&tt.between, true)

			// Act
			book.keep("w1", "/a", changes)

			// Assert
			if _, kept, _ := book.kept("w1"); kept != tt.wantKept {
				t.Fatalf("kept = %v, want %v", kept, tt.wantKept)
			}
		})
	}
}
