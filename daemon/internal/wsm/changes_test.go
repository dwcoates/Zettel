package wsm

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// changeBound is one wait's failure bound for a commit's report.
const changeBound = 5 * time.Second

func TestChangesReportsACommit(t *testing.T) {
	cases := []struct {
		name string
		// open answers the handle under test and a second handle on the same
		// database (the same one when there is no second).
		open func(t *testing.T) (watched, writer *store)
	}{
		{name: "an in-memory database's own commit", open: func(t *testing.T) (*store, *store) {
			s, _ := testStore(t)
			return s, s
		}},
		{name: "a file database's own commit", open: func(t *testing.T) (*store, *store) {
			s, _ := fileStore(t)
			return s, s
		}},
		{name: "a commit by another handle on the same file", open: func(t *testing.T) (*store, *store) {
			s, _ := fileStore(t)
			other, err := Open(context.Background(), s.path, WithUnsyncedWrites())
			if err != nil {
				t.Fatalf("Open a second handle: %v", err)
			}
			t.Cleanup(func() { other.Close() })
			return s, other.(*store)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			watched, writer := tc.open(t)
			ctx, cancel := context.WithTimeout(context.Background(), changeBound)
			defer cancel()
			changes, stop := watched.Changes(ctx)
			defer stop()

			// Act
			if err := writer.SetMergedSectionFolded(ctx, true); err != nil {
				t.Fatalf("SetMergedSectionFolded: %v", err)
			}
			var err error
			select {
			case err = <-changes:
			case <-ctx.Done():
				t.Fatalf("no commit was reported within %s", changeBound)
			}

			// Assert
			if err != nil {
				t.Fatalf("Changes reported %v, want the commit", err)
			}
		})
	}
}

func TestChangesOnAnInMemoryDatabaseIgnoresAWriteThatFailed(t *testing.T) {
	// Arrange: a read-only refusal is a write that never commits.
	s, _ := testStore(t)
	changes, stop := s.Changes(context.Background())
	defer stop()

	// Act
	err := s.write(context.Background(), "daemon.test.write", nil, func(context.Context, *sql.Tx) error { return errors.New("refused") })

	// Assert
	if err == nil {
		t.Fatalf("write = nil, want the refusal")
	}
	select {
	case got := <-changes:
		t.Fatalf("Changes reported %v for a write that did not commit", got)
	default:
	}
}

func TestChangesStopEndsTheReports(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	changes, stop := s.Changes(context.Background())

	// Act
	stop()
	if err := s.SetMergedSectionFolded(context.Background(), true); err != nil {
		t.Fatalf("SetMergedSectionFolded: %v", err)
	}

	// Assert
	select {
	case got := <-changes:
		t.Fatalf("Changes reported %v after its stop", got)
	default:
	}
}

func TestCommitPathsNameTheDirectoryTheLogAndTheCommitSignalButNoLockedFile(t *testing.T) {
	// Arrange
	path := filepath.Join("/state", "wsm.db")

	// Act
	got := CommitPaths(path)

	// Assert: never the database or its -shm, which SQLite holds POSIX locks on.
	want := []string{"/state", "/state/wsm.db-wal", "/state/wsm.db-commits"}
	if !slices.Equal(got, want) {
		t.Fatalf("CommitPaths = %v, want %v", got, want)
	}
}

func TestACommittedWriteOfAFileDatabaseWritesTheCommitSignal(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	signal := CommitSignalPath(s.path)
	if err := os.Remove(signal); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove the signal: %v", err)
	}

	// Act
	err := s.SetMergedSectionFolded(context.Background(), true)

	// Assert
	info, statErr := os.Stat(signal)
	if err != nil || statErr != nil || info.Size() != 1 {
		t.Fatalf("write = %v, signal = %v (%v), want the commit and a one-byte signal", err, info, statErr)
	}
}

func TestAWriteThatFailedWritesNoCommitSignal(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	signal := CommitSignalPath(s.path)
	if err := os.Remove(signal); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove the signal: %v", err)
	}

	// Act
	err := s.write(context.Background(), "daemon.test.write", nil, func(context.Context, *sql.Tx) error { return errors.New("refused") })

	// Assert
	if _, statErr := os.Stat(signal); err == nil || !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("write = %v, signal stat = %v; want the refusal and no signal", err, statErr)
	}
}

