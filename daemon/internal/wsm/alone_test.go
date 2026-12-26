package wsm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
)

// statedAlone answers the layout the file at PATH says a daemon was last alone
// on it at, 0 for none.
func statedAlone(t *testing.T, path string) int {
	t.Helper()
	return rawScalar[int](t, path, `SELECT COALESCE(alone_through, 0) FROM layout`)
}

// latched answers whether LATCH is closed.
func latched(latch <-chan struct{}) bool {
	select {
	case <-latch:
		return true
	default:
		return false
	}
}

func TestTheStatementsLayoutIsTheStepThatAddsIt(t *testing.T) {
	// Act
	var adding []int
	for _, step := range migrations {
		if strings.Contains(step.DDL, aloneThroughDDL) {
			adding = append(adding, step.To)
		}
	}

	// Assert
	if len(adding) != 1 || adding[0] != aloneThroughLayout {
		t.Fatalf("the steps that add the statement = %v, want layout %d alone", adding, aloneThroughLayout)
	}
}

func TestOnlyAFileCreatedByThisBuildOpensStatingItsDaemonIsAlone(t *testing.T) {
	tests := []struct {
		name string
		path func(t *testing.T) string
		open func(ctx context.Context, path string, opts ...Option) (DB, error)
		want int
	}{
		{name: "a fresh file", path: func(t *testing.T) string { return t.TempDir() + "/wsm.db" }, open: Open, want: LayoutVersion},
		{name: "a plain open of an older file", path: func(t *testing.T) string { return fixtureAt(t, aloneThroughLayout-1) }, open: Open},
		{name: "a join", path: func(t *testing.T) string { return fixtureAt(t, aloneThroughLayout-1) }, open: OpenJoining},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := tt.path(t)

			// Act
			db, err := tt.open(context.Background(), path, WithUnsyncedWrites())
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { db.Close() })

			// Assert: no open knows which other daemons run, so none closes the latch.
			if got := statedAlone(t, path); got != tt.want || latched(db.Alone()) {
				t.Fatalf("the file states %d and the latch is closed %v, want %d and open", got, latched(db.Alone()), tt.want)
			}
		})
	}
}

