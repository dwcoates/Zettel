package wsmtest

import (
	"context"
	"path/filepath"
	"testing"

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
	if _, _, err := db.RegisterWorkspace(context.Background(), "/repo", wsm.RegisterFacts{Name: "repo", Branch: "master", RepoDir: "/repo", DefaultBranch: "master"}); err != nil {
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
