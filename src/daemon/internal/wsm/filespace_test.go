package wsm

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// opTestFill is the operation the rows these tests fill a file with go in under.
const opTestFill = "daemon.wsm.test_fill"

// fillFree leaves PAGES or a few more free pages in S's file, as large rows
// deleted later do, with a few rows still standing behind them.
func fillFree(t *testing.T, s *store, pages int) {
	t.Helper()
	corrupt(t, s, `CREATE TABLE IF NOT EXISTS filler (id INTEGER PRIMARY KEY, body BLOB)`)
	corrupt(t, s, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
INSERT INTO filler (body) SELECT randomblob(4000) FROM n`, pages+8)
	corrupt(t, s, `DELETE FROM filler WHERE id <= (SELECT max(id) FROM filler) - 8`)
}

// spaceOf reads S's file space, failing the test when it cannot.
func spaceOf(t *testing.T, s *store) FileSpace {
	t.Helper()
	space, err := s.FileSpace(context.Background())
	if err != nil {
		t.Fatalf("FileSpace: %v", err)
	}
	return space
}

func TestFileSpaceCountsTheFilesPagesAndItsLog(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	fillFree(t, s, 100)

	// Act
	got := spaceOf(t, s)

	// Assert
	log, err := os.Stat(s.path + "-wal")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	want := FileSpace{
		PageSize: scalar[int64](t, s, `PRAGMA page_size`), Pages: scalar[int64](t, s, `PRAGMA page_count`),
		FreePages: scalar[int64](t, s, `PRAGMA freelist_count`), Incremental: true, LogBytes: log.Size(),
	}
	if got != want || got.FreePages < 100 {
		t.Fatalf("FileSpace = %+v, want %+v with at least 100 free pages", got, want)
	}
	if got.LiveBytes() != (got.Pages-got.FreePages)*got.PageSize || got.Bytes()-got.LiveBytes() != got.FreeBytes() {
		t.Fatalf("bytes %d, live %d, free %d do not add up", got.Bytes(), got.LiveBytes(), got.FreeBytes())
	}
}

func TestADatabaseInMemoryHasNoLog(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	got := spaceOf(t, s)

	// Assert
	if got.LogBytes != 0 || got.Pages == 0 {
		t.Fatalf("FileSpace = %+v, want its pages and no log", got)
	}
}

func TestAFileWithoutALogHasOneOfNoSize(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	s.path = filepath.Join(t.TempDir(), "none.db")

	// Act
	got, err := s.logBytes()

	// Assert
	if err != nil || got != 0 {
		t.Fatalf("logBytes = %d, %v; want 0", got, err)
	}
}

func TestALogWhoseSizeCannotBeReadFailsTheRead(t *testing.T) {
	// Arrange: a file stands where the log's directory should.
	s, log := fileStore(t)
	s.path = filepath.Join(s.path, "wsm.db")

	// Act
	_, err := s.FileSpace(context.Background())

	// Assert
	if err == nil {
		t.Fatal("FileSpace answered a space, want the failure")
	}
	if rec, ok := recordFor(log, opFileSpace, "error", "refused the read"); !ok || rec.Context["path"] != s.path {
		t.Fatalf("records = %v, want the failure at ERROR naming the file", log.Records())
	}
}