func TestRecordAloneAfterATakeoverStatesItOnce(t *testing.T) {
	// Arrange: a joined daemon, promoted.
	path := fixtureAt(t, aloneThroughLayout-1)
	db, err := OpenJoining(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("OpenJoining: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Promote(context.Background()); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if got := statedAlone(t, path); got != 0 || latched(db.Alone()) {
		t.Fatalf("the promotion stated %d, want nothing: older daemons may still run", got)
	}

	// Act
	for range 2 {
		if err := db.RecordAlone(context.Background(), lastdaemontest.Last(t, "self")); err != nil {
			t.Fatalf("RecordAlone: %v", err)
		}
	}

	// Assert
	if got := statedAlone(t, path); got != LayoutVersion || !latched(db.Alone()) {
		t.Fatalf("the file states %d and the latch is closed %v, want %d and closed", got, latched(db.Alone()), LayoutVersion)
	}
}

func TestRecordAloneNeverLowersTheStatement(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	execRaw(t, s.path, `UPDATE layout SET alone_through = ?`, LayoutVersion+1)

	// Act
	err := s.RecordAlone(context.Background(), lastdaemontest.Last(t, "self"))

	// Assert
	if got := statedAlone(t, s.path); err != nil || got != LayoutVersion+1 {
		t.Fatalf("RecordAlone = %v, and the file states %d; want %d kept", err, got, LayoutVersion+1)
	}
}

func TestRecordAloneOnAReadOnlyHandleIsRefused(t *testing.T) {
	// Arrange
	ro, _, log := readOnlyDurableStore(t)

	// Act
	err := ro.RecordAlone(context.Background(), lastdaemontest.Last(t, "self"))

	// Assert
	if !errors.Is(err, ErrReadOnly) || latched(ro.Alone()) {
		t.Fatalf("RecordAlone = %v, latch closed %v; want ErrReadOnly and open", err, latched(ro.Alone()))
	}
	if _, ok := recordFor(log, opAlone, "error", "a read-only handle was asked to state that this daemon is alone on the file; nothing is stated"); !ok {
		t.Fatalf("records = %v, want the refusal at ERROR", log.Records())
	}
}

func TestRecordAloneThatFailsLeavesTheLatchOpen(t *testing.T) {
	// Arrange
	path := fixtureAt(t, aloneThroughLayout-1)
	db, err := Open(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	execRaw(t, path, `CREATE TRIGGER refuse_stamp BEFORE UPDATE ON layout BEGIN SELECT RAISE(ABORT, 'no room'); END`)

	// Act
	err = db.RecordAlone(context.Background(), lastdaemontest.Last(t, "self"))

	// Assert
	if err == nil || latched(db.Alone()) {
		t.Fatalf("RecordAlone = %v, latch closed %v; want an error and the latch open", err, latched(db.Alone()))
	}
}

func TestRecordAloneStatesNoMoreThanTheStampRefuses(t *testing.T) {
	tests := []struct {
		name            string
		version         int
		additiveThrough any
		want            int
	}{
		{name: "every step run", version: LayoutVersion, additiveThrough: LayoutVersion, want: LayoutVersion},
		{name: "every step run, by a build from before the second number", version: LayoutVersion, want: LayoutVersion},
		{name: "a contract step owed before the last step", version: LayoutVersion - 2, additiveThrough: LayoutVersion, want: LayoutVersion},
		{name: "the last steps are contracts still owed", version: LayoutVersion - 1, additiveThrough: LayoutVersion - 1, want: LayoutVersion - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			execRaw(t, s.path, `UPDATE layout SET version = ?, additive_through = ?, alone_through = NULL`, tt.version, tt.additiveThrough)

			// Act
			err := s.RecordAlone(context.Background(), lastdaemontest.Last(t, "self"))

			// Assert
			if got := statedAlone(t, s.path); err != nil || got != tt.want {
				t.Fatalf("RecordAlone = %v, and the file states %d; want %d", err, got, tt.want)
			}
		})
	}
}

// AN OLDER BUILD REFUSES A FILE A NEWER ONE HAS CARRIED PAST IT AND LEAVES IT
// UNTOUCHED: never deleted, rebuilt, migrated or stamped. The statement rests on
// it (alone.go), and it speaks for the builds already shipped, because the check
// it runs, refuseLayout and the comparisons that lead to it in ensureLayout,
// checkLayout and the joining open, is theirs, unchanged by the layout that
// brought the statement.
func TestAnOlderBuildRefusesANewerFileAndLeavesItUntouched(t *testing.T) {
	files := []struct {
		name    string
		version int
	}{
		{name: "every step run", version: LayoutVersion + 1},
		{name: "contract steps owed", version: LayoutVersion - 1},
	}
	opens := []struct {
		name string
		open func(ctx context.Context, path string, opts ...Option) (DB, error)
	}{
		{name: "a writing open", open: Open},
		{name: "a joining open", open: OpenJoining},
		{name: "a read-only open", open: OpenReadOnly},
	}
	for _, file := range files {
		for _, tt := range opens {
			t.Run(file.name+"/"+tt.name, func(t *testing.T) {
				// Arrange: a file one layout ahead of this build.
				path := writableStore(t)
				execRaw(t, path, `UPDATE layout SET version = ?, additive_through = ?, alone_through = ?`, file.version, LayoutVersion+1, LayoutVersion+1)
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read the file: %v", err)
				}

				// Act
				db, err := tt.open(context.Background(), path, WithUnsyncedWrites())

				// Assert
				if err == nil {
					db.Close()
				}
				var refusal *LayoutError
				if !errors.As(err, &refusal) || !strings.Contains(refusal.Reason, "a downgrade is not a migration") {
					t.Fatalf("open = %v, want a *LayoutError refusing the downgrade", err)
				}
				after, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read the refused file: %v", err)
				}
				if !bytes.Equal(before, after) {
					t.Fatal("the refused file's bytes changed, want it left as found")
				}
				if copies := backupsBeside(t, path); len(copies) != 0 {
					t.Fatalf("copies = %v, want nothing made beside a refused file", copies)
				}
			})
		}
	}
}

// aloneAnswer is a state client whose statement that its daemon is alone
// answers err.
type aloneAnswer struct{ err error }

func (a aloneAnswer) RecordAlone(context.Context, lastdaemon.Last) error { return a.err }

func TestStateAloneRecordsWhyItCouldNotBeStated(t *testing.T) {
	tests := []struct {
		name string
		err  error
		// wantLevel is the level of the one record written, "" for none.
		wantLevel, wantMessage string
	}{
		{name: "a statement made is the store's to record"},
		{name: "a failure is an error", err: errors.New("disk full"),
			wantLevel: dlog.LevelError, wantMessage: "could not state that this daemon is the only one"},
		{name: "one the exit cut is no fault", err: context.Canceled,
			wantLevel: dlog.LevelInfo, wantMessage: "the daemon's lifetime ended before it stated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()

			// Act
			StateAlone(context.Background(), aloneAnswer{err: tt.err}, lastdaemontest.Last(t, "self"), log, "daemon.test.alone", dlog.Context{"asked_by": "test"})

			// Assert
			records := log.Records()
			if tt.wantLevel == "" {
				if len(records) != 0 {
					t.Fatalf("records = %+v, want none", records)
				}
				return
			}
			if len(records) != 1 || records[0].Level != tt.wantLevel || records[0].Operation != "daemon.test.alone" ||
				records[0].Context["asked_by"] != "test" || !strings.Contains(records[0].Message, tt.wantMessage) {
				t.Fatalf("records = %+v, want one %s of the caller's operation and fields saying %q", records, tt.wantLevel, tt.wantMessage)
			}
		})
	}
}
