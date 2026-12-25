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
	// Checked here, on the one opening that carried it: every case's own Open
	// is of the finished file, and would carry the rest itself.
	if got := rawStamp(t, finished.path).Version; got != LayoutVersion {
		t.Fatalf("the opening left the file at layout %d, want %d", got, LayoutVersion)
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
	// layout left them; 0 when before names it.
	layout int
	// before names the step the rows are written just before, for a case about
	// that one step, whose number a merge may move; "" when layout says.
	before string
	write  func(t *testing.T, write rowWriter)
}

// writtenBefore reports whether the case's rows are written just before m.
func (c *carriedCase) writtenBefore(m migration) bool {
	if c.before != "" {
		return m.Name == c.before
	}
	return m.To-1 == c.layout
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
	// failed says why the one build did not finish: every case of the carry
	// fails with it, whichever case's build it was.
	failed string
}

// rows adds a case whose rows are written at LAYOUT. It is called from a
// package variable, so every case is known before the one build runs.
func (c *sharedCarry) rows(name string, layout int, write func(t *testing.T, write rowWriter)) *carriedCase {
	return c.join(&carriedCase{name: name, layout: layout, write: write})
}

// rowsBefore adds a case whose rows are written just before the step named
// STEP, as rows adds one by its layout.
func (c *sharedCarry) rowsBefore(name, step string, write func(t *testing.T, write rowWriter)) *carriedCase {
	return c.join(&carriedCase{name: name, before: step, write: write})
}

func (c *sharedCarry) join(joining *carriedCase) *carriedCase {
	joining.carry = c
	c.cases = append(c.cases, joining)
	return joining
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
	if c.finished == "" {
		c.finished = c.carry(t)
	}
	return c.finished
}

// carry builds the finished file. Until it answers, failed says how far it got,
// for a build a helper's own Fatal ends.
func (c *sharedCarry) carry(t *testing.T) string {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		c.failed = fmt.Sprintf(format, args...)
		t.Fatalf("the shared carry failed: %s", c.failed)
	}
	// ended says how far the build got when a helper's own Fatal ends it, whose
	// message only the test that built the carry shows.
	ended := func(doing string) string {
		return fmt.Sprintf("its build, by %s, which reports why, ended while %s", t.Name(), doing)
	}
	c.failed = ended("starting")
	path := layout3Fixture(t)
	s, err := openStore(context.Background(), path, writingDSNFor(path, true), false, []Option{WithUnsyncedWrites()})
	if err != nil {
		fail("open it: %v", err)
	}
	defer s.db().Close()
	if err := s.ensureLayoutStampColumn(context.Background()); err != nil {
		fail("ready its layout stamp: %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db().ExecContext(context.Background(), query, args...); err != nil {
			fail("write a case's rows: %s: %q: %v", c.failed, query, err)
		}
	}
	written := map[*carriedCase]bool{}
	for _, m := range migrations {
		for _, joined := range c.cases {
			if !joined.writtenBefore(m) {
				continue
			}
			// The rows are written without foreign keys enforced, as execRaw
			// writes them: a case names only the rows it is about, not the
			// ones a real file would hold beside them.
			c.failed = ended(fmt.Sprintf("writing the rows of %q before step %d (%s)", joined.name, m.To, m.Name))
			exec(`PRAGMA foreign_keys = OFF`)
			joined.write(t, exec)
			exec(`PRAGMA foreign_keys = ON`)
			written[joined] = true
		}
		c.failed = ended(fmt.Sprintf("applying step %d (%s)", m.To, m.Name))
		if err := s.applyMigration(context.Background(), m); err != nil {
			fail("apply step %d (%s): %v", m.To, m.Name, err)
		}
	}
	for _, joined := range c.cases {
		if !written[joined] {
			fail("the rows of %q were never written: no step of the list follows layout %d or is named %q", joined.name, joined.layout, joined.before)
		}
	}
	c.failed = ended("finishing")
	if err := s.Close(); err != nil {
		fail("close it: %v", err)
	}
	finished, err := os.CreateTemp(fixturesDir(t), "carried-*.db")
	if err != nil {
		fail("make the finished file: %v", err)
	}
	if err := finished.Close(); err != nil {
		fail("close the finished file: %v", err)
	}
	writeWholeFile(t, finished.Name(), wholeFile(t, path))
	c.failed = ""
	return finished.Name()
}

// commonCarry carries every case that reads only rows it names, or whole
// tables no other of its cases writes.
//
// orderCarry carries the few cases whose rows or assertions would meet another
// case's there: one that reads a whole list (every repository, every
// workspace's place), one whose table holds a single row or whose key a
// commonCarry case also writes, one whose names another case uses. Each reads
// a different table from the others of this carry, or a list they leave alone.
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
	// Every file is this run's own, so none was carried by an earlier run of
	// this test in the same binary.
	run := t.TempDir()
	seeded := func(t *testing.T, id string) string {
		path := layout3Fixture(t)
		execRaw(t, path, `UPDATE workspaces SET name = ?`, id+run)
		return path
	}
	tests := []struct {
		name string
		// second opens the second file, after a first file named "once" was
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
