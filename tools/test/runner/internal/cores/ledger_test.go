package cores

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLedgerReadsWhatALiveRunPosted(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := &ledger{dir: dir}
	started := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	if _, err := l.post(UnitRecord{Unit: "a", Rank: 10, Width: 1, Cores: 1.2}); err != nil {
		t.Fatal(err)
	}
	path, err := l.post(UnitRecord{Unit: "b", Rank: 10, Width: 2, Cores: 3})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(path, UnitRecord{Unit: "b", Rank: 10, Width: 2, Cores: 3, Started: started}); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := readLedger(dir)

	// Assert
	if err != nil || len(got) != 2 {
		t.Fatalf("readLedger = %+v, %v; want both units", got, err)
	}
	byUnit := map[string]UnitRecord{got[0].Unit: got[0], got[1].Unit: got[1]}
	if !byUnit["a"].Started.IsZero() || byUnit["a"].Cores != 1.2 || !byUnit["b"].Started.Equal(started) || byUnit["b"].Width != 2 {
		t.Fatalf("readLedger = %+v; want a waiting at 1.2 cores and b started", got)
	}
}

func TestLedgerRemovesADeadRunsRecordsAndLock(t *testing.T) {
	// Arrange: a run posted a unit, then died, its lock dropped.
	dir := t.TempDir()
	l := &ledger{dir: dir}
	if _, err := l.post(UnitRecord{Unit: "a", Width: 1, Cores: 1}); err != nil {
		t.Fatal(err)
	}
	if err := l.lock.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := readLedger(dir)

	// Assert
	if err != nil || len(got) != 0 {
		t.Fatalf("readLedger = %+v, %v; want the dead run's unit gone", got, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left %v; want the dead run's record and lock removed", left)
	}
}

func TestLedgerSweepsADeadRunsEndedUnits(t *testing.T) {
	cases := []struct {
		name string
		// lockGone is whether an earlier sweep took the lock alone.
		lockGone bool
	}{
		{name: "with its lock"},
		{name: "whose lock is gone already", lockGone: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			l := &ledger{dir: dir}
			if err := l.end(EndedUnit{Tag: "7/a", CPU: 1}); err != nil {
				t.Fatal(err)
			}
			if tc.lockGone {
				if err := os.Remove(filepath.Join(dir, ledgerRunPrefix+l.token+".lock")); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.lock.Close(); err != nil {
				t.Fatal(err)
			}

			// Act
			if _, err := readLedger(dir); err != nil {
				t.Fatal(err)
			}

			// Assert
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Fatalf("left %v; want the dead run's ended units removed", left)
			}
		})
	}
}

func TestLedgerLeavesALiveRunsEndedUnits(t *testing.T) {
	// Arrange: a run whose units all ended, and no record is left.
	dir := t.TempDir()
	ends := listedEnds(t, dir)
	l := &ledger{dir: dir}
	if err := l.end(EndedUnit{Tag: "7/a", CPU: 1}); err != nil {
		t.Fatal(err)
	}

	// Act
	records, err := readLedger(dir)

	// Assert
	ended, readErr := ends.next()
	if err != nil || len(records) != 0 || readErr != nil || len(ended) != 1 {
		t.Fatalf("records %v, %v; ended %v, %v; want no record and the unit still stated", records, err, ended, readErr)
	}
}

func TestLedgerSweepsTheLockOfADeadRunWithNoUnits(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := &ledger{dir: dir}
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	if err := l.lock.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	if _, err := readLedger(dir); err != nil {
		t.Fatal(err)
	}

	// Assert
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left %v; want the dead run's lock removed", left)
	}
}

