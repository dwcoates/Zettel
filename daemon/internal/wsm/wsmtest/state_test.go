package wsmtest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/wsm"
)

// openers are the three ways a test opens a state database.
var openers = []struct {
	name string
	open func(t *testing.T) wsm.DB
}{
	{name: "OpenMemory", open: func(t *testing.T) wsm.DB { return OpenMemory(t) }},
	{name: "OpenFile", open: func(t *testing.T) wsm.DB { return OpenFile(t, filepath.Join(t.TempDir(), "wsm.db")) }},
	{name: "MemoryOnDemand", open: func(t *testing.T) wsm.DB { return MemoryOnDemand(t)() }},
}

func register(t *testing.T, db wsm.DB) {
	t.Helper()
	if _, _, err := db.RegisterWorkspace(context.Background(), "/repo", workspacestate.RegisterFacts{Name: "repo", Branch: "master", RepoDir: "/repo", DefaultBranch: "master"}); err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
}

func TestEveryOpenedStateDatabaseIsTheTestsOwn(t *testing.T) {
	for _, tt := range openers {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			first, second := tt.open(t), tt.open(t)

			// Act
			register(t, first)

			// Assert
			if got, err := second.ListRepositories(context.Background()); err != nil || len(got) != 0 {
				t.Fatalf("a second database lists %v, %v after the first took a repository; want none", got, err)
			}
		})
	}
}

func TestEveryOpenedStateDatabaseIsClosedWithItsTest(t *testing.T) {
	for _, tt := range openers {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var db wsm.DB

			// Act
			t.Run("the test it was opened for", func(t *testing.T) { db = tt.open(t) })

			// Assert
			if _, err := db.ListRepositories(context.Background()); err == nil {
				t.Fatal("the database still reads after its test ended, want it closed")
			}
		})
	}
}

func TestMemoryOnDemandOpensOneDatabase(t *testing.T) {
	// Arrange
	state := MemoryOnDemand(t)

	// Act
	register(t, state())

	// Assert
	if got, err := state().ListRepositories(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("the second call's database lists %v, %v; want the repository the first call's took", got, err)
	}
}

func TestOpenFileReopensWhatAnEarlierHandleWrote(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "wsm.db")
	register(t, OpenFile(t, path))

	// Act
	second := OpenFile(t, path)

	// Assert
	if got, err := second.ListRepositories(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("a second handle on the file lists %v, %v; want the first's repository", got, err)
	}
}

func TestFreshFileIsWhatOpenCreates(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	copied, created := filepath.Join(dir, "copied.db"), filepath.Join(dir, "created.db")

	// Act
	FreshFile(t, copied)

	// Assert: this build opens it at the layout and with the schema of a file it
	// creates.
	OpenFile(t, copied)
	OpenFile(t, created)
	if got, want := schemaOf(t, copied), schemaOf(t, created); got != want {
		t.Fatalf("FreshFile's schema = %s, want the created file's %s", got, want)
	}
}

func TestEachFreshFileIsItsOwn(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.db"), filepath.Join(dir, "second.db")
	FreshFile(t, first)
	register(t, OpenFile(t, first))

	// Act
	FreshFile(t, second)

	// Assert
	if got, err := OpenFile(t, second).ListRepositories(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("a second fresh file lists %v, %v after the first took a repository; want none", got, err)
	}
}

// schemaOf is every schema statement of the state database at path, and the
// layout it is stamped with.
func schemaOf(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var schema string
	if err := db.QueryRow(`SELECT (SELECT version FROM layout) || char(10) || (SELECT group_concat(name || ' ' || coalesce(sql, ''), char(10)) FROM (SELECT name, sql FROM sqlite_master ORDER BY name))`).Scan(&schema); err != nil {
		t.Fatalf("read the schema of %s: %v", path, err)
	}
	return schema
}
