package wsm

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// opTestPass is the operation these writes record under.
const opTestPass = "daemon.wsm.test_pass"

// syncFull is PRAGMA synchronous's FULL: a commit is flushed before it answers.
const syncFull = 2

// setPragma runs PRAGMA on S's one connection and answers what it says.
func setPragma(t *testing.T, s *store, pragma string) int {
	t.Helper()
	value := 0
	if err := s.read(context.Background(), opTestPass, nil, func(ctx context.Context) (err error) {
		value, err = runPragma(ctx, s.q(ctx), pragma)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", pragma, err)
	}
	return value
}

// flushingStore is a file store whose commits are flushed as a live daemon's
// are.
func flushingStore(t *testing.T) *store {
	t.Helper()
	s, _ := fileStore(t)
	setPragma(t, s, `PRAGMA synchronous = 2`)
	return s
}

// failPragma makes S fail the pragma FAILS and run every other.
func failPragma(s *store, fails string) error {
	refused := errors.New("the connection refused the pragma")
	s.pragma = func(ctx context.Context, q connQuerier, pragma string) (int, error) {
		if pragma == fails {
			return 0, refused
		}
		return runPragma(ctx, q, pragma)
	}
	return refused
}

func TestWriteUnflushedFlushesNoCommitOfItsOwnAndEveryLaterOne(t *testing.T) {
	refused := errors.New("the write was refused")
	tests := []struct {
		name string
		end  func(cancel context.CancelFunc) error
		want error
	}{
		{name: "a write that commits", end: func(context.CancelFunc) error { return nil }},
		{name: "a write that fails", end: func(context.CancelFunc) error { return refused }, want: refused},
		{name: "a write its caller abandoned", end: func(cancel context.CancelFunc) error { cancel(); return context.Canceled }, want: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := flushingStore(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			during := 0

			// Act
			err := s.writeUnflushed(ctx, opTestPass, nil, func(ctx context.Context, tx *sql.Tx) error {
				if err := tx.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&during); err != nil {
					return err
				}
				return tt.end(cancel)
			})

			// Assert
			if !errors.Is(err, tt.want) || during != syncNormal {
				t.Fatalf("writeUnflushed = %v at level %d, want %v at %d", err, during, tt.want, syncNormal)
			}
			if after := setPragma(t, s, `PRAGMA synchronous`); after != syncFull {
				t.Fatalf("the connection stands at level %d after the write, want %d", after, syncFull)
			}
		})
	}
}

func TestWriteUnflushedLeavesAHandleThatFlushesLessAsItIs(t *testing.T) {
	// Arrange: a test run's handle flushes nothing.
	s, _ := fileStore(t)
	during := -1

	// Act
	err := s.writeUnflushed(context.Background(), opTestPass, nil, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&during)
	})

	// Assert
	if err != nil || during != 0 {
		t.Fatalf("writeUnflushed = %v at level %d, want level 0 kept", err, during)
	}
}

func TestWriteUnflushedOnAReadOnlyHandleIsRefused(t *testing.T) {
	// Arrange
	ro, _, _ := readOnlyDurableStore(t)

	// Act
	err := ro.(*store).writeUnflushed(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error { return nil })

	// Assert
	if !errors.Is(err, ErrReadOnly) {
		t.Fatalf("writeUnflushed = %v, want ErrReadOnly", err)
	}
}

func TestWriteUnflushedWhoseConnectionCannotBeSetIsAnError(t *testing.T) {
	tests := []struct {
		name, fails, record string
		wrote               bool
	}{
		{name: "its level cannot be read", fails: `PRAGMA synchronous`, record: "could not read whether the connection flushes its commits; nothing was written"},
		{name: "it cannot stop flushing", fails: `PRAGMA synchronous = 1`, record: "could not leave the connection's commits unflushed; nothing was written"},
		{name: "it cannot flush again", fails: `PRAGMA synchronous = 2`, wrote: true, record: "could not have the connection flush its commits again; a power cut can undo later writes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			setPragma(t, s, `PRAGMA synchronous = 2`)
			refused := failPragma(s, tt.fails)
			wrote := false

			// Act
			err := s.writeUnflushed(context.Background(), opTestPass, nil, func(context.Context, *sql.Tx) error { wrote = true; return nil })

			// Assert
			if !errors.Is(err, refused) || wrote != tt.wrote {
				t.Fatalf("writeUnflushed = %v, wrote %v; want the pragma's error and wrote %v", err, wrote, tt.wrote)
			}
			if _, ok := recordFor(log, opTestPass, "error", tt.record); !ok {
				t.Fatalf("records = %v, want %q at ERROR", log.Records(), tt.record)
			}
		})
	}
}

