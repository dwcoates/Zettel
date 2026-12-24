package wsm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"zettel/daemon/internal/dlog"
)

// CARRYING A FILE FORWARD IS DONE ONCE PER FILE. A migration case arranges an
// old file, opens it with this build, and reads what the layout steps left.
// SQLite parses the whole schema again at every ALTER TABLE, so the chain from
// layout 3 costs 430 ms of CPU, 139 of them in layout 222's 38 dropped columns,
// and the cases ran it, or most of it, about 150 times: half of the package's
// CPU in the merge gates (2026-12-24).
//
// Two ways to share it, and neither shares a file a case can change: every
// case reads its OWN COPY of the finished file.
//
//   - openForward: cases whose files are the same bytes share one opening.
//   - sharedCarry: cases that write rows of their own share one chain, each
//     row written at the layout its case is about and carried through every
//     later step to this build's layout.
//
// A case about a refusal, or about an opening no other case shares, calls Open.
// A case about what the opening recorded reads carry's log.

// carriedFile is one file carried forward: where the finished file lies, with
// the copy its opening took aside beside it, and what that opening recorded.
type carriedFile struct {
	path string
	log  *dlog.TestLogger
}

// carriedFiles holds every finished file this test binary has carried forward,
// by what it was made from (forwardKey), so each is made ONCE per binary.
var carriedFiles struct {
	sync.Mutex
	done map[string]carriedFile
	// carries counts the openings that carried a file, for the tests of this
	// file.
	carries int
}

// openForward opens the database at path as Open does. A file whose bytes this
// binary has already carried through the same steps is not carried again: path
// receives a copy of the finished file. Either way the handle returned is a
// fresh Open of the finished file at path.
func openForward(t *testing.T, path string) (DB, error) {
	t.Helper()
	carried, err := carry(t, path)
	if err != nil {
		return nil, err
	}
	writeWholeFile(t, path, wholeFile(t, carried.path))
	return Open(context.Background(), path, WithUnsyncedWrites())
}

// migrateInPlace carries the database at path forward and leaves it closed, for
// a case that reads the file raw.
func migrateInPlace(t *testing.T, path string) {
	t.Helper()
	handle, err := openForward(t, path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// carry opens a copy of the database at path, which carries it forward, or
// answers the one already carried from the same bytes. The file at path is left
// as it is, and what carry answers is only read.
func carry(t *testing.T, path string) (carriedFile, error) {
	t.Helper()
	before := wholeFile(t, path)
	carriedFiles.Lock()
	defer carriedFiles.Unlock()
	key := forwardKey(before)
	if finished, ok := carriedFiles.done[key]; ok {
		return finished, nil
	}
	finished := carriedFile{path: filepath.Join(fixturesDir(t), "forward-"+key+".db"), log: dlog.NewTestLogger()}
	writeWholeFile(t, finished.path, before)
	handle, err := Open(context.Background(), finished.path, WithUnsyncedWrites(), WithLogger(finished.log))
	if err != nil {
		return carriedFile{}, err
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("close the carried file: %v", err)
	}
	if carriedFiles.done == nil {
		carriedFiles.done = map[string]carriedFile{}
	}
	carriedFiles.done[key] = finished
	carriedFiles.carries++
	return finished, nil
}

// forwardKey names an opening by all that decides what it leaves in the file:
// the file's bytes, and every step of the list in force (withSteps and
// withStepKinds swap it). A step's Rewrite is Go code, named by the step.
func forwardKey(before []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00", len(before))
	h.Write(before)
	for _, m := range migrations {
		fmt.Fprintf(h, "%d\x00%s\x00%d\x00%s\x00%v\x00", m.To, m.Name, m.Kind, m.DDL, m.Rewrite != nil)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// wholeFile reads the database at path, which must be whole in its one file: a
// write-ahead log beside it holds commits the file's bytes do not.
func wholeFile(t *testing.T, path string) []byte {
	t.Helper()
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s has a write-ahead log beside it (%v); close every handle on it first", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the database: %v", err)
	}
	return data
}

func writeWholeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write the database: %v", err)
	}
}

// rowWriter runs one statement against the file a case's rows go into.
type rowWriter func(query string, args ...any)

// carriedCase is one case's rows in a sharedCarry.
type carriedCase struct {
	carry *sharedCarry
	name  string
	// layout is the layout the rows are written at, as the build at that
	// layout left them.
	layout int
	write  func(t *testing.T, write rowWriter)
}