func TestTheCommitSignalNeverGrows(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "wsm.db-commits")
	signal := commitSignal{open: openCommitSignal}
	t.Cleanup(func() { _ = signal.Close() })

	// Act
	err := errors.Join(signal.write(path), signal.write(path), signal.write(path))

	// Assert
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || info.Size() != 1 {
		t.Fatalf("writes = %v, signal = %v (%v); want one byte", err, info, statErr)
	}
}

func TestAnUnwritableCommitSignalIsAnErrorAndTheCommitStands(t *testing.T) {
	// Arrange: a directory where the signal file belongs cannot be written.
	s, log := fileStore(t)
	signal := CommitSignalPath(s.path)
	if err := os.Remove(signal); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove the signal: %v", err)
	}
	if err := os.Mkdir(signal, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Act
	err := s.SetMergedSectionFolded(context.Background(), true)

	// Assert
	if err != nil {
		t.Fatalf("write = %v, want the commit to stand", err)
	}
	records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSignalCommit})
	if len(records) != 1 || records[0].Context["path"] != signal || records[0].Context["error"] == nil {
		t.Fatalf("records = %+v, want one ERROR naming the signal and its cause", log.Records())
	}
}

// A HELD SIGNAL NEEDS NO DESCRIPTOR, so a shortage after the first commit
// loses none.
func TestAHeldCommitSignalIsWrittenThroughAShortage(t *testing.T) {
	// Arrange: one signal written, the file emptied, then every open refused.
	path := filepath.Join(t.TempDir(), "wsm.db-commits")
	signal := commitSignal{open: openCommitSignal}
	t.Cleanup(func() { _ = signal.Close() })
	if err := signal.write(path); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	signal.open = func(string) (*os.File, error) { return nil, syscall.ENFILE }

	// Act
	err := signal.write(path)

	// Assert
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || info.Size() != 1 {
		t.Fatalf("write = %v, signal = %v (%v); want it written with no open", err, info, statErr)
	}
}

func TestACommitSignalRemovedOrReplacedIsOpenedAgain(t *testing.T) {
	tests := []struct {
		name   string
		change func(path string) error
	}{
		{name: "removed", change: os.Remove},
		{name: "replaced", change: func(path string) error {
			return errors.Join(os.WriteFile(path+".new", nil, 0o600), os.Rename(path+".new", path))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "wsm.db-commits")
			signal := commitSignal{open: openCommitSignal}
			t.Cleanup(func() { _ = signal.Close() })
			if err := errors.Join(signal.write(path), tt.change(path)); err != nil {
				t.Fatalf("arrange: %v", err)
			}

			// Act
			err := signal.write(path)

			// Assert
			info, statErr := os.Stat(path)
			if err != nil || statErr != nil || info.Size() != 1 {
				t.Fatalf("write = %v, signal = %v (%v); want the file at the path written", err, info, statErr)
			}
		})
	}
}

func TestARefusedCommitSignalIsWrittenAtTheNextCommit(t *testing.T) {
	// Arrange: the first open is refused.
	path := filepath.Join(t.TempDir(), "wsm.db-commits")
	signal := commitSignal{open: func(string) (*os.File, error) { return nil, syscall.ENFILE }}
	t.Cleanup(func() { _ = signal.Close() })

	// Act
	refused := signal.write(path)
	signal.open = openCommitSignal
	err := signal.write(path)

	// Assert
	if !errors.Is(refused, syscall.ENFILE) || err != nil {
		t.Fatalf("writes = %v then %v, want the refusal and then the signal", refused, err)
	}
}

func TestFollowingCommitsKeepsTheHandlesSharedLockOnTheDatabase(t *testing.T) {
	// Arrange: a file database followed, then a commit, whose report comes
	// only after every followed path was closed and watched again.
	s, _ := fileStore(t)
	changes, stop := s.Changes(context.Background())
	t.Cleanup(stop)
	if err := s.SetMergedSectionFolded(context.Background(), true); err != nil {
		t.Fatalf("SetMergedSectionFolded: %v", err)
	}
	select {
	case err := <-changes:
		if err != nil {
			t.Fatalf("Changes = %v, want the commit", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Changes never reported the commit")
	}

	// Act: another process asks who holds SQLite's shared range.
	held, err := sharedLockHolder(s.path)

	// Assert: this handle still holds it, so no other connection can take
	// itself for the last and delete the -wal under it.
	if err != nil || held != os.Getpid() {
		t.Fatalf("shared range held by pid %d (%v), want this process %d", held, err, os.Getpid())
	}
}