func TestWithoutCheckpointsHoldsThemForThePassAlone(t *testing.T) {
	failed := errors.New("the pass failed")
	tests := []struct {
		name string
		end  func(cancel context.CancelFunc) error
		want error
	}{
		{name: "a pass that finishes", end: func(context.CancelFunc) error { return nil }},
		{name: "a pass that fails", end: func(context.CancelFunc) error { return failed }, want: failed},
		{name: "a pass the daemon's exit cut", end: func(cancel context.CancelFunc) error { cancel(); return context.Canceled }, want: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			before := setPragma(t, s, `PRAGMA wal_autocheckpoint`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			during := -1

			// Act
			err := s.withoutCheckpoints(ctx, opTestPass, nil, func() error {
				during = setPragma(t, s, `PRAGMA wal_autocheckpoint`)
				return tt.end(cancel)
			})

			// Assert
			after := setPragma(t, s, `PRAGMA wal_autocheckpoint`)
			if !errors.Is(err, tt.want) || before == 0 || during != 0 || after != before {
				t.Fatalf("withoutCheckpoints = %v with a checkpoint every %d, %d and %d pages before, during and after; want %v, and 0 during alone", err, before, during, after, tt.want)
			}
		})
	}
}

func TestWithoutCheckpointsCopiesTheLogIntoTheDatabaseOnceThePassEnds(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	inFile := func() bool {
		// immutable reads the database file alone, without its log.
		db, err := sql.Open("sqlite", "file:"+s.path+"?mode=ro&immutable=1")
		if err != nil {
			t.Fatalf("open the database file alone: %v", err)
		}
		defer db.Close()
		n := 0
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'written_by_the_pass'`).Scan(&n); err != nil {
			t.Fatalf("read the database file alone: %v", err)
		}
		return n == 1
	}
	during := true

	// Act
	err := s.withoutCheckpoints(context.Background(), opTestPass, nil, func() error {
		err := s.write(context.Background(), opTestPass, nil, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `CREATE TABLE written_by_the_pass (id INTEGER)`)
			return err
		})
		during = inFile()
		return err
	})

	// Assert
	if err != nil || during || !inFile() {
		t.Fatalf("withoutCheckpoints = %v, and the write reached the database file during the pass %v and after it %v; want after alone", err, during, inFile())
	}
}

func TestWithoutCheckpointsWhosePragmaFailsIsAnError(t *testing.T) {
	tests := []struct {
		name, fails string
		ran         bool
	}{
		{name: "the interval cannot be read", fails: `PRAGMA wal_autocheckpoint`},
		{name: "the checkpoints cannot be held", fails: `PRAGMA wal_autocheckpoint = 0`},
		{name: "the interval cannot be put back", fails: `PRAGMA wal_autocheckpoint = 1000`, ran: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			refused := failPragma(s, tt.fails)
			ran := false

			// Act
			err := s.withoutCheckpoints(context.Background(), opTestPass, nil, func() error { ran = true; return nil })

			// Assert
			if !errors.Is(err, refused) || ran != tt.ran {
				t.Fatalf("withoutCheckpoints = %v, ran the pass %v; want the pragma's error and %v", err, ran, tt.ran)
			}
			if _, ok := recordFor(log, opTestPass, "error", "refused the read"); !ok {
				t.Fatalf("records = %v, want the failure at ERROR", log.Records())
			}
		})
	}
}

func TestACheckpointThatFailsIsRecordedAndLosesNothing(t *testing.T) {
	// Arrange: the checkpoint's own connection cannot open its file.
	s, log := fileStore(t)
	s.path = filepath.Join(t.TempDir(), "gone", "wsm.db")

	// Act
	err := s.withoutCheckpoints(context.Background(), opTestPass, nil, func() error { return nil })

	// Assert
	if err != nil {
		t.Fatalf("withoutCheckpoints = %v, want none: the log still holds everything", err)
	}
	if _, ok := recordFor(log, opTestPass, "error", "could not copy the write-ahead log into the database apart from the store's connection; its next checkpoint does"); !ok {
		t.Fatalf("records = %v, want the failed checkpoint at ERROR", log.Records())
	}
}