// sharedCarry is one layout-3 file carried to this build's layout ONCE, with
// the rows of every case that joined it.
//
// EVERY CASE'S ROWS ARE ITS OWN, by a workspace, turn, row or queue only it
// names, and its assertions name them, so what one case writes is never what
// another reads. A case about a table with one row, or about a whole table's
// contents, takes the carry where nothing else writes that table, or a file of
// its own. The rows are all written before any case reads, so no order of
// tests changes what a case sees.
type sharedCarry struct {
	cases []*carriedCase

	build    sync.Mutex
	finished string
	// failed says why the one build did not finish, so every case after the
	// first reports it too.
	failed string
}

// rows adds a case to the carry. It is called from a package variable, so
// every case is known before the one build runs.
func (c *sharedCarry) rows(name string, layout int, write func(t *testing.T, write rowWriter)) *carriedCase {
	added := &carriedCase{carry: c, name: name, layout: layout, write: write}
	c.cases = append(c.cases, added)
	return added
}

// open answers a handle on the case's own copy of the carried file, opened by
// this build.
func (c *carriedCase) open(t *testing.T) *store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wsm.db")
	writeWholeFile(t, path, wholeFile(t, c.carry.file(t)))
	s := openStoreAt(t, path, dlog.NewTestLogger())
	t.Cleanup(func() { s.Close() })
	return s
}

// file answers the finished file, carrying it on the first ask.
func (c *sharedCarry) file(t *testing.T) string {
	t.Helper()
	c.build.Lock()
	defer c.build.Unlock()
	if c.failed != "" {
		t.Fatalf("the shared carry failed: %s", c.failed)
	}
	if c.finished != "" {
		return c.finished
	}
	at := "starting"
	c.failed = "its build ended early"
	defer func() {
		if c.finished == "" {
			c.failed = "while " + at
		}
	}()
	path := layout3Fixture(t)
	s, err := openStore(context.Background(), path, writingDSNFor(path, true), false, []Option{WithUnsyncedWrites()})
	if err != nil {
		t.Fatalf("open the shared carry: %v", err)
	}
	defer s.db().Close()
	if err := s.ensureLayoutStampColumn(context.Background()); err != nil {
		t.Fatal(err)
	}
	written := 0
	for _, m := range migrations {
		for _, joined := range c.cases {
			if joined.layout == m.To-1 {
				at = fmt.Sprintf("writing the rows of %q at layout %d", joined.name, joined.layout)
				writeRowsUnchecked(t, s, joined)
				written++
			}
		}
		at = fmt.Sprintf("applying step %d (%s)", m.To, m.Name)
		if err := s.applyMigration(context.Background(), m); err != nil {
			t.Fatalf("carry the shared file: %v", err)
		}
	}
	if written != len(c.cases) {
		t.Fatalf("the carry wrote the rows of %d of its %d cases; every case's layout is one the list steps from", written, len(c.cases))
	}
	at = "finishing"
	if err := s.Close(); err != nil {
		t.Fatalf("close the shared carry: %v", err)
	}
	finished, err := os.CreateTemp(fixturesDir(t), "carried-*.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := finished.Close(); err != nil {
		t.Fatal(err)
	}
	writeWholeFile(t, finished.Name(), wholeFile(t, path))
	c.finished, c.failed = finished.Name(), ""
	return c.finished
}

// writeRowsUnchecked writes a case's rows without foreign keys enforced, as
// execRaw does: a case names only the rows it is about, not the ones a real
// file would hold beside them.
func writeRowsUnchecked(t *testing.T, s *store, joined *carriedCase) {
	t.Helper()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatalf("write the rows of %q at layout %d: %q: %v", joined.name, joined.layout, query, err)
		}
	}
	run(`PRAGMA foreign_keys = OFF`)
	joined.write(t, run)
	run(`PRAGMA foreign_keys = ON`)
}

// commonCarry carries every case whose rows no other case's assertion reads.
// orderCarry carries the cases that read every repository and every workspace
// name, or a one-row table commonCarry also writes; nothing joins it that adds
// a repository or a workspace.
var (
	commonCarry = &sharedCarry{}
	orderCarry  = &sharedCarry{}
)