func TestLedgerRemovesRecordsWhoseRunLockIsGone(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ledgerUnitPrefix+"1.2-1.json"), []byte(`{"unit":"a"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := readLedger(dir)

	// Assert
	if err != nil || len(got) != 0 {
		t.Fatalf("readLedger = %+v, %v; want the orphaned record ignored", got, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left %v; want the orphaned record removed", left)
	}
}

func TestLedgerOfAMissingDirectoryIsEmpty(t *testing.T) {
	// Act
	got, err := readLedger(filepath.Join(t.TempDir(), "missing"))

	// Assert
	if err != nil || len(got) != 0 {
		t.Fatalf("readLedger = %+v, %v; want nothing", got, err)
	}
}

func TestLedgerSurfacesARecordThatDoesNotRead(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	l := &ledger{dir: dir}
	path, err := l.post(UnitRecord{Unit: "a", Width: 1, Cores: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = readLedger(dir)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "does not read") {
		t.Fatalf("readLedger = %v; want the corrupt record surfaced", err)
	}
}

func TestLedgerSurfacesARecordNamingNoRun(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ledgerUnitPrefix+"norun.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := readLedger(dir)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "names no run") {
		t.Fatalf("readLedger = %v; want the nameless record surfaced", err)
	}
}

func TestLedgerSurfacesARunLockItCannotOpen(t *testing.T) {
	// Arrange: the run's lock is a directory.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ledgerRunPrefix+"1.2.lock"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := readLedger(dir)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "ledger lock") {
		t.Fatalf("readLedger = %v; want the unopenable lock surfaced", err)
	}
}

func TestLedgerPostSurfacesAnUnmakeableDirectory(t *testing.T) {
	// Arrange: the ledger's directory is a file.
	parent := t.TempDir()
	dir := filepath.Join(parent, "file")
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	l := &ledger{dir: dir}

	// Act
	_, err := l.post(UnitRecord{Unit: "a"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "make the core seats directory") {
		t.Fatalf("post = %v; want the directory's failure surfaced", err)
	}
}

func TestARunsLockIsHeldFromTheMomentItHasItsName(t *testing.T) {
	// Arrange: a run has made its lock and not yet named it.
	dir := t.TempDir()
	making := filepath.Join(dir, ledgerRunPrefix+"1.2.lock.new")
	if err := os.WriteFile(making, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act: a reader comes, then the run names it.
	_, readErr := readLedger(dir)
	_, statErr := os.Stat(making)
	f, err := heldFile(filepath.Join(dir, ledgerRunPrefix+"1.2.lock"))

	// Assert
	if readErr != nil || statErr != nil {
		t.Fatalf("the reader answered %v and left %v; want the lock being made left alone", readErr, statErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if alive, err := runAlive(dir, "1.2", nil); err != nil || !alive {
		t.Fatalf("runAlive = %v, %v; want the named lock held", alive, err)
	}
	if _, err := os.Stat(making); !os.IsNotExist(err) {
		t.Fatalf("the lock's first name is still there (%v)", err)
	}
}

func TestALockThatCannotBeMadeLeavesNothing(t *testing.T) {
	cases := []struct {
		name, path, want string
	}{
		{name: "it cannot be opened", path: "missing/run.lock", want: "open the run's ledger lock"},
		{name: "it cannot be named", path: "taken", want: "name the run's ledger lock"},
		{name: "it cannot be locked, so it never gets its name", path: "held", want: "lock the run's ledger lock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a directory stands at one of the paths, and another
			// holds the lock of one.
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "taken"), 0o755); err != nil {
				t.Fatal(err)
			}

			other, err := os.Create(filepath.Join(dir, "held.new"))
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}

			// Act
			f, err := heldFile(filepath.Join(dir, tc.path))

			// Assert
			if f != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("heldFile = %v, %v; want %q", f, err, tc.want)
			}
			left, err := filepath.Glob(filepath.Join(dir, "*"))
			if err != nil || slices.Contains(left, filepath.Join(dir, "held")) || slices.Contains(left, filepath.Join(dir, "taken.new")) {
				t.Fatalf("left %v, %v; want no lock of this call's", left, err)
			}
		})
	}
}