// ordinaryWorkspace writes an ordinary workspace of the fixture's repository.
func ordinaryWorkspace(write rowWriter, id string) {
	write(`INSERT INTO workspaces (id, repo_id, dir, name, branch, parent_branch, closed, attention, is_current, created_at)
		VALUES (?, 'repo-1', '/tmp/' || ?, ?, ?, 'master', 0, 0, 0, 1)`, id, id, id, id)
}

// carryTestLayout ends the step list this file's own tests carry through: far
// enough for a table's worth of every kind of step, and short of the dropped
// columns that cost most.
const carryTestLayout = 68

func TestOpenForwardCarriesEqualFilesOnce(t *testing.T) {
	withStepsThrough(t, carryTestLayout)
	seeded := func(t *testing.T, id string) string {
		path := layout3Fixture(t)
		execRaw(t, path, `UPDATE workspaces SET name = ?`, id)
		return path
	}
	tests := []struct {
		name string
		// second opens the second file, after a first file named "first" was
		// opened by openForward.
		second func(t *testing.T)
		want   int
	}{
		{name: "the same bytes are carried once", second: func(t *testing.T) { migrateInPlace(t, seeded(t, "once")) }, want: 0},
		{name: "other bytes are carried again", second: func(t *testing.T) { migrateInPlace(t, seeded(t, "other")) }, want: 1},
		{name: "another step list carries the same bytes again", second: func(t *testing.T) {
			withStepsThrough(t, carryTestLayout-1)
			migrateInPlace(t, seeded(t, "once"))
		}, want: 1},
		{name: "another kind of step carries the same bytes again", second: func(t *testing.T) {
			withStepKinds(t, func(int, migration) MigrationKind { return MigrationAdditive })
			migrateInPlace(t, seeded(t, "once"))
		}, want: 1},
	}
	migrateInPlace(t, seeded(t, "once"))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			before := carriedFiles.carries

			// Act
			tt.second(t)

			// Assert
			if got := carriedFiles.carries - before; got != tt.want {
				t.Fatalf("the second open carried %d files, want %d", got, tt.want)
			}
		})
	}
}

// A CASE'S FILE IS ITS OWN: what one case writes to a file openForward or a
// sharedCarry handed it is never read by another.
func TestACarriedFileIsItsCasesOwn(t *testing.T) {
	rows := (&sharedCarry{}).rows("a renamed workspace", 3, func(_ *testing.T, write rowWriter) { ordinaryWorkspace(write, "ws-added") })
	tests := []struct {
		name string
		open func(t *testing.T) *store
		want int
	}{
		{name: "openForward", want: 1, open: func(t *testing.T) *store {
			handle, err := openForward(t, layout3Fixture(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { handle.Close() })
			return handle.(*store)
		}},
		{name: "a shared carry", want: 2, open: rows.open},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			withStepsThrough(t, carryTestLayout)
			first := tt.open(t)

			// Act
			corrupt(t, first, `DELETE FROM workspaces`)
			second := tt.open(t)

			// Assert
			if got := scalar[int](t, second, `SELECT count(*) FROM workspaces`); got != tt.want {
				t.Fatalf("the second file holds %d workspaces after the first was emptied, want %d", got, tt.want)
			}
		})
	}
}

// A CARRY LEAVES WHAT AN OPEN LEAVES: the shared chain applies the steps
// through the open path's own applyMigration, and must end in the file Open
// makes of the same rows.
func TestASharedCarryLeavesWhatAnOpenLeaves(t *testing.T) {
	// Arrange
	withStepsThrough(t, carryTestLayout)
	alone := layout3Fixture(t)
	ordinaryWorkspace(func(query string, args ...any) { execRaw(t, alone, query, args...) }, "ws-carried")
	opened, err := openForward(t, alone)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	want, err := contentsOf(t.Context(), opened.(*store).db())
	if err != nil {
		t.Fatal(err)
	}

	// Act
	carried := (&sharedCarry{}).rows("one workspace", 3, func(_ *testing.T, write rowWriter) { ordinaryWorkspace(write, "ws-carried") }).open(t)

	// Assert
	got, err := contentsOf(t.Context(), carried.db())
	if err != nil {
		t.Fatal(err)
	}
	if diff := contentsDiff(got, want); diff != "" {
		t.Fatalf("the shared carry is not what an Open of the same rows leaves: %s", diff)
	}
}
